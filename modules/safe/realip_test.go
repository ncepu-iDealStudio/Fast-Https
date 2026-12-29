package safe

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"net"
	"net/netip"
	"testing"
)

type stubAddrConn struct {
	net.Conn
	remote string
}

func (c stubAddrConn) Close() error { return nil }

func (c stubAddrConn) RemoteAddr() net.Addr {
	addr, err := net.ResolveTCPAddr("tcp", c.remote)
	if err == nil {
		return addr
	}
	return &net.TCPAddr{IP: net.ParseIP(c.remote)}
}

func makeRealIPEvent(peerAddr, method string, headers map[string]string) *core.Event {
	req := request.RequestInit(false)
	req.Method = method
	for k, v := range headers {
		req.Headers[k] = v
	}
	return &core.Event{
		Conn: stubAddrConn{remote: peerAddr},
		RR: core.RRcircle{
			Req: req,
			Res: response.ResponseInit(),
		},
		EventWrite: func(_ *core.Event, _ []byte) error { return nil },
	}
}

func TestClientIPTrustedProxyRightToLeftAndSpoofDefense(t *testing.T) {
	prevProxy := config.Current().Proxy
	t.Cleanup(func() { config.Current().Proxy = prevProxy })

	config.Current().Proxy.RealIPHeader = "X-Forwarded-For"
	config.Current().Proxy.RealIPPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}

	// 1. 场景 A（经过受信 CDN，攻击者在左侧伪造 1.1.1.1）：从右往左取第一个非受信 IP 203.0.113.99
	evA := makeRealIPEvent("10.0.0.5:54321", "GET", map[string]string{
		"X-Forwarded-For": "1.1.1.1, 203.0.113.99",
	})
	if got := ClientIP(evA); got != "203.0.113.99" {
		t.Fatalf("scenario A: ClientIP = %q, want 203.0.113.99", got)
	}

	// 2. 多层受信代理（CDN 10.0.0.5 -> 内网 LB 10.0.1.8）：剥掉全部受信代理后取 203.0.113.99
	evMulti := makeRealIPEvent("10.0.1.8:54321", "GET", map[string]string{
		"X-Forwarded-For": "1.1.1.1, 203.0.113.99, 10.0.0.5",
	})
	if got := ClientIP(evMulti); got != "203.0.113.99" {
		t.Fatalf("multi-hop: ClientIP = %q, want 203.0.113.99", got)
	}

	// 3. 场景 B（攻击者绕过 CDN 直连，伪造 XFF）：TCP 来源非受信，彻底忽略 XFF
	evB := makeRealIPEvent("203.0.113.99:12345", "GET", map[string]string{
		"X-Forwarded-For": "1.1.1.1",
	})
	if got := ClientIP(evB); got != "203.0.113.99" {
		t.Fatalf("scenario B: ClientIP = %q, want 203.0.113.99", got)
	}

	// 4. X-Real-IP 单值头
	config.Current().Proxy.RealIPHeader = "X-Real-IP"
	evReal := makeRealIPEvent("10.0.0.5:54321", "GET", map[string]string{
		"X-Real-IP": "198.51.100.7",
	})
	if got := ClientIP(evReal); got != "198.51.100.7" {
		t.Fatalf("X-Real-IP: ClientIP = %q, want 198.51.100.7", got)
	}
}

func TestTrustedPeerDefersStage1AndEnforcesStage2ByRealIP(t *testing.T) {
	prevProxy := config.Current().Proxy
	prevLimit := config.Current().Limit
	prevBL := config.Current().BlackList
	t.Cleanup(func() {
		config.Current().Proxy = prevProxy
		config.Current().Limit = prevLimit
		config.Current().BlackList = prevBL
		Init()
	})

	config.Current().Proxy.RealIPHeader = "X-Forwarded-For"
	config.Current().Proxy.RealIPPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	config.Current().Limit.Rate = 1
	config.Current().Limit.Burst = 1
	config.Current().BlackList = []string{"203.0.113.77"}
	Init()

	// 阶段 1（HTTP 头尚未解析，Method == ""）：来自受信 CDN 的连接必须跳过按 CDN IP 限流/黑名单
	preHTTP := makeRealIPEvent("10.0.0.5:54321", "", nil)
	if !Bucket(preHTTP) {
		t.Fatal("stage 1 Bucket must defer for trusted real_ip peer")
	}
	if IsInBlacklist(preHTTP) {
		t.Fatal("stage 1 IsInBlacklist must defer for trusted real_ip peer")
	}

	// 阶段 2（已解析 HTTP 头）：黑名单真实 IP 203.0.113.77 必须被拦截
	evBlocked := makeRealIPEvent("10.0.0.5:54321", "GET", map[string]string{
		"X-Forwarded-For": "203.0.113.77",
	})
	if !IsInBlacklist(evBlocked) {
		t.Fatal("stage 2 IsInBlacklist must block real client IP 203.0.113.77")
	}

	// 阶段 2：不同真实用户在同一个 CDN 节点 10.0.0.5 下拥有独立令牌桶，互不影响
	evUser1a := makeRealIPEvent("10.0.0.5:54321", "GET", map[string]string{"X-Forwarded-For": "198.51.100.1"})
	evUser1b := makeRealIPEvent("10.0.0.5:54321", "GET", map[string]string{"X-Forwarded-For": "198.51.100.1"})
	evUser2 := makeRealIPEvent("10.0.0.5:54321", "GET", map[string]string{"X-Forwarded-For": "198.51.100.2"})
	if !Bucket(evUser1a) {
		t.Fatal("user1 first request should pass")
	}
	if Bucket(evUser1b) {
		t.Fatal("user1 second immediate request should be rate-limited")
	}
	if !Bucket(evUser2) {
		t.Fatal("user2 behind same CDN must have independent rate-limit bucket")
	}
}
