package events

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/runtime/filters"
	"fast-https/runtime/listener"
	"fast-https/runtime/metrics"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
)

// H2GracefulShutdownPeriod is the maximum time to wait for in-flight HTTP/2
// streams to complete during a reload before force-closing the connection.
const H2GracefulShutdownPeriod = 5 * time.Second

const (
	h2MaxConcurrentStreams = 250
	// h2HeaderStackSlack 让协议栈的头上限比应用层的 max_header_size 略宽，
	// 这样「超限」请求能进到 ServeHTTP 由应用层统一回 431，而不是先被
	// 协议栈以连接错误终止。
	h2HeaderStackSlack = 64 * 1024
)

var (
	errH2BodyTooLarge = errors.New("h2 request body too large")
	errH2BodyTimeout  = errors.New("h2 request body read timeout")
)

// H2HandleEvent 接管一条已完成 TCP 接入的 HTTP/2 连接。
//
// 协议栈（分帧、HPACK、流状态机、流量控制、CONTINUATION、PING/GOAWAY）
// 全部由标准库 net/http 内置 HTTP/2 负责；本函数只保留两件事：
//  1. 用一个只吐一条连接的 net.Listener 把连接喂给 http.Server，
//     这样 TLS 握手与 ALPN 协商由标准库完成，Shutdown 也能发出 GOAWAY；
//  2. 把请求转交给既有的 core.Event / filters / 模块管线。
func H2HandleEvent(l *listener.Listener, conn net.Conn, ctx context.Context) {
	connEv := core.NewEvent(l, conn)
	connEv.RR.Req = request.RequestInit(true)
	connEv.RR.Res = response.ResponseInit()
	// HTTP/2 连接级钩子在 TLS/ALPN 帧循环之前运行，拒绝时只关连接、不写 H1 文本响应；
	// 装配非空 EventWrite 防止黑名单/限流钩子调用 WriteResponseClose 时空指针 panic。
	connEv.EventWrite = func(ev *core.Event, _ []byte) error { return nil }
	h := &h2Handler{
		lis:  l,
		conn: conn,
		fif:  filters.NewFilter(), // Filter interface
	}
	if !h.fif.Fif.ConnFilter(connEv) {
		metrics.NoteRejected()
		connEv.Close()
		return
	}

	ln := newSingleConnListener(conn)
	headerLimit := maxHeaderSize()
	readTimeout := config.Current().Limit.ReadTimeoutDuration()
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: readTimeout,
		// 没有活动流时按 keep-alive 空闲超时关闭，与 h1 的读空闲保持一致。
		IdleTimeout:    readTimeout,
		MaxHeaderBytes: headerLimit + h2HeaderStackSlack,
		Protocols:      protocols,
		HTTP2: &http.HTTP2Config{
			MaxConcurrentStreams: h2MaxConcurrentStreams,
			// 每次写没有任何进展超过 write_timeout 就断开，避免对端不收导致挂死。
			WriteByteTimeout: config.Current().Limit.WriteTimeoutDuration(),
		},
		ErrorLog:    log.New(h2LogWriter{}, "", 0),
		BaseContext: func(net.Listener) context.Context { return ctx },
		ConnState: func(_ net.Conn, state http.ConnState) {
			// 单连接监听器在连接结束后必须放行 Accept，
			// 否则 Serve 会一直阻塞在 Accept 上导致协程泄漏。
			if state == http.StateClosed || state == http.StateHijacked {
				_ = ln.Close()
			}
		},
	}

	stopped := make(chan struct{})
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-ctx.Done():
			logging.ConsoleLog.Debug().Msg("H2 connection shutting down (reload/stop), starting graceful close")
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), config.Current().Limit.ShutdownTimeoutDuration())
			defer cancel()
			_ = srv.Shutdown(sctx)
		case <-stopped:
		}
	}()

	err := srv.Serve(ln)
	close(stopped)
	// 等待 srv.Shutdown 优雅排空在途 HTTP/2 流后再强制 Close，避免一收到关闭信号就掐断活跃流。
	<-shutdownDone
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		logging.ConsoleLog.Debug().Msgf("HTTP/2 connection closed: %v", err)
	}
	_ = srv.Close()
	if !ln.wasAccepted() {
		_ = conn.Close()
	}
}

// h2Handler 把 http.Request 翻译成既有的 core.Event，并把模块写出的
// response.Response 序列化回 http.ResponseWriter。
type h2Handler struct {
	lis      *listener.Listener
	conn     net.Conn
	fif      *filters.Filter
	reqCount atomic.Int64
}

// ServeHTTP 把一条 HTTP/2 流转成 Event 交给 EventHandler。
// 流级错误（RST_STREAM 等）目前还分不清，不单独计数。
func (h *h2Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ev := core.NewEvent(h.lis, h.conn)
	ev.RR.Req = request.RequestInit(true) // h2 = true
	ev.RR.Res = response.ResponseInit()

	out := &h2ResponseWriter{w: w, req: r}
	ev.EventWrite = func(ev *core.Event, _ []byte) error { return out.write(ev) }

	// S-12b：HTTP/2 单连接多路复用，非受信直连的第 2 个及后续流先于 431/413/400 校验复检黑名单与全局限流；
	// SAFE-006：来自受信代理的流在 fillRequest 拿到 X-Forwarded-For / X-Real-IP 后再按真实客户端 IP 统一检查。
	trustedPeer := h.conn != nil && h.conn.RemoteAddr() != nil &&
		config.Current().Proxy.IsRealIPTrusted(h.conn.RemoteAddr().String())
	if !trustedPeer && h.reqCount.Add(1) > 1 && !h.fif.Fif.ConnFilter(ev) {
		metrics.NoteRejected()
		return
	}

	// 头上限：协议栈按 MaxHeaderBytes 设置的列表上限只是 DoS 兜底，
	// 真正的 431 在这里按同一份配置判定，保证 h2 与 h1 的状态码一致。
	if h2HeaderSizeExceeds(r, maxHeaderSize()) {
		logReject("header_too_large", "max_header_size", h.conn)
		w.WriteHeader(http.StatusRequestHeaderFieldsTooLarge)
		metrics.NoteParseError()
		return
	}
	if !h2ExpectationOK(w, r) {
		return
	}
	// 声明的长度已超限：不读正文，直接 413（与 h1 的 Expect 前置检查一致）。
	if limit := maxBodySize(); limit > 0 && r.ContentLength > int64(limit) {
		logReject("body_too_large", "max_body_size", h.conn)
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		metrics.NoteAborted()
		return
	}

	switch fillRequest(ev.RR.Req, r) {
	case 0:
	case http.StatusRequestEntityTooLarge:
		logReject("body_too_large", "max_body_size", h.conn)
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		metrics.NoteAborted()
		return
	case http.StatusRequestTimeout:
		w.WriteHeader(http.StatusRequestTimeout)
		metrics.NoteAborted()
		return
	default:
		w.WriteHeader(http.StatusBadRequest)
		metrics.NoteParseError()
		return
	}
	// 期望已在本机满足（协议栈在首次读 body 时自动发 100），
	// 转发给上游前去掉，避免上游再回一个 100。
	ev.RR.Req.DelHeader("Expect")

	if trustedPeer && !h.fif.Fif.ConnFilter(ev) {
		metrics.NoteRejected()
		return
	}

	EventHandler(ev, h.fif)
	defer func() {
		if ev.RR.Res != nil && ev.RR.Res.BodyReader != nil {
			_ = ev.RR.Res.BodyReader.Close()
			ev.RR.Res.BodyReader = nil
		}
	}()

	// 有模块异常未写响应或未填状态行时，h2 下不得静默回 200 挂住或误导客户端。
	if !out.written {
		if ev.RR.Res == nil || strings.TrimSpace(ev.RR.Res.FirstLine) == "" {
			ev.RR.Res = response.DefaultServerError()
		}
		if err := out.write(ev); err != nil {
			logging.ConsoleLog.Debug().Msgf("h2 write response: %v", err)
		}
	}
	if out.streamAborted {
		// 响应头已发出但流式正文在中途失败：通过 ErrAbortHandler 触发单流 RST_STREAM，
		// 防止客户端把截断的 SSE / 下载流误判为正常结束，且不影响同连接上的其他 H2 流。
		panic(http.ErrAbortHandler)
	}
}

// h2ExpectationOK 处理 HTTP/2 的 Expect 头：100-continue 由协议栈在
// 首次读 body 时自动回 100，只要包含任意未知 expectation 就必须返回 417（RT-020）。
func h2ExpectationOK(w http.ResponseWriter, r *http.Request) bool {
	expect := strings.TrimSpace(r.Header.Get("Expect"))
	if expect == "" {
		return true
	}
	hasAny := false
	for _, v := range strings.Split(expect, ",") {
		tok := strings.TrimSpace(v)
		if tok == "" {
			continue
		}
		hasAny = true
		if !strings.EqualFold(tok, "100-continue") {
			w.WriteHeader(http.StatusExpectationFailed)
			return false
		}
	}
	if !hasAny {
		w.WriteHeader(http.StatusExpectationFailed)
		return false
	}
	return true
}

// h2HeaderSize 按 RFC 7540 §6.5.2 估算头部列表大小：每个字段额外计
// 32 字节开销，伪首部按方法、Host、路径与固定开销计入。
func h2HeaderSize(r *http.Request) int {
	size := 32*5 + len(r.Method) + len(r.Host) + len(r.URL.RequestURI()) + len("https")
	for k, vs := range r.Header {
		for _, v := range vs {
			size += len(k) + len(v) + 32
		}
	}
	return size
}

// h2HeaderSizeExceeds 在累加过程中一旦超过 limit 即早停返回 true，
// 防止极端输入导致整型累加溢出（RT-043）。
func h2HeaderSizeExceeds(r *http.Request, limit int) bool {
	if limit <= 0 {
		return false
	}
	size := 32*5 + len(r.Method) + len(r.Host) + len(r.URL.RequestURI()) + len("https")
	if size > limit {
		return true
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			step := len(k) + len(v) + 32
			if step > limit-size {
				return true
			}
			size += step
		}
	}
	return false
}

// fillRequest 将 net/http 的请求映射为 runtime/request.Request。
// 返回 0 表示成功；400 表示请求目标不合法；413 表示正文超限；
// 408 表示读取正文超时。
func fillRequest(req *request.Request, r *http.Request) int {
	path, ok := request.NormalizePath(r.URL.RequestURI())
	if !ok || (path == "*" && r.Method != http.MethodOptions) {
		return http.StatusBadRequest
	}
	req.Method = r.Method
	req.Path = path
	req.Protocol = "HTTP/2"
	req.Headers["Host"] = r.Host

	for k, vs := range r.Header {
		if len(vs) == 0 {
			continue
		}
		if strings.EqualFold(k, "Host") && req.Headers["Host"] != "" {
			continue
		}
		if strings.EqualFold(k, "Cookie") {
			req.Headers["Cookie"] = strings.Join(vs, "; ")
			continue
		}
		req.Headers[k] = strings.Join(vs, ", ")
	}
	for k, vs := range r.URL.Query() {
		if len(vs) > 0 {
			req.Query[k] = vs[0]
		}
	}

	if r.Body == nil || r.Body == http.NoBody {
		return 0
	}
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		_ = r.Body.Close()
		return 0
	}
	limit := maxBodySize()
	body, err := readH2Body(r.Body, limit, config.Current().Limit.BodyTimeoutDuration())
	_ = r.Body.Close()
	switch {
	case errors.Is(err, errH2BodyTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, errH2BodyTimeout):
		return http.StatusRequestTimeout
	case err != nil:
		logging.ConsoleLog.Debug().Msgf("h2 read body: %v", err)
		return http.StatusBadRequest
	}
	req.Body.Write(body)
	if len(body) > 0 || r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
		// HTTP/2 流式请求或 H1 chunked 到达 h2 监听器时可能没有 Content-Length 头；
		// 统一重写帧描述头，避免转发 HTTP/1.1 上游时出现无 CL 的裸 body 导致走私或连接池污染。
		req.FixRequestFraming()
	} else {
		req.BodyLen = 0
	}
	return 0
}

// readH2Body 读取 HTTP/2 请求体，并把 body_timeout 应用到每一次读上。
//
// x/net/http2 的请求体没有可设置的读 deadline，这里用单独协程读、主协程
// 计时的方式实现：任意一次读超过 timeout 就返回 errH2BodyTimeout；调用方
// 关闭 body 后读取协程会因读错误或 done 关闭退出，不会泄漏。
func readH2Body(r io.Reader, limit int, timeout time.Duration) ([]byte, error) {
	type chunk struct {
		data []byte
		err  error
	}
	ch := make(chan chunk, 2)
	done := make(chan struct{})
	defer close(done)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				select {
				case ch <- chunk{data: append([]byte(nil), buf[:n]...)}:
				case <-done:
					return
				}
			}
			if err != nil {
				select {
				case ch <- chunk{err: err}:
				case <-done:
				}
				return
			}
		}
	}()

	var out []byte
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case c := <-ch:
			if len(c.data) > 0 {
				out = append(out, c.data...)
				if limit > 0 && len(out) > limit {
					return out, errH2BodyTooLarge
				}
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(timeout)
			}
			if c.err != nil {
				if errors.Is(c.err, io.EOF) {
					return out, nil
				}
				return out, c.err
			}
		case <-timer.C:
			return out, errH2BodyTimeout
		}
	}
}

// h2ResponseWriter 把 response.Response 写出为 HTTP/2 响应。
type h2ResponseWriter struct {
	w             http.ResponseWriter
	req           *http.Request
	written       bool
	streamAborted bool
}

func (s *h2ResponseWriter) write(ev *core.Event) error {
	if s.written {
		return nil
	}
	s.written = true

	res := ev.RR.Res
	if res == nil {
		return nil
	}
	if res.BodyReader != nil {
		rc := res.BodyReader
		res.BodyReader = nil
		defer func() {
			_ = rc.Close()
		}()
		return s.writeWithReader(ev, res, rc)
	}
	// 与 HTTP/1.1 写出路径保持一致，统一补齐 security.headers 安全响应头。
	response.ApplySecurityHeaders(res)
	// 开启请求追踪时以当前请求的服务端标识覆盖 X-Request-ID，防止缓存或上游泄露他人标识。
	if ev != nil && ev.RequestID != "" && config.Current().Security.RequestIDHeaderEnabled() {
		response.ReplaceHeaderFold(res, "X-Request-ID", ev.RequestID)
	}
	s.copyHeaders(res, false)
	s.w.WriteHeader(statusFromFirstLine(res.FirstLine))

	if s.req.Method == http.MethodHead || len(res.Body) == 0 {
		return nil
	}
	_, err := s.w.Write(res.Body)
	return err
}

func (s *h2ResponseWriter) copyHeaders(res *response.Response, keepContentLength bool) {
	for k, v := range res.Headers {
		if isHopByHopHeader(k) {
			continue
		}
		// HEAD 与已知固定长度的流式响应保留 Content-Length；未知长度流与普通缓冲响应交由协议栈处理。
		if strings.EqualFold(k, "Content-Length") && s.req.Method != http.MethodHead && !keepContentLength {
			continue
		}
		if strings.EqualFold(k, "Set-Cookie") && len(res.SetCookies) > 1 {
			for _, cookie := range res.SetCookies {
				s.w.Header().Add("Set-Cookie", cookie)
			}
			continue
		}
		s.w.Header().Set(k, v)
	}
}

func (s *h2ResponseWriter) writeWithReader(ev *core.Event, res *response.Response, rc io.ReadCloser) error {
	response.ApplySecurityHeaders(res)
	if ev != nil && ev.RequestID != "" && config.Current().Security.RequestIDHeaderEnabled() {
		response.ReplaceHeaderFold(res, "X-Request-ID", ev.RequestID)
	}
	keepCL := res.BodyLength > 0 || !res.BodyStream
	s.copyHeaders(res, keepCL)
	s.w.WriteHeader(statusFromFirstLine(res.FirstLine))

	flusher, canFlush := s.w.(http.Flusher)
	if res.BodyStream && canFlush {
		flusher.Flush()
	}
	if s.req.Method == http.MethodHead {
		return nil
	}
	if !res.BodyStream {
		var r io.Reader = rc
		if res.BodyLength > 0 {
			r = io.LimitReader(rc, res.BodyLength)
		}
		n, err := io.Copy(s.w, r)
		if n > 0 {
			res.StreamedBytes += uint64(n)
		}
		if err != nil {
			s.streamAborted = true
		}
		return err
	}

	buf := make([]byte, 4096)
	rem := res.BodyLength
	fixed := rem > 0
	for !fixed || rem > 0 {
		want := len(buf)
		if fixed && int64(want) > rem {
			want = int(rem)
		}
		n, rerr := rc.Read(buf[:want])
		if n > 0 {
			wn, werr := s.w.Write(buf[:n])
			if wn > 0 {
				res.StreamedBytes += uint64(wn)
				if fixed {
					rem -= int64(wn)
				}
			}
			if werr != nil {
				s.streamAborted = true
				return werr
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if rerr != nil {
			if rerr == io.EOF && (!fixed || rem == 0) {
				return nil
			}
			s.streamAborted = true
			if rerr == io.EOF {
				return io.ErrUnexpectedEOF
			}
			return rerr
		}
	}
	return nil
}

// statusFromFirstLine 从 "HTTP/1.1 200 OK" 中取出状态码。
func statusFromFirstLine(firstLine string) int {
	fields := strings.Fields(firstLine)
	if len(fields) < 2 {
		return http.StatusOK
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil || code < 100 || code > 999 {
		return http.StatusOK
	}
	return code
}

// isHopByHopHeader 列出 HTTP/2 禁止出现的逐跳首部。
func isHopByHopHeader(key string) bool {
	switch http.CanonicalHeaderKey(key) {
	case "Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade", "Te", "Trailer":
		return true
	}
	return false
}

// singleConnListener 把一条已经 accept 的连接交给 http.Server。
type singleConnListener struct {
	addr     net.Addr
	conn     net.Conn
	accepted atomic.Bool
	once     sync.Once
	done     chan struct{}
}

func (l *singleConnListener) wasAccepted() bool {
	return l.accepted.Load()
}

func newSingleConnListener(conn net.Conn) *singleConnListener {
	return &singleConnListener{addr: conn.LocalAddr(), conn: conn, done: make(chan struct{})}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	if l.accepted.CompareAndSwap(false, true) {
		return l.conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return l.addr }

// h2LogWriter 把标准库内部的日志（握手失败、handler panic 等）转到项目日志。
type h2LogWriter struct{}

func (h2LogWriter) Write(p []byte) (int, error) {
	logging.ConsoleLog.Debug().Msgf("h2: %s", strings.TrimSpace(string(p)))
	return len(p), nil
}
