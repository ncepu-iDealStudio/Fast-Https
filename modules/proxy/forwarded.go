package proxy

import (
	"net"
	"strings"

	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
)

// hopByHopHeaders 是 RFC 7230 §6.1 定义、只对单跳连接有效的头。
// 转发前必须剥离：它们描述的是「客户端到本代理」这一段，
// 原样转给上游会污染上游连接语义（例如把 Transfer-Encoding 与
// 已经解好的固定长度 body 一起送出去）。
var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

// stripHopByHop 删除固定 hop-by-hop 头，以及 Connection 头里点名的扩展头。
// websocket 为 true 时保留并规范化 Upgrade/Connection：握手是本代理
// 主动发起的受控行为，不属于"透传"。
func stripHopByHop(req *request.Request, websocket bool) {
	if req == nil {
		return
	}
	for _, token := range strings.Split(req.HeaderFold("Connection"), ",") {
		name := strings.TrimSpace(token)
		if name == "" {
			continue
		}
		switch strings.ToLower(name) {
		case "keep-alive", "close", "upgrade":
			// keep-alive/close 描述跳数语义，由本代理重新决定；
			// upgrade 在 websocket 分支单独处理。
			continue
		}
		req.DelHeader(name)
	}
	for _, name := range hopByHopHeaders {
		if websocket && (strings.EqualFold(name, "Upgrade") || strings.EqualFold(name, "Connection")) {
			continue
		}
		req.DelHeader(name)
	}
	if websocket {
		upgrade := req.HeaderFold("Upgrade")
		// HTTP/2 里头部是小写；先删再写，避免留下同名的两个键。
		req.DelHeader("Upgrade")
		req.DelHeader("Connection")
		if upgrade != "" {
			req.SetHeader("Upgrade", upgrade, nil)
		}
		req.SetHeader("Connection", "Upgrade", nil)
	}
}

// applyForwardedHeaders 追加可信的 X-Forwarded-For，并按需改写 Host。
func applyForwardedHeaders(cfg *listener.ListenCfg, ev *core.Event) {
	if cfg == nil || ev == nil || ev.RR.Req == nil {
		return
	}
	req := ev.RR.Req
	// 运维显式配了 proxy_set_header X-Forwarded-For 就尊重它，
	// 不再叠加默认策略，避免出现"配置一个值、实际另一个值"。
	if !userSetsForwardedFor(cfg) {
		applyForwardedFor(req, cfg, remoteHost(ev))
	}
	if !cfg.PreserveHost && cfg.ProxyAddr != "" {
		req.DelHeader("Host")
		req.SetHeader("Host", upstreamHost(cfg.ProxyAddr), cfg)
	}
}

// userSetsForwardedFor 报告运维是否显式配置了 X-Forwarded-For。
func userSetsForwardedFor(cfg *listener.ListenCfg) bool {
	for _, item := range cfg.ProxySetHeader {
		if strings.EqualFold(strings.TrimSpace(item.HeaderKey), "X-Forwarded-For") {
			return true
		}
	}
	return false
}

// applyForwardedFor 实现默认策略：绝不信任客户端自带的 XFF。
// remote 不在 trusted_proxies 里时，直接把链替换成 remote；
// 只有链的上一跳是可信代理时才追加，并按 max_hops 截断。
func applyForwardedFor(req *request.Request, cfg *listener.ListenCfg, remote string) {
	if remote == "" {
		return
	}
	existing := strings.TrimSpace(req.HeaderFold("X-Forwarded-For"))
	if !isTrustedProxy(remote, cfg.ForwardedFor.TrustedProxies) {
		// 绝不信任客户端自带链路：直接替换成真实来源。
		req.DelHeader("X-Forwarded-For")
		req.SetHeader("X-Forwarded-For", remote, cfg)
		return
	}
	if existing == "" {
		req.DelHeader("X-Forwarded-For")
		req.SetHeader("X-Forwarded-For", remote, cfg)
		return
	}
	if maxHops := cfg.ForwardedFor.MaxHops; maxHops > 0 && countForwardedHops(existing) >= maxHops {
		logging.Safe().Warn().
			Str("reject_reason", "xff_max_hops").
			Str("reason", "xff_max_hops").
			Str("rule", "location.forwarded_for.max_hops").
			Str("remote_ip", remote).
			Msg("X-Forwarded-For chain reached max_hops, stop appending")
		return
	}
	req.DelHeader("X-Forwarded-For")
	req.SetHeader("X-Forwarded-For", existing+", "+remote, cfg)
}

// remoteHost 取客户端 IP，去掉端口与 IPv6 方括号。
func remoteHost(ev *core.Event) string {
	if ev == nil || ev.Conn == nil {
		return ""
	}
	addr := ev.Conn.RemoteAddr().String()
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return strings.Trim(addr, "[]")
}

// upstreamHost 从 host:port 形式的代理地址里取 Host 头值。
func upstreamHost(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	// 默认端口不写进 Host，避免上游按带端口的 Host 做严格匹配时 400。
	if port == "80" || port == "443" {
		return host
	}
	return net.JoinHostPort(host, port)
}

// isTrustedProxy 判断 remote 是否命中 trusted_proxies 里的 IP/CIDR。
func isTrustedProxy(remote string, trusted []string) bool {
	if len(trusted) == 0 {
		return false
	}
	ip := net.ParseIP(remote)
	if ip == nil {
		return false
	}
	for _, item := range trusted {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			if _, cidr, err := net.ParseCIDR(item); err == nil && cidr.Contains(ip) {
				return true
			}
			continue
		}
		if other := net.ParseIP(item); other != nil && other.Equal(ip) {
			return true
		}
	}
	return false
}

// countForwardedHops 数 X-Forwarded-For 里已有多少跳。
func countForwardedHops(xff string) int {
	n := 0
	for _, part := range strings.Split(xff, ",") {
		if strings.TrimSpace(part) != "" {
			n++
		}
	}
	return n
}
