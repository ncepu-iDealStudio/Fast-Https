package validate

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeTestCertPair(t *testing.T, certPath, keyPath string, keyPerm os.FileMode) {
	t.Helper()
	certPEM, keyPEM := generateTestCertPairPEM(t)
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatalf("write cert %s: %v", certPath, err)
	}
	if err := os.WriteFile(keyPath, keyPEM, keyPerm); err != nil {
		t.Fatalf("write key %s: %v", keyPath, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(keyPath, keyPerm); err != nil {
			t.Fatalf("chmod key %s: %v", keyPath, err)
		}
	}
}

func generateTestCertPairPEM(t *testing.T) ([]byte, []byte) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"test.local"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}

func TestValidateRejectsEmptyListenDuplicateListenInvalidZipAndUnknownType(t *testing.T) {
	dir := t.TempDir()
	writeCfg := func(body string) string {
		p := filepath.Join(dir, "fast-https.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "empty listen list",
			body: `{"http": {"server": [{"listen": [], "server_name": "a.local", "location": [{"url": "/", "type": "local", "root": "."}]}]}}`,
			want: "listen must be non-empty",
		},
		{
			name: "fractional listen",
			body: `{"http": {"server": [{"listen": 80.5, "server_name": "a.local", "location": [{"url": "/", "type": "local", "root": "."}]}]}}`,
			want: "integer",
		},
		{
			name: "duplicate listen port in same server",
			body: `{"http": {"server": [{"listen": ["80", "80"], "server_name": "a.local", "location": [{"url": "/", "type": "local", "root": "."}]}]}}`,
			want: "duplicate listen port 80",
		},
		{
			name: "unknown location type",
			body: `{"http": {"server": [{"listen": 80, "server_name": "a.local", "location": [{"url": "/", "type": "static_typo", "root": "."}]}]}}`,
			want: "location[0].type is invalid",
		},
		{
			name: "unsupported zip algorithm",
			body: `{"http": {"server": [{"listen": 80, "server_name": "a.local", "location": [{"url": "/", "type": "local", "root": ".", "zip": ["gzip", "deflate"]}]}]}}`,
			want: "unsupported compression",
		},
		{
			name: "valid case-insensitive zip",
			body: `{"http": {"server": [{"listen": 80, "server_name": "a.local", "location": [{"url": "/", "type": "local", "root": ".", "zip": ["GZIP", " Br "]}]}]}}`,
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateConfigFile(writeCfg(tc.body))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("expected valid config, got: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateCertKeyPairMismatchAndPermissions(t *testing.T) {
	dir := t.TempDir()
	cert1, _ := generateTestCertPairPEM(t)
	_, key2 := generateTestCertPairPEM(t)

	certPath := filepath.Join(dir, "mismatch.pem")
	keyPath := filepath.Join(dir, "mismatch-key.pem")
	if err := os.WriteFile(certPath, cert1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, key2, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := `{"http": {"server": [{"listen": "8443 ssl", "server_name": "tls.local",
		"ssl_certificate": "mismatch.pem", "ssl_certificate_key": "mismatch-key.pem",
		"location": [{"url": "/", "type": "local", "root": "."}]}]}}`
	cfgPath := filepath.Join(dir, "fast-https.json")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := ValidateConfigFile(cfgPath); err == nil || !strings.Contains(err.Error(), "invalid certificate/key pair") {
		t.Fatalf("mismatched cert/key should fail validation, got: %v", err)
	}

	// 写入配对的证书与过宽权限的私钥，应校验通过并产出权限告警。
	if runtime.GOOS != "windows" {
		writeTestCertPair(t, certPath, keyPath, 0o644)
		warnings, err := ValidateConfigFileWithWarnings(cfgPath)
		if err != nil {
			t.Fatalf("valid paired cert/key should pass: %v", err)
		}
		joined := strings.Join(warnings, "\n")
		if !strings.Contains(joined, "overly permissive mode") {
			t.Fatalf("expected permission warning for 0644 key, got warnings: %v", warnings)
		}
	}
}
