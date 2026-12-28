package safe

import (
	"fast-https/config"
	"fast-https/core"
	"net/netip"
	"strings"
)

// ClientIP 返回用于限流、黑名单与安全审计的客户端 IP（SAFE-006）：
//   - 默认返回直连 TCP 对端 IP（RemoteIP）；
//   - 仅当配置了 set_real_ip_from（或 real_ip_header + trusted_proxies）且直连对端命中受信网段时，
//     才从 real_ip_header 中提取真实客户端 IP；
//   - 对 X-Forwarded-For 严格从右往左剥离受信代理 IP，取第一个非受信的合法 IP，防止攻击者在左侧伪造。
func ClientIP(ev *core.Event) string {
	peer := RemoteIP(ev)
	if peer == "" || ev == nil || ev.RR.Req == nil {
		return peer
	}
	proxyCfg := config.Current().Proxy
	prefixes := proxyCfg.EffectiveRealIPPrefixes()
	if len(prefixes) == 0 {
		return peer
	}
	peerAddr, err := netip.ParseAddr(peer)
	if err != nil || !prefixListContains(prefixes, peerAddr.Unmap()) {
		return peer
	}
	hdr := proxyCfg.EffectiveRealIPHeader()
	if hdr == "" {
		return peer
	}
	raw := strings.TrimSpace(ev.RR.Req.HeaderFold(hdr))
	if raw == "" {
		return peer
	}
	if strings.EqualFold(hdr, "X-Forwarded-For") {
		if extracted := extractFromXFF(raw, prefixes); extracted != "" {
			return extracted
		}
		return peer
	}
	if addr, ok := parseNormalizedAddr(raw); ok {
		return addr.String()
	}
	return peer
}

// isPreHTTPTrustedPeer 报告当前是否处于“建连阶段（HTTP 请求头尚未解析）且对端是受信代理”。
// 该状态下跳过按代理节点 IP 限流/黑名单，延迟到 HTTP 头解析完成后按 ClientIP 执行。
func isPreHTTPTrustedPeer(ev *core.Event) bool {
	if ev == nil || ev.Conn == nil || ev.Conn.RemoteAddr() == nil {
		return false
	}
	if ev.RR.Req != nil && ev.RR.Req.Method != "" {
		return false
	}
	return config.Current().Proxy.IsRealIPTrusted(ev.Conn.RemoteAddr().String())
}

// extractFromXFF 从右往左剥离受信代理网段内的 IP，返回第一个非受信的合法 IP；
// 若链上所有合法 IP 均在受信网段内，返回最左侧合法 IP。
func extractFromXFF(raw string, trusted []netip.Prefix) string {
	parts := strings.Split(raw, ",")
	var leftmostValid string
	for i := len(parts) - 1; i >= 0; i-- {
		addr, ok := parseNormalizedAddr(parts[i])
		if !ok {
			// 遇到无法解析的伪造项立即停止，避免继续向左信任不可信数据。
			break
		}
		leftmostValid = addr.String()
		if !prefixListContains(trusted, addr) {
			return addr.String()
		}
	}
	return leftmostValid
}

func parseNormalizedAddr(raw string) (netip.Addr, bool) {
	norm := normalizeIP(strings.TrimSpace(raw))
	addr, err := netip.ParseAddr(norm)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func prefixListContains(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
