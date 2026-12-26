package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type testPKI struct {
	caCert    *x509.Certificate
	caKey     *ecdsa.PrivateKey
	caPEMPath string
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Fast-Https Test Upstream CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create ca cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse ca cert: %v", err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatalf("write ca pem: %v", err)
	}
	return &testPKI{caCert: caCert, caKey: caKey, caPEMPath: caPath}
}

func (p *testPKI) issueLeaf(t *testing.T, dnsNames []string, ips []net.IP, notBefore, notAfter time.Time) tls.Certificate {
	t.Helper()
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "upstream"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, leafTmpl, p.caCert, &leafKey.PublicKey, p.caKey)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  leafKey,
	}
}

func startTLSUpstream(t *testing.T, cert tls.Certificate) (string, *atomic.Value) {
	t.Helper()
	var gotSNI atomic.Value
	gotSNI.Store("")

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			gotSNI.Store(hello.ServerName)
			return &cert, nil
		},
	})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 2048)
				for {
					_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
					n, err := c.Read(buf)
					if err != nil || n == 0 {
						return
					}
					resp := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: keep-alive\r\n\r\nok"
					if _, err := c.Write([]byte(resp)); err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), &gotSNI
}

func TestDialUpstreamTLS_VerificationMatrix(t *testing.T) {
	pki := newTestPKI(t)
	now := time.Now()

	t.Run("untrusted cert fails by default", func(t *testing.T) {
		cert := pki.issueLeaf(t, nil, []net.IP{net.ParseIP("127.0.0.1")}, now.Add(-time.Hour), now.Add(time.Hour))
		addr, _ := startTLSUpstream(t, cert)

		p, err := dialUpstream(addr, int(config.PROXY_HTTPS), config.ProxySSL{})
		if err == nil {
			p.Close()
			t.Fatal("expected untrusted cert handshake to fail by default")
		}
	})

	t.Run("expired cert fails even with trusted CA", func(t *testing.T) {
		cert := pki.issueLeaf(t, nil, []net.IP{net.ParseIP("127.0.0.1")}, now.Add(-48*time.Hour), now.Add(-time.Hour))
		addr, _ := startTLSUpstream(t, cert)

		p, err := dialUpstream(addr, int(config.PROXY_HTTPS), config.ProxySSL{CA: pki.caPEMPath})
		if err == nil {
			p.Close()
			t.Fatal("expected expired cert handshake to fail")
		}
	})

	t.Run("hostname mismatch fails even with trusted CA", func(t *testing.T) {
		cert := pki.issueLeaf(t, []string{"api.internal.local"}, nil, now.Add(-time.Hour), now.Add(time.Hour))
		addr, _ := startTLSUpstream(t, cert)

		p, err := dialUpstream(addr, int(config.PROXY_HTTPS), config.ProxySSL{CA: pki.caPEMPath})
		if err == nil {
			p.Close()
			t.Fatal("expected hostname mismatch to fail")
		}
	})

	t.Run("trusted CA and matching IP succeeds", func(t *testing.T) {
		cert := pki.issueLeaf(t, nil, []net.IP{net.ParseIP("127.0.0.1")}, now.Add(-time.Hour), now.Add(time.Hour))
		addr, _ := startTLSUpstream(t, cert)

		p, err := dialUpstream(addr, int(config.PROXY_HTTPS), config.ProxySSL{CA: pki.caPEMPath})
		if err != nil {
			t.Fatalf("expected handshake with trusted CA to succeed, got: %v", err)
		}
		_ = p.Close()
	})

	t.Run("server_name override satisfies SNI and hostname verification", func(t *testing.T) {
		cert := pki.issueLeaf(t, []string{"api.internal.local"}, nil, now.Add(-time.Hour), now.Add(time.Hour))
		addr, gotSNI := startTLSUpstream(t, cert)

		p, err := dialUpstream(addr, int(config.PROXY_HTTPS), config.ProxySSL{
			CA:         pki.caPEMPath,
			ServerName: "api.internal.local",
		})
		if err != nil {
			t.Fatalf("expected handshake with server_name override to succeed, got: %v", err)
		}
		_ = p.Close()
		if sni := gotSNI.Load().(string); sni != "api.internal.local" {
			t.Fatalf("expected upstream SNI api.internal.local, got %q", sni)
		}
	})

	t.Run("explicit insecure_skip_verify allows untrusted cert", func(t *testing.T) {
		cert := pki.issueLeaf(t, []string{"wrong.local"}, nil, now.Add(-time.Hour), now.Add(time.Hour))
		addr, _ := startTLSUpstream(t, cert)

		p, err := dialUpstream(addr, int(config.PROXY_HTTPS), config.ProxySSL{InsecureSkipVerify: true})
		if err != nil {
			t.Fatalf("expected insecure_skip_verify to succeed, got: %v", err)
		}
		_ = p.Close()
	})
}

func TestUpstreamPoolIsolatesTLSPolicies(t *testing.T) {
	pki := newTestPKI(t)
	now := time.Now()
	cert := pki.issueLeaf(t, nil, []net.IP{net.ParseIP("127.0.0.1")}, now.Add(-time.Hour), now.Add(time.Hour))
	addr, _ := startTLSUpstream(t, cert)

	// 1. 先以 insecure_skip_verify=true 完成一次请求，把空闲连接归还到连接池。
	insecureCfg := &listener.ListenCfg{
		Type:      config.PROXY_HTTPS,
		ProxyAddr: addr,
		ProxySSL:  config.ProxySSL{InsecureSkipVerify: true},
	}
	ev1, got1 := makeTestProxyEvent()
	ProxyEvent(insecureCfg, ev1)
	if !strings.Contains(*got1, "200 OK") {
		t.Fatalf("expected 200 OK for insecure_skip_verify request, got: %q", *got1)
	}

	// 2. 紧接着以默认严格校验（无 CA）请求同一上游地址：绝不能复用上一步的连接。
	strictCfg := &listener.ListenCfg{
		Type:      config.PROXY_HTTPS,
		ProxyAddr: addr,
	}
	ev2, got2 := makeTestProxyEvent()
	ProxyEvent(strictCfg, ev2)
	if strings.Contains(*got2, "200 OK") {
		t.Fatalf("strict TLS location reused an insecure pooled connection! response: %q", *got2)
	}
	if !strings.Contains(*got2, "500") {
		t.Fatalf("expected 500 error response for untrusted upstream, got: %q", *got2)
	}
}

func makeTestProxyEvent() (*core.Event, *string) {
	client, server := net.Pipe()
	go func() {
		_ = client.Close()
	}()
	ev := core.NewEvent(&listener.Listener{Port: "80"}, server)
	ev.RR.Req = request.RequestInit(false)
	ev.RR.Req.ParseHeader([]byte("GET /ping HTTP/1.1\r\nHost: example.com\r\nConnection: keep-alive\r\n\r\n"))
	ev.RR.Res = response.ResponseInit()

	var written string
	ev.EventWrite = func(e *core.Event, _ []byte) error {
		written = e.RR.Res.FirstLine + "\r\n" + string(e.RR.Res.Body)
		return nil
	}
	return ev, &written
}
