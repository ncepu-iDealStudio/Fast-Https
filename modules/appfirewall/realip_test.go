package appfirewall

import (
	"net"
	"net/netip"
	"testing"

	"fast-https/config"
)

func TestClientIPAlignsWithRealIPHeaderAndSetRealIPFrom(t *testing.T) {
	prevProxy := config.Current().Proxy
	t.Cleanup(func() { config.Current().Proxy = prevProxy })

	p := prevProxy
	p.RealIPHeader = "X-Real-IP"
	p.SetRealIPFrom = []string{"10.0.0.0/8"}
	p.RealIPPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	config.Current().Proxy = p

	// 来自受信代理，应提取 X-Real-IP（并规范化 IPv4-mapped IPv6）
	evTrusted := testEvent("GET", "/api", "")
	evTrusted.Conn = &nopConn{remote: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 50000}}
	evTrusted.RR.Req.Headers["X-Real-IP"] = "::ffff:198.51.100.42"
	if got := clientIP(evTrusted); got != "198.51.100.42" {
		t.Fatalf("trusted peer with X-Real-IP: got %q, want 198.51.100.42", got)
	}

	// 来自非受信直连客户端，必须忽略伪造的 X-Real-IP
	evUntrusted := testEvent("GET", "/api", "")
	evUntrusted.Conn = &nopConn{remote: &net.TCPAddr{IP: net.ParseIP("203.0.113.9"), Port: 50001}}
	evUntrusted.RR.Req.Headers["X-Real-IP"] = "198.51.100.99"
	if got := clientIP(evUntrusted); got != "203.0.113.9" {
		t.Fatalf("untrusted peer must ignore X-Real-IP: got %q, want 203.0.113.9", got)
	}
}

func TestClientIPXFFStopsAtMalformedEntry(t *testing.T) {
	prevProxy := config.Current().Proxy
	t.Cleanup(func() { config.Current().Proxy = prevProxy })

	p := prevProxy
	p.RealIPHeader = ""
	p.SetRealIPFrom = nil
	p.RealIPPrefixes = nil
	p.TrustedProxies = []string{"10.0.0.0/8"}
	p.TrustedPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	config.Current().Proxy = p

	ev := testEvent("GET", "/api", "")
	ev.Conn = &nopConn{remote: &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 50002}}
	ev.RR.Req.Headers["X-Forwarded-For"] = "198.51.100.7, not-an-ip, 10.0.0.2"
	if got := clientIP(ev); got != "10.0.0.5" {
		t.Fatalf("malformed XFF entry must fall back to direct peer: got %q, want 10.0.0.5", got)
	}

	evValid := testEvent("GET", "/api", "")
	evValid.Conn = &nopConn{remote: &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 50003}}
	evValid.RR.Req.Headers["X-Forwarded-For"] = "1.2.3.4, 198.51.100.8, 10.0.0.2"
	if got := clientIP(evValid); got != "198.51.100.8" {
		t.Fatalf("valid XFF must return rightmost non-trusted IP: got %q, want 198.51.100.8", got)
	}
}
