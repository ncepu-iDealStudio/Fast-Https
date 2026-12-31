package request

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
)

// ErrChunkedBody is returned when a chunked body is malformed.
var ErrChunkedBody = errors.New("invalid chunked body")

// ErrBodyTooLarge 表示解码后的正文超过 max_body_size；调用方应回 413，
// 与「分块格式错误」区分开。
var ErrBodyTooLarge = errors.New("chunked body too large")

// HeaderFold returns the first header whose name matches, ignoring case.
func (r *Request) HeaderFold(name string) string {
	if value, ok := r.Headers[name]; ok {
		return value
	}
	for key, value := range r.Headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

// QValue 返回列表头里 token 的 q 值与是否出现过。
//
// 未出现时返回 (0, false)，调用方据此区分「显式拒绝（q=0）」和「没提到」——
// 这个区别在协商 Accept-Encoding 的 `*` 通配符时必须知道（RFC 7231 §5.3.4：
// 显式写 q=0 的效果优先于 `*`）。同一 token 重复出现时取第一个。
// parseQValue 按 RFC 9110 §12.4.2 校验 q 权重：范围 [0, 1] 且最多 3 位小数（RT-005）。
func parseQValue(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if hasDot && len(fracPart) > 3 {
		return 0, false
	}
	for i := 0; i < len(fracPart); i++ {
		if fracPart[i] < '0' || fracPart[i] > '9' {
			return 0, false
		}
	}
	switch intPart {
	case "0":
	case "1":
		for i := 0; i < len(fracPart); i++ {
			if fracPart[i] != '0' {
				return 0, false
			}
		}
	default:
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || v > 1 {
		return 0, false
	}
	return v, true
}

func QValue(header, token string) (float64, bool) {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name := part
		val := 1.0
		invalidQ := false
		if i := strings.Index(part, ";"); i >= 0 {
			name = strings.TrimSpace(part[:i])
			for _, param := range strings.Split(part[i+1:], ";") {
				param = strings.TrimSpace(param)
				if len(param) >= 2 && (param[0] == 'q' || param[0] == 'Q') && param[1] == '=' {
					parsed, ok := parseQValue(param[2:])
					if !ok {
						invalidQ = true
						break
					}
					val = parsed
				}
			}
		}
		if invalidQ {
			continue
		}
		if strings.EqualFold(name, token) {
			return val, true
		}
	}
	return 0, false
}

// HasToken reports whether a list header contains token. q=0 does not count.
func HasToken(header, token string) bool {
	q, ok := QValue(header, token)
	return ok && q > 0
}

// HasTransferEncodingToken 报告 Transfer-Encoding 等非权重列表头是否包含指定 token。
// 与 HasToken 不同，Transfer-Encoding 的分号参数是 transfer-parameter 而非 q 权重，
// "Transfer-Encoding: chunked;q=0" 在上游仍按 chunked 解析，不能因 q=0 跳过分块解码。
func HasTransferEncodingToken(header, token string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name := part
		if i := strings.IndexByte(part, ';'); i >= 0 {
			name = strings.TrimSpace(part[:i])
		}
		if strings.EqualFold(name, token) {
			return true
		}
	}
	return false
}

const (
	maxChunkHeaderLine  = 4096
	maxChunkTrailerSize = 8192
)

// ReadChunked decodes a chunked body.
// initial is the bytes already received after the header block.
// readMore returns the next socket read. max is the decoded-body limit.
func ReadChunked(initial []byte, readMore func() ([]byte, error), max int) ([]byte, error) {
	buf := append([]byte(nil), initial...)
	var out bytes.Buffer
	for {
		for !bytes.Contains(buf, []byte("\r\n")) {
			if len(buf) > maxChunkHeaderLine {
				return nil, ErrChunkedBody
			}
			more, err := readMore()
			if err != nil || len(more) == 0 {
				return nil, ErrChunkedBody
			}
			buf = append(buf, more...)
		}
		line, rest, _ := bytes.Cut(buf, []byte("\r\n"))
		if len(line) > maxChunkHeaderLine || bytes.ContainsAny(line, "\r\n") {
			return nil, ErrChunkedBody
		}
		buf = rest
		sizeToken := line
		if i := bytes.IndexByte(line, ';'); i >= 0 {
			sizeToken = line[:i]
		}
		n, err := strconv.ParseUint(strings.TrimSpace(string(sizeToken)), 16, 64)
		if err != nil {
			return nil, ErrChunkedBody
		}
		if n == 0 {
			if _, err := ConsumeChunkTrailers(buf, readMore); err != nil {
				return nil, err
			}
			return out.Bytes(), nil
		}
		if n > uint64(^uint(0)>>1)-2 {
			return nil, ErrChunkedBody
		}
		if max > 0 && n > uint64(max-out.Len()) {
			return nil, ErrBodyTooLarge
		}
		need := int(n) + 2
		for len(buf) < need {
			more, err := readMore()
			if err != nil || len(more) == 0 {
				return nil, ErrChunkedBody
			}
			buf = append(buf, more...)
		}
		if string(buf[n:n+2]) != "\r\n" {
			return nil, ErrChunkedBody
		}
		out.Write(buf[:n])
		buf = buf[need:]
	}
}

// forbiddenTrailerFields 列出 RFC 9110 §6.5.1 禁止出现在 chunked trailer 中的首部字段（RT-002）。
var forbiddenTrailerFields = map[string]struct{}{
	"content-length":      {},
	"transfer-encoding":   {},
	"host":                {},
	"trailer":             {},
	"authorization":       {},
	"proxy-authorization": {},
	"cookie":              {},
	"expect":              {},
	"range":               {},
	"max-forwards":        {},
	"te":                  {},
	"cache-control":       {},
	"if-match":            {},
	"if-none-match":       {},
	"if-modified-since":   {},
	"if-unmodified-since": {},
	"if-range":            {},
}

func isValidTrailerLine(line []byte) bool {
	colon := bytes.IndexByte(line, ':')
	if colon <= 0 {
		return false
	}
	name := line[:colon]
	val := line[colon+1:]
	for _, b := range name {
		if !isTokenChar(b) {
			return false
		}
	}
	if _, forbidden := forbiddenTrailerFields[strings.ToLower(string(name))]; forbidden {
		return false
	}
	for _, b := range val {
		if (b < 0x20 && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}

func isTokenChar(b byte) bool {
	if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

// ConsumeChunkTrailers 消费终止块 "0\r\n" 之后的可选 trailer 头与结束空行 "\r\n"，
// 并返回结束空行之后尚未消费的剩余字节（供上游连接池判断是否存在多余尾随数据）。
// 每次追加与每行切分均检查累计长度，防止单次大读取绕过 maxChunkTrailerSize（RT-003）。
func ConsumeChunkTrailers(buf []byte, readMore func() ([]byte, error)) ([]byte, error) {
	total := 0
	for {
		for !bytes.Contains(buf, []byte("\r\n")) {
			if total+len(buf) > maxChunkTrailerSize {
				return nil, ErrChunkedBody
			}
			more, err := readMore()
			if err != nil || len(more) == 0 {
				return nil, ErrChunkedBody
			}
			buf = append(buf, more...)
			if total+len(buf) > maxChunkTrailerSize {
				return nil, ErrChunkedBody
			}
		}
		line, rest, _ := bytes.Cut(buf, []byte("\r\n"))
		buf = rest
		if len(line) == 0 {
			return buf, nil
		}
		total += len(line) + 2
		if total > maxChunkTrailerSize || bytes.ContainsAny(line, "\r\n") || !isValidTrailerLine(line) {
			return nil, ErrChunkedBody
		}
	}
}
