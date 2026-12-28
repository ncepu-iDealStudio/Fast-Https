package proxy

import (
	"context"
	"fast-https/config"
	"testing"
	"time"
)

func TestNormalizeUpstreamAddrIPv6AndDefaultPorts(t *testing.T) {
	tests := []struct {
		name      string
		addr      string
		proxyType int
		want      string
	}{
		{"ipv4_no_port_http", "127.0.0.1", int(config.PROXY_HTTP), "127.0.0.1:80"},
		{"ipv4_no_port_https", "127.0.0.1", int(config.PROXY_HTTPS), "127.0.0.1:443"},
		{"ipv4_with_port", "127.0.0.1:8080", int(config.PROXY_HTTP), "127.0.0.1:8080"},
		{"host_no_port_http", "backend.internal", int(config.PROXY_HTTP), "backend.internal:80"},
		{"host_with_port", "backend.internal:9000", int(config.PROXY_HTTPS), "backend.internal:9000"},
		{"ipv6_bare_http", "::1", int(config.PROXY_HTTP), "[::1]:80"},
		{"ipv6_bare_https", "2001:db8::1", int(config.PROXY_HTTPS), "[2001:db8::1]:443"},
		{"ipv6_bracketed_no_port", "[::1]", int(config.PROXY_HTTP), "[::1]:80"},
		{"ipv6_with_port", "[::1]:8443", int(config.PROXY_HTTPS), "[::1]:8443"},
		{"host_empty_port", "backend.internal:", int(config.PROXY_HTTP), "backend.internal:80"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeUpstreamAddr(tc.addr, tc.proxyType); got != tc.want {
				t.Fatalf("normalizeUpstreamAddr(%q, %d) = %q, want %q", tc.addr, tc.proxyType, got, tc.want)
			}
		})
	}
}

func TestDialUpstreamContextRespectsCancellation(t *testing.T) {
	// PRX-001: 已取消的 ctx 应立即中断拨号，不等待操作系统默认 TCP 超时。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	_, err := dialUpstreamContext(ctx, "192.0.2.1:80", int(config.PROXY_HTTP), config.ProxySSL{})
	if err == nil {
		t.Fatal("expected dial error on canceled context")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("dialUpstreamContext took too long on canceled ctx: %v", time.Since(start))
	}
}
