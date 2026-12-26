package request

import (
	"bytes"
	"errors"
	"fast-https/runtime/listener"
	"fmt"
	"mime"
	"net/textproto"
	"strconv"
	"strings"
)

// const (
// 	REQUEST_OK             = 0
// 	NONE                   = 1
// 	UNKNOW_INVALID         = 2
// 	FIRST_LINE_INVALID     = 3
// 	METHOD_INVALID         = 4
// 	REQUEST_NEED_READ_MORE = 5

// 	INVALID_HEADERS = 6
// )

type RequestError struct {
	Code    int
	Message string
}

var (
	RequestOk           = &RequestError{0, "Request OK"}
	None                = &RequestError{1, "None"}
	UnknowInvalid       = &RequestError{2, "Unknow invalid"}
	FirstLineInvalid    = &RequestError{3, "First line invalid"}
	MethodInvalid       = &RequestError{4, "Method invalid"}
	RequestNeedReadMore = &RequestError{5, "Request need read more"}
	InvalidHeaders      = &RequestError{6, "Invalid headers"}
	ProtocolInvalid     = &RequestError{7, "Protocol invalid"}
	PathInvalid         = &RequestError{8, "Path invalid"}
)

func (e *RequestError) Error() string {
	return fmt.Sprintf("Request error code: %d, Message: %s", e.Code, e.Message)
}

// this struct is saved in Event
// which contaions event's method,path,servername(headers)
type Request struct {
	// HTTP first line
	Method   string
	Path     string
	Query    PathQuery
	Protocol string
	Encoding []string
	// HTTP Headers
	Headers   map[string]string
	HeaderLen int
	Body      bytes.Buffer
	BodyLen   int
	H2        bool

	// multipartScanned 记录 multipart 判结束时已经扫过的 Body 前缀长度。
	// 每轮读只扫新增部分，避免大上传每轮全量重扫的 O(n²)。
	multipartScanned int
}

var http_method = []string{
	"GET",
	"POST",
	"PATCH",
	"PUT",
	"DELETE",
	"HEAD",
	"OPTIONS",
	"TRACE",
	"CONNECT",
}

var http_protocol = []string{
	"HTTP/0.9",
	"HTTP/1.0",
	"HTTP/1.1",
	"HTTP/2",
	"HTTP/3",
}

func RequestInit(h2 bool) *Request {
	return &Request{
		Headers: make(map[string]string),
		Query:   make(map[string]string),
		H2:      h2,
	}
}

func (r *Request) parseQueryParams() {
	queryIndex := strings.Index(r.Path, "?")
	if queryIndex == -1 {
		return
	}

	queryStr := r.Path[queryIndex+1:]
	params := strings.Split(queryStr, "&")

	for _, param := range params {

		valIndex := strings.Index(param, "=")
		if valIndex != -1 {
			key := param[:valIndex]
			valStr := param[valIndex+1:]
			r.Query[key] = valStr
		}

	}

	//r.Query["44"] = `<a onblur="alert(secret)" href="http://www.google.com">Google</a>`

}

// parse Host
func (r *Request) ParseHost(lis_info *listener.Listener) {
	r.parseQueryParams()
	host := r.Headers["Host"]
	if host == "" || lis_info == nil {
		return
	}
	if !hostHasPort(host) {
		switch lis_info.Port {
		case "80":
			r.Headers["Host"] = host + ":80"
		case "443":
			r.Headers["Host"] = host + ":443"
		}
	}
}

func hostHasPort(host string) bool {
	if strings.HasPrefix(host, "[") {
		closeIdx := strings.IndexByte(host, ']')
		return closeIdx >= 0 && closeIdx+1 < len(host) && host[closeIdx+1] == ':'
	}
	return strings.IndexByte(host, ':') >= 0
}

// reset request's header
func (r *Request) SetHeader(key string, val string, cfg *listener.ListenCfg) {

	r.Headers[key] = val

	// _, ref := r.Headers["Referer"]
	// if ref {
	// 	ori := r.Headers["Referer"]
	// 	after := strings.Replace(ori, cfg.ServerName, r.Headers["Host"], -1)
	// 	r.Headers["Referer"] = after
	// }

	// _, ori := r.Headers["Origin"]
	// if ori {
	// 	if cfg.Type == 1 {
	// 		r.Headers["Origin"] = "http://" + cfg.ProxyAddr
	// 	} else if cfg.Type == 2 {
	// 		r.Headers["Origin"] = "https://" + cfg.ProxyAddr
	// 	} else {
	// 		fmt.Println("SET header error...")
	// 	}
	// }
}

// delHeaderFold 按头名忽略大小写删除，避免非 canonical 写法的残留。
func (r *Request) delHeaderFold(key string) {
	for k := range r.Headers {
		if strings.EqualFold(k, key) {
			delete(r.Headers, k)
		}
	}
}

// DelHeader 删除一个请求头（忽略大小写，不存在时为空操作）。
func (r *Request) DelHeader(key string) {
	r.delHeaderFold(key)
}

// FixRequestFraming 按 Body 的实际长度重写帧描述头：删除
// Transfer-Encoding，把 Content-Length 固定为解码后的字节数。
//
// chunked 请求体在进入管线前已解码成原始字节（runtime/events），但头部
// 仍是客户端发来的原始值，ByteRow() 会原样重建：
//   - 同时带 "Content-Length: 5" 与 "Transfer-Encoding: chunked" 时，
//     上游看到的是旧 CL 加 11 字节 body；优先按 CL 取数体的上游只读
//     5 字节，把剩余字节当作下一条请求解析，构成经典 CL.TE 请求走私，
//     可绕过前端代理的 WAF / 访问控制直达源站；
//   - 只带 TE 时，上游看到 "Transfer-Encoding: chunked" 加一具没有
//     分块帧的裸 body，严格的上游（nginx / Go net/http 等）直接 400，
//     合法的 chunked 上传全部失败。
//
// RFC 9112 §6.1：TE 与 CL 同存时以 TE 为准，转发方必须移除 CL。解码完
// 后统一改成自洽的 Content-Length 是对上游最友好、也无法被歧义解析的形式。
func (r *Request) FixRequestFraming() {
	r.delHeaderFold("Transfer-Encoding")
	r.delHeaderFold("Content-Length")
	r.Headers["Content-Length"] = strconv.Itoa(r.Body.Len())
	r.BodyLen = r.Body.Len()
}

// flush request struct
//
// keep-alive 连接上同一个 Request 会被反复复用，这里必须把「随请求变化」
// 的状态清干净，否则上一个请求的 header / query / body 会串到下一个请求。
// 标量字段（Method、Path、Protocol）由 ParseHeader 重新赋值，不必在这里清。
func (r *Request) Flush() {
	r.Body.Reset()
	r.BodyLen = 0
	r.multipartScanned = 0
	r.HeaderLen = 0
	r.Encoding = nil
	for k := range r.Headers {
		delete(r.Headers, k)
	}
	// keep-alive 复用请求对象时，上一个请求的 query 不能残留到下一个请求
	for k := range r.Query {
		delete(r.Query, k)
	}
}

// get request header
func (r *Request) GetHeader(key string) string {
	return r.Headers[key]
}

func (r *Request) GetHost() string {
	return r.Headers["Host"]
}

func (r *Request) GetConnection() string {
	return r.Headers["Connection"]
}

func (r *Request) GetContentType() string {
	return r.Headers["Content-Type"]
}

func (r *Request) GetContentLength() string {
	return r.Headers["Content-Length"]
}

func (r *Request) GetUpgrade() string {
	return r.Headers["Upgrade"]
}

func (r *Request) GetTransferEncoding() string {
	return r.Headers["Transfer-Encoding"]
}

func (r *Request) GetAuthorization() string {
	return r.Headers["Authorization"]
}

// whether the request connection is keep alive
func (r *Request) IsKeepalive() bool {
	keepAlive := false
	for _, token := range strings.Split(strings.ToLower(r.GetConnection()), ",") {
		switch strings.TrimSpace(token) {
		case "close":
			return false
		case "keep-alive":
			keepAlive = true
		}
	}
	if keepAlive {
		return true
	}
	return r.Protocol == "HTTP/1.1" || r.Protocol == "HTTP/2" || r.Protocol == "HTTP/3"
}

// get request row bytes
func (r *Request) ByteRow() []byte { return r.byteRow(r.Path) }

// ByteRowTo 用给定请求目标重建请求行，头部与正文不变。
// 代理按 nginx 语义改写上游路径时使用：不改 Req.Path，日志与缓存键仍是原始请求。
func (r *Request) ByteRowTo(target string) []byte { return r.byteRow(target) }

func (r *Request) byteRow(target string) []byte {
	proto := r.Protocol
	if proto == "HTTP/2" || proto == "HTTP/3" {
		proto = "HTTP/1.1"
	}
	rowStr := r.Method + " " +
		encodeRequestTarget(target) + " " +
		proto + "\r\n"
	for k, v := range r.Headers {
		rowStr = rowStr + k + ": " + v + "\r\n"
	}
	rowStr = rowStr + "\r\n"

	rowByte := []byte(rowStr)
	rowByte = append(rowByte, r.Body.Bytes()...)

	return rowByte
}

// encodeRequestTarget 对重建 HTTP/1.1 请求行时不能裸写的字节（空格、控制字符、非 ASCII）
// 做百分号编码，避免 NormalizePath 解码 %20 或 UTF-8 后向上游写出非法请求行。
func encodeRequestTarget(target string) string {
	needsEscape := false
	for i := 0; i < len(target); i++ {
		c := target[i]
		if c <= 0x20 || c >= 0x7f {
			needsEscape = true
			break
		}
	}
	if !needsEscape {
		return target
	}
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(target) + 16)
	for i := 0; i < len(target); i++ {
		c := target[i]
		if c <= 0x20 || c >= 0x7f {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// parse row tcp str to a req object
// 头未接收完整时返回 RequestNeedReadMore，调用方应继续读 socket 后重新解析；
// 头非法时返回对应 *RequestError，调用方应拒绝该请求。
var crlf = []byte("\r\n")

// methodSet/protocolSet：map 的 string(b) 查找不产生分配，
// 命中即复用常量串——同时完成方法/协议的合法性校验。
var (
	methodSet   = make(map[string]string, len(http_method))
	protocolSet = make(map[string]string, len(http_protocol))
)

// commonCanonKeys 预置常见头名的 canonical 形式：
// 命中即零分配复用常量串，未命中回落到 textproto（每键一次分配）。
var commonCanonKeys = func() map[string]string {
	names := []string{
		"Accept", "Accept-Encoding", "Accept-Language", "Authorization",
		"Cache-Control", "Connection", "Content-Encoding", "Content-Length",
		"Content-Type", "Cookie", "Date", "Etag", "Expect", "Host",
		"If-Modified-Since", "If-None-Match", "Last-Modified", "Location",
		"Origin", "Range", "Referer", "Server", "Set-Cookie", "Te",
		"Transfer-Encoding", "Upgrade", "User-Agent", "Vary",
		"Www-Authenticate", "X-Forwarded-For", "X-Forwarded-Host",
		"X-Forwarded-Proto", "X-Real-Ip", "X-Request-Id",
	}
	m := make(map[string]string, len(names))
	for _, n := range names {
		m[n] = n
	}
	return m
}()

func init() {
	for _, m := range http_method {
		methodSet[m] = m
	}
	for _, p := range http_protocol {
		protocolSet[p] = p
	}
}

// canonHeaderKey 返回头名的 canonical 形式。
func canonHeaderKey(b []byte) string {
	if s, ok := commonCanonKeys[string(b)]; ok {
		return s
	}
	return textproto.CanonicalMIMEHeaderKey(string(b))
}

// errNoColon 表示头行没有冒号，由调用方根据它是否为最后一段决定
// 返回 InvalidHeaders 还是 NeedReadMore。
var errNoColon = errors.New("header line without colon")

func (r *Request) parseHeaderLine(line []byte) error {
	colon := bytes.IndexByte(line, ':')
	if colon < 0 {
		return errNoColon
	}
	key := line[:colon]
	// 头名两侧不允许空白："Name : v" 是 RFC 7230 §3.2.4 明确要求
	// 拒绝的走私混淆形式；行首空白（obs-fold 折行残迹）同样拒绝。
	if k := bytes.TrimSpace(key); len(k) != len(key) || len(k) == 0 {
		return InvalidHeaders
	}
	// HTTP 头名大小写不敏感，统一成 canonical 形式供后续读取
	ks := canonHeaderKey(key)
	value := bytes.TrimSpace(line[colon+1:])
	// 头名与头值都不允许出现裸 CR/LF：正常解析流程按 \r\n 切行不会
	// 留下这两个字符，但值中间的裸 \n（如 "a\nEvil: x"）若被放行，
	// 会在 ByteRow 重建报文时原样写出——构成请求头注入/走私。
	if bytes.ContainsAny(key, "\r\n") || bytes.ContainsAny(value, "\r\n") {
		return InvalidHeaders
	}
	if ks == "Content-Length" {
		val := string(value)
		if _, ok := parseContentLengthValue(val); !ok {
			return InvalidHeaders
		}
		if prev, exists := r.Headers["Content-Length"]; exists && prev != val {
			return InvalidHeaders
		}
		r.Headers[ks] = val
		return nil
	}
	if ks == "Transfer-Encoding" {
		val := string(value)
		if prev, exists := r.Headers["Transfer-Encoding"]; exists {
			r.Headers["Transfer-Encoding"] = prev + ", " + val
		} else {
			r.Headers["Transfer-Encoding"] = val
		}
		return nil
	}
	if ks == "Host" {
		if _, exists := r.Headers["Host"]; exists {
			return InvalidHeaders
		}
		r.Headers[ks] = string(value)
		return nil
	}
	if ks == "Cookie" {
		val := string(value)
		if prev, exists := r.Headers["Cookie"]; exists && prev != "" {
			r.Headers["Cookie"] = prev + "; " + val
		} else {
			r.Headers["Cookie"] = val
		}
		return nil
	}
	if ks == "Connection" {
		val := string(value)
		if prev, exists := r.Headers["Connection"]; exists && prev != "" {
			r.Headers["Connection"] = prev + ", " + val
		} else {
			r.Headers["Connection"] = val
		}
		return nil
	}
	r.Headers[ks] = string(value)
	return nil
}

// parseContentLengthValue 按 RFC 9112 §6.3 校验 Content-Length（1*DIGIT，无符号且不溢出）。
func parseContentLengthValue(v string) (int, bool) {
	if len(v) == 0 {
		return 0, false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// validateTransferEncoding 按 RFC 9112 §6.1/§6.3 校验合并后的 Transfer-Encoding：
// 仅接受单一无参数的 chunked 编码，拒绝空项、参数混淆、重复 chunked 或未知/非 chunked 结尾。
func validateTransferEncoding(te string) bool {
	parts := strings.Split(te, ",")
	if len(parts) != 1 {
		return false
	}
	tok := strings.TrimSpace(parts[0])
	if tok == "" || strings.ContainsRune(tok, ';') {
		return false
	}
	return strings.EqualFold(tok, "chunked")
}

// validateHeaders 在头部读取完毕后统一校验跨头约束（RFC 9112 §6.1/§6.3 与 multipart 边界）。
func (r *Request) validateHeaders() error {
	te, hasTE := r.Headers["Transfer-Encoding"]
	_, hasCL := r.Headers["Content-Length"]
	if hasTE && hasCL {
		return InvalidHeaders
	}
	if hasTE && !validateTransferEncoding(te) {
		return InvalidHeaders
	}
	if !hasCL && !hasTE {
		ct := r.GetContentType()
		if strings.Contains(strings.ToLower(ct), "multipart/form-data") && extractMultipartBoundary(ct) == "" {
			return InvalidHeaders
		}
	}
	return nil
}

// validatePartialHeaderLine 校验尚未到达 CRLF 的末尾半截头行：
// 不允许出现裸 CR/LF 或冒号前空白，但也不提前对未读完的 Content-Length 值做 Atoi，
// 避免 TCP 分片恰好断在 "Content-Length: " 后时被误判为 400。
func validatePartialHeaderLine(frag []byte) error {
	buf := frag
	if len(buf) > 0 && buf[len(buf)-1] == '\r' {
		buf = buf[:len(buf)-1]
	}
	if bytes.ContainsAny(buf, "\r\n") {
		return InvalidHeaders
	}
	if colon := bytes.IndexByte(buf, ':'); colon >= 0 {
		key := buf[:colon]
		if k := bytes.TrimSpace(key); len(k) != len(key) || len(k) == 0 {
			return InvalidHeaders
		}
	}
	return nil
}

// parse row tcp str to a req object
// 头未接收完整时返回 RequestNeedReadMore，调用方应继续读 socket 后重新解析；
// 头非法时返回对应 *RequestError，调用方应拒绝该请求。
//
// 全程在原始字节切片上切行，只为最终存入 map 的键值分配字符串，
// 不再整包 string() 拷贝、不再为每行分配中间字符串。
func (r *Request) ParseHeader(request_byte []byte) error {
	if len(request_byte) == 0 {
		return None
	}

	// RFC 7230 §3.5：请求行之前应忽略空行（部分客户端以 CRLF 开场）
	for bytes.HasPrefix(request_byte, crlf) {
		request_byte = request_byte[2:]
	}
	if len(request_byte) == 0 {
		return RequestNeedReadMore // 目前只收到开场空行，请求行还没到
	}

	// 请求行
	lineEnd := bytes.Index(request_byte, crlf)
	if lineEnd < 0 {
		// 缓冲里还没有任何完整 CRLF。结尾孤立的 \r 可能是跨 TCP 段
		// 到达的半个 CRLF，剥掉后再看：仍残留 CR/LF 说明对端在用
		// LF 或孤立 CR 分行（走私变体），立即拒绝；否则就是请求行
		// 尚未读全，交回调用方继续读（头分片到达的正常路径）。
		buf := request_byte
		if buf[len(buf)-1] == '\r' {
			buf = buf[:len(buf)-1]
		}
		if bytes.ContainsAny(buf, "\r\n") {
			return UnknowInvalid
		}
		return RequestNeedReadMore
	}
	first := request_byte[:lineEnd]
	rest := request_byte[lineEnd+2:]

	sp1 := bytes.IndexByte(first, ' ')
	if sp1 < 0 {
		return FirstLineInvalid // invalid first line
	}
	sp2 := bytes.IndexByte(first[sp1+1:], ' ')
	if sp2 < 0 {
		return FirstLineInvalid
	}
	sp2 += sp1 + 1
	path := first[sp1+1 : sp2]
	protocol := first[sp2+1:]
	if bytes.IndexByte(protocol, ' ') >= 0 {
		// 首行字段数超过 3
		return FirstLineInvalid
	}
	// 请求行任何字段都不允许出现裸 CR/LF：路径里的 "\n" 若被放行，
	// 会在 ByteRow 重建请求时把第二行拆出来（请求走私）。
	if bytes.ContainsAny(first, "\r\n") {
		return FirstLineInvalid
	}

	if m, ok := methodSet[string(first[:sp1])]; ok {
		r.Method = m
	} else {
		return MethodInvalid // invalid method
	}

	if len(path) == 0 {
		return PathInvalid
	}
	// 规范化（解一层 %xx、合并 //、拒绝二次编码与控制字符）后再进入管线：
	// location 匹配、静态文件解析与日志统一使用规范化后的路径。
	normalized, ok := NormalizePath(string(path))
	if !ok {
		return PathInvalid
	}
	if normalized == "*" && r.Method != "OPTIONS" {
		return PathInvalid
	}
	r.Path = normalized

	if p, ok := protocolSet[string(protocol)]; ok {
		r.Protocol = p
	} else {
		return ProtocolInvalid // invalid protocol
	}

	for k := range r.Headers {
		delete(r.Headers, k)
	}

	if len(rest) == 0 {
		// 整个缓冲只有请求行（带或不带结尾 CRLF）
		return RequestNeedReadMore
	}

	// 逐行解析头部，行是原缓冲的切片视图
	pos := 0
	for {
		nl := bytes.Index(rest[pos:], crlf)
		if nl < 0 {
			// 最后一段（无 CRLF 结尾）：可能是被截断的半个头
			if err := validatePartialHeaderLine(rest[pos:]); err != nil {
				return err
			}
			return RequestNeedReadMore
		}
		line := rest[pos : pos+nl]
		pos += nl + 2
		if len(line) == 0 {
			// 终止空行：后面是 body
			if err := r.validateHeaders(); err != nil {
				return err
			}
			return RequestOk
		}
		if err := r.parseHeaderLine(line); err != nil {
			if err == errNoColon {
				return InvalidHeaders
			}
			return err
		}
	}
}

// get request's body
func (r *Request) ParseBody(tmpByte []byte) error {
	for bytes.HasPrefix(tmpByte, crlf) {
		tmpByte = tmpByte[2:]
	}
	i := bytes.Index(tmpByte, []byte("\r\n\r\n"))
	if i == -1 {
		return errors.New("parse body error")
	}
	r.Body.Write(tmpByte[i+4:])
	return nil
}

func (r *Request) RequestBodyValid() bool {
	contentLength := r.GetContentLength()
	if contentLength != "" {
		n, err := strconv.Atoi(contentLength)
		if err != nil || n < 0 {
			// ParseHeader 已拒绝非法 Content-Length，这里兜底不 panic
			return false
		}
		if r.Body.Len() < n {
			return false
		}
		if r.Body.Len() > n {
			r.Body.Truncate(n)
		}
		return true
	}

	contentType := r.GetContentType()
	if strings.Contains(strings.ToLower(contentType), "multipart/form-data") {
		boundaryStr := extractMultipartBoundary(contentType)
		if boundaryStr == "" {
			return false
		}
		// 从上次扫到的位置继续找终止边界：分块到达的大 body
		// 不能每轮都全量重扫。保留 needle 长度的重叠区，
		// 防止边界跨读块被截断
		body := r.Body.Bytes()
		needle := []byte(boundaryStr + "--")
		if r.multipartScanned > len(body) {
			r.multipartScanned = 0
		}
		if idx := bytes.Index(body[r.multipartScanned:], needle); idx >= 0 {
			end := r.multipartScanned + idx + len(needle)
			if end+2 <= len(body) && body[end] == '\r' && body[end+1] == '\n' {
				end += 2
			}
			r.Body.Truncate(end)
			r.multipartScanned = 0
			return true
		}
		r.multipartScanned = len(body) - (len(needle) - 1)
		if r.multipartScanned < 0 {
			r.multipartScanned = 0
		}
		return false
	}

	return true
}

// extractMultipartBoundary 从 Content-Type 中提取 boundary 参数值，
// 使用 mime.ParseMediaType 兼容带双引号与附加参数的写法，非法或缺失时返回空串。
func extractMultipartBoundary(contentType string) string {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(params["boundary"])
}

func (r *Request) TryFixBody(other []byte) {
	// r.Body = append(r.Body, other...)
	r.Body.Write(other)
}
