package request

import (
	"runtime"
	"strings"
)

// MaxPathLength 是请求目标（路径 + 查询串）允许的最大长度。
// 超过直接按 400 拒绝：location 正则会作用在整条路径上，超长输入
// 既没有业务意义，也会放大回溯开销。
const MaxPathLength = 8192

// NormalizePath 规范化请求目标，返回规范化后的路径与查询串。
// ok=false 表示应当以 400 拒绝该请求。
//
// 规则（与 nginx 的 merge_slashes + 严格校验对齐）：
//   - 长度不超过 MaxPathLength
//   - 只解码一层 %xx；非法的百分号转义直接拒绝
//   - 解码后仍含 %xx（即二次编码，如 %252f）拒绝
//   - 解码后含反斜杠或控制字符拒绝
//   - 合并连续的 /
//   - 查询串原样保留，不参与规范化
//
// 不以 / 开头的请求目标：
//   - "*"（无查询串）按 asterisk-form 放行，由调用方按方法（仅 OPTIONS）校验
//   - "http://" / "https://" 绝对 URI 提取其 path+query 后走同一套规范化流程
//   - 其余形式直接拒绝（ok=false）
func NormalizePath(target string) (string, bool) {
	if len(target) == 0 || len(target) > MaxPathLength {
		return "", false
	}
	path, query := target, ""
	if i := strings.IndexByte(target, '?'); i >= 0 {
		path, query = target[:i], target[i:]
	}
	for i := 0; i < len(query); i++ {
		if query[i] < 0x20 || query[i] == 0x7f {
			return "", false
		}
	}
	if !strings.HasPrefix(path, "/") {
		if path == "*" && query == "" {
			return "*", true
		}
		absPath, ok := extractAbsoluteURIPath(path)
		if !ok {
			return "", false
		}
		path = absPath
	}

	decoded, ok := decodePercentOnce(path)
	if !ok {
		return "", false
	}
	// 二次编码：解码后仍能看出 %xx 说明客户端编了两层。
	if hasPercentEscape(decoded) {
		return "", false
	}
	if strings.ContainsRune(decoded, '\\') {
		return "", false
	}
	for i := 0; i < len(decoded); i++ {
		if decoded[i] < 0x20 || decoded[i] == 0x7f {
			return "", false
		}
	}

	merged := mergeSlashes(decoded)
	if merged == "" {
		merged = "/"
	}
<<<<<<< HEAD
	// Windows 语义下 "file." 与 "file " 会被文件系统归一成 "file"，
	// CON/NUL 这类保留名会被映射到设备。只在 Windows 上拒绝，
	// 其他平台保持原样（这类名字是合法文件名）。
	if runtime.GOOS == "windows" && !windowsPathSafe(merged) {
		return "", false
=======
	merged = collapseDotSegments(merged)
	// 原始 query 已在入口处按首个 '?' 切出；若 path 部分经 %3F 解码出现 '?'，
	// 重新编码为 %3F，避免合并 query 后把路径段误切进查询串。
	if strings.ContainsRune(merged, '?') {
		merged = strings.ReplaceAll(merged, "?", "%3F")
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
	}
	return merged + query, true
}

<<<<<<< HEAD
// windowsReservedNames 是 Windows 的设备保留名（不含扩展名时的判定基准）。
var windowsReservedNames = func() map[string]struct{} {
	names := []string{"CON", "PRN", "AUX", "NUL"}
	for i := 1; i <= 9; i++ {
		names = append(names, "COM"+string(rune('0'+i)), "LPT"+string(rune('0'+i)))
	}
	m := make(map[string]struct{}, len(names))
	for _, n := range names {
		m[n] = struct{}{}
	}
	return m
}()

// windowsPathSafe 逐段检查 Windows 下的危险名字：
// 以点或空格结尾的段、以及 CON/NUL/COM1 这类保留设备名（含带扩展名的形式）。
// "." 与 ".." 交给既有的路径逃逸检查处理，不在这里重复判。
func windowsPathSafe(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return false
		}
		base := seg
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		if _, reserved := windowsReservedNames[strings.ToUpper(strings.TrimSpace(base))]; reserved {
			return false
		}
	}
	return true
=======
// extractAbsoluteURIPath 从 http:// 或 https:// 绝对 URI 中提取以 "/" 开头的路径部分。
// 校验 authority 非空且不含空白、控制字符、反斜杠或 userinfo（@）。
func extractAbsoluteURIPath(raw string) (string, bool) {
	var rest string
	switch {
	case len(raw) >= len("http://") && strings.EqualFold(raw[:len("http://")], "http://"):
		rest = raw[len("http://"):]
	case len(raw) >= len("https://") && strings.EqualFold(raw[:len("https://")], "https://"):
		rest = raw[len("https://"):]
	default:
		return "", false
	}
	authority, absPath := rest, "/"
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		authority, absPath = rest[:slash], rest[slash:]
	}
	if len(authority) == 0 {
		return "", false
	}
	for i := 0; i < len(authority); i++ {
		c := authority[i]
		if c <= 0x20 || c == 0x7f || c == '\\' || c == '@' {
			return "", false
		}
	}
	return absPath, true
}

// collapseDotSegments 折叠路径内部的 "." 与 "segment/.."，防止 "/public/../admin"
// 在路由阶段命中 /public 绕过 /admin 的鉴权与方法限制；越出根 "/" 的前导 ".."
// 原样保留在最前面，交由静态层 staticPathInRoot 拒绝并记录 path_traversal 审计日志。
func collapseDotSegments(path string) string {
	if !strings.Contains(path, "/.") {
		return path
	}
	trailingSlash := len(path) > 1 && strings.HasSuffix(path, "/")
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	var leadingUp []string
	var stack []string
	for idx, seg := range parts {
		isLast := idx == len(parts)-1
		switch seg {
		case "":
			continue
		case ".":
			if isLast {
				trailingSlash = true
			}
		case "..":
			if isLast {
				trailingSlash = true
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			} else {
				leadingUp = append(leadingUp, "..")
			}
		default:
			stack = append(stack, seg)
		}
	}
	all := append(leadingUp, stack...)
	if len(all) == 0 {
		return "/"
	}
	out := "/" + strings.Join(all, "/")
	if trailingSlash && len(stack) > 0 {
		out += "/"
	}
	return out
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
}

// decodePercentOnce 解码一层百分号转义。非法转义（% 后面不是两位十六进制）
// 返回 false：RFC 3986 不允许裸 %。
func decodePercentOnce(path string) (string, bool) {
	if !strings.ContainsRune(path, '%') {
		return path, true
	}
	out := make([]byte, 0, len(path))
	for i := 0; i < len(path); i++ {
		if path[i] != '%' {
			out = append(out, path[i])
			continue
		}
		if i+2 >= len(path) {
			return "", false
		}
		high, ok1 := hexValue(path[i+1])
		low, ok2 := hexValue(path[i+2])
		if !ok1 || !ok2 {
			return "", false
		}
		out = append(out, high<<4|low)
		i += 2
	}
	return string(out), true
}

// hasPercentEscape 报告字符串里是否还有 %xx 形态（用于识别二次编码）。
func hasPercentEscape(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		if _, ok := hexValue(s[i+1]); !ok {
			continue
		}
		if _, ok := hexValue(s[i+2]); ok {
			return true
		}
	}
	return false
}

// mergeSlashes 把连续的 / 合并成一个，保留结尾的单个斜杠。
func mergeSlashes(path string) string {
	if !strings.Contains(path, "//") {
		return path
	}
	out := make([]byte, 0, len(path))
	prevSlash := false
	for i := 0; i < len(path); i++ {
		if path[i] == '/' {
			if prevSlash {
				continue
			}
			prevSlash = true
			out = append(out, path[i])
			continue
		}
		prevSlash = false
		out = append(out, path[i])
	}
	return string(out)
}

func hexValue(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}
