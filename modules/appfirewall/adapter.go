// adapter.go 把自研解析结果适配成 GuardianWAF 需要的 *http.Request，
// 并提供客户端真实 IP 提取与日志路径脱敏辅助。
package appfirewall

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"fast-https/config"
	"fast-https/core"
)

const maxLogPathLen = 256

// toHTTPRequest 从已解析的 core.Event 合成检测专用的 *http.Request。
//
// 调用时机在 body 完整缓冲之后（受 MaxBodySize 上限约束），
// Body 通过 bytes.NewReader 构造只读视图，零拷贝且绝不修改原始业务请求。
// 故意不做 URL 解码：原始形态对检测编码绕过更有利。
func toHTTPRequest(ev *core.Event) *http.Request {
	req := ev.RR.Req
	path, query := splitRequestURI(req.Path)

	h := make(http.Header, len(req.Headers))
	for k, v := range req.Headers {
		// Cookie 允许按 "; " 拼接，其它头保持规范键名直接赋值避免二次分配。
		h[k] = []string{v}
	}

	remoteAddr := ""
	if ev.Conn != nil && ev.Conn.RemoteAddr() != nil {
		remoteAddr = ev.Conn.RemoteAddr().String()
	}

	proto := "HTTP/1.1"
	protoMajor := 1
	protoMinor := 1
	switch {
	case strings.HasPrefix(req.Protocol, "HTTP/2"):
		proto = "HTTP/2.0"
		protoMajor = 2
		protoMinor = 0
	case req.Protocol == "HTTP/1.0":
		proto = "HTTP/1.0"
		protoMinor = 0
	case strings.HasPrefix(req.Protocol, "HTTP/1."):
		proto = "HTTP/1.1"
	case req.H2:
		proto = "HTTP/2.0"
		protoMajor = 2
		protoMinor = 0
	}

	bodyBytes := req.Body.Bytes()

	return &http.Request{
		Method:        req.Method,
		URL:           &url.URL{Path: path, RawPath: path, RawQuery: query},
		Host:          req.GetHost(),
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(bodyBytes)),
		ContentLength: int64(len(bodyBytes)),
		RemoteAddr:    remoteAddr,
		RequestURI:    req.Path,
		Proto:         proto,
		ProtoMajor:    protoMajor,
		ProtoMinor:    protoMinor,
	}
}

// splitRequestURI 把 RequestURI 切成路径与原始 query。
// "?" 后的内容原样作为 RawQuery（不做解码）。
func splitRequestURI(uri string) (string, string) {
	if i := strings.IndexByte(uri, '?'); i >= 0 {
		return uri[:i], uri[i+1:]
	}
	return uri, ""
}

// sanitizeLogPath 剥离 query，只输出有效 UTF-8，替换控制字符和行分隔符，
// 并限制路径字段总字节数（含截断标记）。仅用于 WAF 安全日志。
func sanitizeLogPath(uri string) string {
	p, _ := splitRequestURI(uri)
	if p == "" {
		return "/"
	}
	const marker = "..."
	budget := maxLogPathLen
	truncated := len(p) > maxLogPathLen
	if truncated {
		budget -= len(marker)
	}
	var b strings.Builder
	b.Grow(min(len(p), maxLogPathLen))
	for len(p) > 0 && b.Len() < budget {
		r, size := utf8.DecodeRuneInString(p)
		if (r == utf8.RuneError && size == 1) || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			b.WriteByte(' ')
		} else {
			if b.Len()+size > budget {
				break
			}
			b.WriteString(p[:size])
		}
		p = p[size:]
	}
	if truncated && len(p) > 0 {
		b.WriteString(marker)
	}
	return b.String()
}

// clientIP 提取用于安全日志与限频桶的客户端 IP（与 modules/safe 的 SAFE-006 口径一致）：
//   - 未配置 set_real_ip_from / trusted_proxies 或直连对端不在受信列表时，严格返回直连 RemoteAddr；
//   - 配置了 set_real_ip_from / real_ip_header 且直连对端受信时，按 real_ip_header 提取；
//   - 仅配置 trusted_proxies 时，保持向后兼容地自右向左解析 X-Forwarded-For；
//   - 解析 X-Forwarded-For 遇到非法项即停止，绝不信任客户端左侧伪造的 IP。
func clientIP(ev *core.Event) string {
	direct := remoteIP(ev)
	if direct == "" || ev == nil || ev.RR.Req == nil {
		return direct
	}
	cfg := config.Current()
	if cfg == nil {
		return direct
	}
	directAddr, err := netip.ParseAddr(direct)
	if err != nil {
		return direct
	}
	directAddr = directAddr.Unmap()

	// 优先遵循 SAFE-006 的 set_real_ip_from + real_ip_header 配置。
	if prefixes := cfg.Proxy.EffectiveRealIPPrefixes(); len(prefixes) > 0 {
		if !ipInTrustedConfig(directAddr, prefixes, nil) {
			return directAddr.String()
		}
		hdr := cfg.Proxy.EffectiveRealIPHeader()
		if hdr == "" {
			return directAddr.String()
		}
		raw := strings.TrimSpace(ev.RR.Req.HeaderFold(hdr))
		if raw == "" {
			return directAddr.String()
		}
		if strings.EqualFold(hdr, "X-Forwarded-For") {
			return extractFromXFF(raw, directAddr, prefixes, nil)
		}
		if addr, ok := parseLogClientAddr(raw); ok {
			return addr.String()
		}
		return directAddr.String()
	}

	// 向后兼容：未配置 real_ip_header / set_real_ip_from，但配置了 proxy.trusted_proxies。
	if len(cfg.Proxy.TrustedPrefixes) == 0 && len(cfg.Proxy.TrustedProxies) == 0 {
		return directAddr.String()
	}
	if !ipInTrustedConfig(directAddr, cfg.Proxy.TrustedPrefixes, cfg.Proxy.TrustedProxies) {
		return directAddr.String()
	}
	xff := ev.RR.Req.HeaderFold("X-Forwarded-For")
	if xff == "" {
		return directAddr.String()
	}
	return extractFromXFF(xff, directAddr, cfg.Proxy.TrustedPrefixes, cfg.Proxy.TrustedProxies)
}

func extractFromXFF(xff string, fallback netip.Addr, prefixes []netip.Prefix, rawTrusted []string) string {
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		addr, ok := parseLogClientAddr(parts[i])
		if !ok {
			// 右起遇到非法项即停止，避免跳过垃圾项误信其左侧客户端伪造的 IP。
			return fallback.String()
		}
		if !ipInTrustedConfig(addr, prefixes, rawTrusted) {
			return addr.String()
		}
	}
	return fallback.String()
}

func parseLogClientAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	} else {
		s = strings.Trim(s, "[]")
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func ipInTrustedConfig(addr netip.Addr, prefixes []netip.Prefix, raw []string) bool {
	if len(prefixes) > 0 {
		for _, pfx := range prefixes {
			if pfx.Contains(addr) {
				return true
			}
		}
		return false
	}
	return ipInTrusted(addr, raw)
}

func ipInTrusted(addr netip.Addr, trusted []string) bool {
	for _, raw := range trusted {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if pfx, err := netip.ParsePrefix(item); err == nil {
			if pfx.Contains(addr) {
				return true
			}
			continue
		}
		if a, err := netip.ParseAddr(item); err == nil && a.Unmap() == addr {
			return true
		}
	}
	return false
}

func remoteIP(ev *core.Event) string {
	if ev == nil || ev.Conn == nil || ev.Conn.RemoteAddr() == nil {
		return ""
	}
	addr := ev.Conn.RemoteAddr().String()
	if host, _, err := net.SplitHostPort(addr); err == nil {
		if parsed, err := netip.ParseAddr(host); err == nil {
			return parsed.Unmap().String()
		}
		return host
	}
	trimmed := strings.Trim(addr, "[]")
	if parsed, err := netip.ParseAddr(trimmed); err == nil {
		return parsed.Unmap().String()
	}
	return trimmed
}

func reqProto(ev *core.Event) string {
	if ev == nil || ev.RR.Req == nil {
		return ""
	}
	if strings.HasPrefix(ev.RR.Req.Protocol, "HTTP/2") {
		return "HTTP/2"
	}
	if ev.RR.Req.Protocol != "" {
		return ev.RR.Req.Protocol
	}
	if ev.RR.Req.H2 {
		return "HTTP/2"
	}
	return "HTTP/1.1"
}
