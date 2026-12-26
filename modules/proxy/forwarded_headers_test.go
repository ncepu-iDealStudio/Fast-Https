package proxy

import (
	"strings"
	"testing"
<<<<<<< HEAD

	"fast-https/config"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
=======
	"time"
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
)

// newReq 构造一个带常用头的请求，用于验证 ChangeHead 的头部加工。
func newReq(headers map[string]string) *request.Request {
	req := request.RequestInit(false)
	for k, v := range headers {
		req.SetHeader(k, v, nil)
	}
	return req
}
<<<<<<< HEAD

// R-06：hop-by-hop 头以及 Connection 点名的扩展头都不能转给上游；
// WebSocket 的 Upgrade 握手必须保留。
func TestStripHopByHopHeaders(t *testing.T) {
	req := newReq(map[string]string{
		"Connection":          "keep-alive, X-Hop",
		"X-Hop":               "should-be-dropped",
		"Proxy-Authorization": "Basic Zm9vOmJhcg==",
		"TE":                  "trailers",
		"Keep-Alive":          "timeout=5",
		"Transfer-Encoding":   "chunked",
		"X-Keep":              "kept",
	})

	stripHopByHop(req, false)

	for _, name := range []string{"Connection", "X-Hop", "Proxy-Authorization", "TE", "Keep-Alive", "Transfer-Encoding"} {
		if got := req.HeaderFold(name); got != "" {
			t.Fatalf("%s 应被剥离，实际仍为 %q", name, got)
		}
	}
	if got := req.HeaderFold("X-Keep"); got != "kept" {
		t.Fatalf("普通业务头不应被删除，实际 %q", got)
	}
}

func TestStripHopByHopKeepsWebSocketUpgrade(t *testing.T) {
	req := newReq(map[string]string{
		"Connection": "Upgrade",
		"Upgrade":    "websocket",
		"TE":         "trailers",
	})

	stripHopByHop(req, true)

	if got := req.HeaderFold("Upgrade"); got != "websocket" {
		t.Fatalf("WebSocket 的 Upgrade 头必须保留，实际 %q", got)
	}
	if got := req.HeaderFold("Connection"); !strings.EqualFold(got, "Upgrade") {
		t.Fatalf("Connection 应被规范化为 Upgrade，实际 %q", got)
	}
	if got := req.HeaderFold("TE"); got != "" {
		t.Fatalf("TE 仍应被剥离，实际 %q", got)
	}
}

// R-05：默认不信任客户端自带的 XFF，直接替换成真实来源。
func TestForwardedForReplacesForgedChain(t *testing.T) {
	req := newReq(map[string]string{"X-Forwarded-For": "10.0.0.1"})
	cfg := &listener.ListenCfg{}

	applyForwardedFor(req, cfg, "203.0.113.9")

	if got := req.HeaderFold("X-Forwarded-For"); got != "203.0.113.9" {
		t.Fatalf("来自非可信代理的伪造链路必须被替换，实际 %q", got)
	}
}

// R-05：上一跳是可信代理时追加，而不是覆盖。
func TestForwardedForAppendsFromTrustedProxy(t *testing.T) {
	req := newReq(map[string]string{"X-Forwarded-For": "198.51.100.7"})
	cfg := &listener.ListenCfg{
		ForwardedFor: config.ForwardedFor{TrustedProxies: []string{"10.0.0.0/8"}},
	}

	applyForwardedFor(req, cfg, "10.1.2.3")

	if got := req.HeaderFold("X-Forwarded-For"); got != "198.51.100.7, 10.1.2.3" {
		t.Fatalf("可信代理链路应追加，实际 %q", got)
	}
}

// R-05：链路达到 max_hops 后不再追加，避免无限增长。
func TestForwardedForStopsAtMaxHops(t *testing.T) {
	req := newReq(map[string]string{"X-Forwarded-For": "198.51.100.7, 203.0.113.5"})
	cfg := &listener.ListenCfg{
		ForwardedFor: config.ForwardedFor{MaxHops: 2, TrustedProxies: []string{"10.0.0.0/8"}},
	}

	applyForwardedFor(req, cfg, "10.1.2.3")

	if got := req.HeaderFold("X-Forwarded-For"); got != "198.51.100.7, 203.0.113.5" {
		t.Fatalf("达到 max_hops 后不应再追加，实际 %q", got)
	}
}

// R-12：204/304/HEAD 没有 body；1xx 是中间响应，不能当成最终响应。
func TestBodylessResponse(t *testing.T) {
	for _, tc := range []struct {
		firstLine string
		method    string
		want      bool
	}{
		{"HTTP/1.1 204 No Content", "GET", true},
		{"HTTP/1.1 304 Not Modified", "GET", true},
		{"HTTP/1.1 200 OK", "HEAD", true},
		{"HTTP/1.1 100 Continue", "GET", false},
		{"HTTP/1.1 200 OK", "GET", false},
	} {
		if got := bodylessResponse(tc.firstLine, tc.method); got != tc.want {
			t.Fatalf("bodylessResponse(%q, %q) = %t, want %t", tc.firstLine, tc.method, got, tc.want)
		}
	}
}
=======
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
