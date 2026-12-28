package proxy

import (
	"bytes"
	"errors"
	"fast-https/config"
	"net"
	"strings"
	"testing"
)

func withProxyLimits(t *testing.T, maxHeader, maxBody int) {
	t.Helper()
	prevCfg := config.Current()
	prevMIME := config.MIME()
	cfg := *prevCfg
	cfg.Limit.MaxHeaderSize = maxHeader
	cfg.Limit.MaxBodySize = maxBody
	config.Store(&cfg, prevMIME)
	t.Cleanup(func() { config.Store(prevCfg, prevMIME) })
}

// TestTryToParseReturnsExplicitState 回归 S-09a：tryToParse 以 (need, parseState)
// 显式区分状态与待读字节数，不再混用负数魔法值。
func TestTryToParseReturnsExplicitState(t *testing.T) {
	withProxyLimits(t, 4096, 1024)

	cases := []struct {
		name      string
		raw       string
		wantNeed  int
		wantState parseState
	}{
		{"short", "HT", 0, parseNeedHeader},
		{"incomplete header", "HTTP/1.1 200 OK\r\nHost: a", 0, parseNeedHeader},
		{"complete body", "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok", 0, parseDone},
		{"need more body", "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n1234", 6, parseNeedMoreBody},
		{"chunked", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", 0, parseChunked},
		{"close delimited", "HTTP/1.1 200 OK\r\n\r\npart", 0, parseCloseDelimited},
		{"interim 103", "HTTP/1.1 103 Early Hints\r\nLink: </a.css>\r\n\r\n", 0, parseInterim},
		{"bad cl", "HTTP/1.1 200 OK\r\nContent-Length: -5\r\n\r\n", 0, parseBadFraming},
		{"oversized cl", "HTTP/1.1 200 OK\r\nContent-Length: 2048\r\n\r\n", 0, parseBodyTooLarge},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rka := &ReadKeepAlive{}
			need, state := rka.tryToParse([]byte(tc.raw))
			if need != tc.wantNeed || state != tc.wantState {
				t.Fatalf("tryToParse() = (%d, %v), want (%d, %v)", need, state, tc.wantNeed, tc.wantState)
			}
		})
	}
}

// TestConnectionCloseDecodesChunkedUpstream 回归 S-09b：Connection: close 分支
// 收到上游 chunked 响应时必须解码并重写 Content-Length、移除 Transfer-Encoding。
func TestConnectionCloseDecodesChunkedUpstream(t *testing.T) {
	withProxyLimits(t, 4096, 4096)

	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_, _ = server.Write([]byte(
			"HTTP/1.1 200 OK\r\n" +
				"Content-Type: text/plain\r\n" +
				"Transfer-Encoding: chunked\r\n\r\n" +
				"5\r\nhello\r\n6\r\n world\r\n0\r\n\r\n",
		))
	}()

	rcc := &ReadConnectionClose{p: newMatrixProxy(client)}
	data, err := rcc.proxyReadAll()
	if err != nil {
		t.Fatalf("proxyReadAll err = %v", err)
	}
	head, body, ok := bytes.Cut(data, []byte("\r\n\r\n"))
	if !ok {
		t.Fatalf("missing header terminator: %q", data)
	}
	if strings.Contains(strings.ToLower(string(head)), "transfer-encoding") {
		t.Fatalf("Transfer-Encoding must be removed after decoding:\n%s", head)
	}
	if !strings.Contains(string(head), "Content-Length: 11") {
		t.Fatalf("Content-Length should be 11:\n%s", head)
	}
	if string(body) != "hello world" {
		t.Fatalf("decoded body = %q, want %q", body, "hello world")
	}
}

// TestUpstreamReadMemoryLimits 回归 S-09c：keep-alive 读头分支与 Connection: close
// 的读头、读体分支均受上限保护，不得被恶意上游撑爆内存。
func TestUpstreamReadMemoryLimits(t *testing.T) {
	withProxyLimits(t, 128, 256)

	t.Run("keepalive oversized header rejected", func(t *testing.T) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			_, _ = server.Write([]byte("HTTP/1.1 200 OK\r\nX-Pad: " + strings.Repeat("a", 200) + "\r\n\r\n"))
		}()

		rka := &ReadKeepAlive{p: newMatrixProxy(client)}
		err := rka.proxyKeepAlive()
		_ = client.Close()
		if !errors.Is(err, ProxyErrorUpstreamBodyTooLarge) {
			t.Fatalf("proxyKeepAlive err = %v, want ProxyErrorUpstreamBodyTooLarge", err)
		}
	})

	t.Run("close branch oversized header rejected", func(t *testing.T) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			_, _ = server.Write([]byte("HTTP/1.1 200 OK\r\nX-Pad: " + strings.Repeat("b", 200)))
		}()

		rcc := &ReadConnectionClose{p: newMatrixProxy(client)}
		_, err := rcc.proxyReadAll()
		if !errors.Is(err, ProxyErrorUpstreamBodyTooLarge) {
			t.Fatalf("proxyReadAll oversized header err = %v, want ProxyErrorUpstreamBodyTooLarge", err)
		}
	})

	t.Run("close branch oversized body rejected", func(t *testing.T) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			_, _ = server.Write([]byte("HTTP/1.1 200 OK\r\n\r\n" + strings.Repeat("c", 300)))
		}()

		rcc := &ReadConnectionClose{p: newMatrixProxy(client)}
		_, err := rcc.proxyReadAll()
		if !errors.Is(err, ProxyErrorUpstreamBodyTooLarge) {
			t.Fatalf("proxyReadAll oversized body err = %v, want ProxyErrorUpstreamBodyTooLarge", err)
		}
	})
}
