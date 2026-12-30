// Package proxy 把 HTTP/HTTPS 请求转发到配置的上游服务器。
package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"fast-https/config"
	"fast-https/core"
	"io"
	"strconv"
	"time"

	"fast-https/infra/logging"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"net"
	"net/textproto"
	"strings"
)

type Proxy struct {
	ProxyAddr      string // TODO: upstream
	ProxyConn      net.Conn
	ProxyTlsConn   *tls.Conn
	ProxyType      int
	ProxySSL       config.ProxySSL
	ProxyNeedCache bool
	ProxyNeedClose bool
	Write          func([]byte) (int, error)
	Read           func([]byte) (int, error)
	Close          func() error
	ev             *core.Event
	poolKey        string
	// reused 标记连接来自空闲池：上游可能早已悄悄关闭，首次发送
	// 失败时换新连接重试一次
	reused bool
	// closed 在 Close 后置位，防止已关闭连接被归还进池
	closed bool
	// respEmptyBody 标记刚读完的响应在协议上必然没有 body（HEAD / 204 / 304）。
	// 只有这类响应可以在没读到连接关闭时就把连接归还进池。
	respEmptyBody bool
	// respReadEOF 标记上游响应无显式帧长度、靠关闭连接终止，连接不可复用。
	respReadEOF bool
	// readGotBytes 标记本次读上游是否已收到至少 1 字节响应数据，用于区分复用死连接可安全重试。
	readGotBytes bool
	// parsedRes 缓存 ReadKeepAlive 已解析好的响应头，避免 ChangeHeader 把完整响应转 string 二次解析。
	parsedRes       *response.Response
	connectTimeout  time.Duration
	readTimeout     time.Duration
	sendTimeout     time.Duration
	allowStream     bool
	forceUnbuffered bool
}

// Register installs the reverse-proxy handlers for HTTP and HTTPS upstreams.
func Register() {
	core.RegisterHandler(config.PROXY_HTTP, ProxyFilterHandler, ProxyEvent, nil)
	core.RegisterHandler(config.PROXY_HTTPS, ProxyFilterHandler, ProxyEvent, nil)
}

func Newproxy(addr string, proxyType int, proxyNeedCache bool) *Proxy {
	return &Proxy{
		ProxyType:      proxyType,
		ProxyNeedCache: proxyNeedCache,
		ProxyAddr:      addr,
	}
}

var (
	ProxyErrorDialUpstream            = &ProxyError{msg: "proxy dial upstream server"}
	ProxyErrorSendToUpstreamTimeout   = &ProxyError{msg: "proxy send to upstream server time out"}
	ProxyErrorReadFromUpstreamTimeout = &ProxyError{msg: "proxy read from upstream server time out"}
	// ProxyErrorUpstreamBodyTooLarge 表示上游既没给 Content-Length 也没给
	// chunked，读到 EOF 时超过 max_body_size。按 502 回给客户端。
	ProxyErrorUpstreamBodyTooLarge = &ProxyError{msg: "proxy upstream response body too large"}
)

type ProxyError struct {
	msg string
}

func (m *ProxyError) Error() string {
	return m.msg
}

const defaultDialTimeout = 5 * time.Second

func upstreamDialTimeout() time.Duration {
	if d := config.Current().Proxy.UpstreamTimeoutDuration(); d > 0 {
		return d
	}
	return defaultDialTimeout
}

// dialUpstream 建立到上游的新连接并完成读写闭包装配。
// addr 必须已带端口（normalizeUpstreamAddr 负责补默认端口）。
func dialUpstream(addr string, proxyType int, sslCfg config.ProxySSL) (*Proxy, error) {
	return dialUpstreamContext(context.Background(), addr, proxyType, sslCfg)
}

func dialUpstreamContext(ctx context.Context, addr string, proxyType int, sslCfg config.ProxySSL) (*Proxy, error) {
	return dialUpstreamContextWithTimeout(ctx, addr, proxyType, sslCfg, upstreamDialTimeout())
}

func dialUpstreamContextWithTimeout(ctx context.Context, addr string, proxyType int, sslCfg config.ProxySSL, timeout time.Duration) (*Proxy, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = upstreamDialTimeout()
	}
	p := &Proxy{
		ProxyAddr:      addr,
		ProxyType:      proxyType,
		ProxySSL:       sslCfg,
		poolKey:        upstreamPoolKey(addr, proxyType, sslCfg),
		connectTimeout: timeout,
		readTimeout:    timeout,
		sendTimeout:    timeout,
	}

	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", p.ProxyAddr)
	p.Read = p.read
	p.Write = p.write
	p.Close = p.close
	p.ProxyNeedClose = false

	if err != nil {
		logging.ConsoleLog.Debug().Msgf("proxy event: can't connect to upstream server %s", err.Error())
		noteDialFail(addr)
		return nil, ProxyErrorDialUpstream // no server
	}
	p.ProxyConn = conn
	// 截止时间必须在 TLS 握手之前设置，防止恶意或慢速上游在握手阶段无限挂起。
	_ = p.ProxyConn.SetDeadline(time.Now().Add(timeout))

	if p.ProxyType == config.PROXY_HTTPS {
		tlsCfg, err := buildUpstreamTLSConfig(p.ProxyAddr, sslCfg)
		if err != nil {
			logging.ConsoleLog.Debug().Msgf("proxy event: invalid upstream tls config for %s: %s", p.ProxyAddr, err.Error())
			_ = conn.Close()
			noteDialFail(addr)
			return nil, ProxyErrorDialUpstream
		}
		tlsConn := tls.Client(conn, tlsCfg)
		// 显式完成 TLS 握手与证书校验，不把证书错误延迟到首次 Write 时才暴露。
		if err := tlsConn.Handshake(); err != nil {
			logging.ConsoleLog.Debug().Msgf("proxy event: upstream tls handshake failed for %s: %s", p.ProxyAddr, err.Error())
			_ = conn.Close()
			noteDialFail(addr)
			return nil, ProxyErrorDialUpstream
		}
		p.ProxyTlsConn = tlsConn

		p.Read = p.readSSL
		p.Write = p.writeSSL
		p.Close = p.closeSSL
	}
	// 建连与握手完成后清除建连截止时间，后续发送与读取阶段按各自 send/read 超时独立刷新。
	_ = p.ProxyConn.SetDeadline(time.Time{})

	return p, nil
}

func (p *Proxy) applyLocationConfig(cfg *listener.ListenCfg, allowStream bool) {
	if cfg != nil {
		p.connectTimeout = cfg.EffectiveConnectTimeout()
		p.readTimeout = cfg.EffectiveReadTimeout()
		p.sendTimeout = cfg.EffectiveSendTimeout()
		p.forceUnbuffered = cfg.ProxyBufferingDisabled
	} else {
		d := upstreamDialTimeout()
		p.connectTimeout = d
		p.readTimeout = d
		p.sendTimeout = d
		p.forceUnbuffered = false
	}
	p.allowStream = allowStream
}

func (p *Proxy) refreshReadDeadline() {
	if p != nil && p.ProxyConn != nil && p.readTimeout > 0 {
		_ = p.ProxyConn.SetReadDeadline(time.Now().Add(p.readTimeout))
	}
}

func (p *Proxy) refreshSendDeadline() {
	if p != nil && p.ProxyConn != nil && p.sendTimeout > 0 {
		_ = p.ProxyConn.SetWriteDeadline(time.Now().Add(p.sendTimeout))
	}
}

func (p *Proxy) clearSendDeadline() {
	if p != nil && p.ProxyConn != nil && p.sendTimeout > 0 {
		_ = p.ProxyConn.SetWriteDeadline(time.Time{})
	}
}

func (p *Proxy) bindIO() {
	if p.ProxyType == config.PROXY_HTTPS && p.ProxyTlsConn != nil {
		p.Read = p.readSSL
		p.Write = p.writeSSL
		p.Close = p.closeSSL
		return
	}
	p.Read = p.read
	p.Write = p.write
	p.Close = p.close
}

// normalizeUpstreamAddr 给不带端口的上游地址补默认端口（兼容 IPv6 字面量如 "[::1]"），
// 同时作为连接池的分组键。
func normalizeUpstreamAddr(addr string, proxyType int) string {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return addr
	}
	host, port, err := net.SplitHostPort(trimmed)
	if err == nil && port != "" {
		return trimmed
	}
	if err != nil {
		host = strings.TrimPrefix(strings.TrimSuffix(trimmed, "]"), "[")
	}
	switch proxyType {
	case int(config.PROXY_HTTPS):
		return net.JoinHostPort(host, "443")
	case int(config.PROXY_HTTP):
		return net.JoinHostPort(host, "80")
	default:
		logging.PrintErr("--proxy cant not set addr")
		return addr
	}
}

func eventContext(ev *core.Event) context.Context {
	if ev != nil && ev.LisInfo != nil && ev.LisInfo.Ctx != nil {
		return ev.LisInfo.Ctx
	}
	return context.Background()
}

// connect to the server
// init read write close handler
func (p *Proxy) ProxyInit(ev *core.Event) error {
	fresh, err := dialUpstreamContextWithTimeout(eventContext(ev), normalizeUpstreamAddr(p.ProxyAddr, p.ProxyType), p.ProxyType, p.ProxySSL, p.connectTimeout)
	if err != nil {
		return err
	}
	p.ProxyAddr = fresh.ProxyAddr
	p.ProxyConn = fresh.ProxyConn
	p.ProxyTlsConn = fresh.ProxyTlsConn
	p.poolKey = fresh.poolKey
	p.closed = false
	p.bindIO()
	p.ProxyNeedClose = false
	p.ev = ev
	return nil
}

// getProxy 借一条到上游的连接。
//
// websocket 升级后连接被当作双向管道整条占用，必须在一个会话里
// 保持同一上游连接，因此由 CircleData 持有而不进池；普通 HTTP
// 请求每请求从池里借、响应后归还，跨客户端连接复用。
func getProxy(ev *core.Event, rr *core.RRcircle, cfg *listener.ListenCfg) (*Proxy, error) {
	if ev.Upgrade == "websocket" {
		if rr.ProxyConnInit {
			proxy, ok := rr.CircleData.(*Proxy)
			if !ok || proxy == nil {
				logging.ConsoleLog.Error().Msg("proxy can not convert circle data to *Proxy")
				return nil, ProxyErrorDialUpstream
			}
			return proxy, nil
		}

		proxy := Newproxy(cfg.ProxyAddr, int(cfg.Type), cfg.ProxyCache != "")
		proxy.ProxySSL = cfg.ProxySSL
		proxy.applyLocationConfig(cfg, false)
		if err := proxy.ProxyInit(ev); err != nil { // only one type error: `ProxyErrorDialUpstream`
			return nil, err
		}
		rr.ProxyConnInit = true
		rr.CircleData = proxy
		return proxy, nil
	}

	addr := normalizeUpstreamAddr(cfg.ProxyAddr, int(cfg.Type))
	poolKey := upstreamPoolKey(addr, int(cfg.Type), cfg.ProxySSL)
	connectTimeout := cfg.EffectiveConnectTimeout()
	p, err := upstreamPool().get(poolKey, func() (*Proxy, error) {
		fresh, derr := dialUpstreamContextWithTimeout(eventContext(ev), addr, int(cfg.Type), cfg.ProxySSL, connectTimeout)
		if derr != nil {
			return nil, derr
		}
		fresh.ev = ev
		return fresh, nil
	})
	if err != nil {
		return nil, err
	}
	p.ProxyNeedCache = cfg.ProxyCache != ""
	p.applyLocationConfig(cfg, true)
	p.ev = ev
	if p.reused {
		_ = p.ProxyConn.SetDeadline(time.Time{})
		p.respEmptyBody = false
		p.respReadEOF = false
		p.readGotBytes = false
		p.parsedRes = nil
	}
	return p, nil
}

// releaseProxy 在一个请求周期结束后回收上游连接：
// websocket 会话由 CircleData 持有不进池；上游要求关闭或已出错
// 关闭的连接直接丢弃；健康连接清除整体 deadline 后归还。
func releaseProxy(p *Proxy) {
	if p == nil || p.isClosed() {
		return
	}
	if p.ev != nil && p.ev.Upgraded && p.ev.Upgrade == "websocket" {
		return
	}
	if p.ProxyNeedClose {
		p.Close()
		return
	}
	p.ProxyConn.SetDeadline(time.Time{})
	key := p.poolKey
	if key == "" {
		key = upstreamPoolKey(p.ProxyAddr, p.ProxyType, p.ProxySSL)
	}
	upstreamPool().put(key, p)
}

func (p *Proxy) ChangeHeader(isKeepalive bool, tmpByte []byte, rr *core.RRcircle) string {

	var temp_res *response.Response
	reusedParsed := false
	if p.parsedRes != nil {
		temp_res = p.parsedRes
		p.parsedRes = nil
		reusedParsed = true
	} else {
		temp_res = response.ResponseInit()
		if err := temp_res.HttpResParse(string(tmpByte)); err != nil && err != response.ResponseOk {
			logging.ConsoleLog.Error().Msgf("proxy: invalid upstream response headers: %v", err)
			p.ProxyNeedClose = true
			rr.Res = response.DefaultServerHeaderError()
			return "509"
		}
	}

	var head_code string

	firstLineDec := strings.Split(temp_res.FirstLine, " ")
	if len(firstLineDec) < 2 {
		if temp_res.BodyReader != nil {
			_ = temp_res.BodyReader.Close()
			temp_res.BodyReader = nil
		}
		logging.ConsoleLog.Error().Msgf("%s", string(tmpByte))
		p.ProxyNeedClose = true
		rr.Res = response.DefaultServerHeaderError()
		return "509"
	} else {
		head_code = firstLineDec[1]
	}

	// RFC 9112：HTTP/1.1 上游默认持久连接（即使省略 Connection 头），
	// 仅在显式 Connection: close、HTTP/1.0 未声明 keep-alive、靠 EOF 结束响应，
	// 或先前读响应时已检测到 trailingBytes 违约时关闭上游连接。
	upstreamConnHeader := temp_res.GetHeader("Connection")
	if p.respReadEOF || upstreamCloseRequested(firstLineDec, upstreamConnHeader) {
		p.ProxyNeedClose = true
	}

	// 剥离上游响应中的逐跳头（101 协议升级时保留 Connection/Upgrade）。
	stripResponseHopByHop(temp_res, head_code == "101")

	temp_res.DelHeader("Server")
	temp_res.SetHeader("Server", "Fast-Https")

	temp_body := rr.Res.Body
	rr.Res = temp_res

	if rr.Res.BodyStream && rr.Res.BodyReader != nil {
		if rr.Res.BodyLength > 0 {
			rr.Res.DelHeader("Transfer-Encoding")
			rr.Res.SetHeader("Content-Length", strconv.FormatInt(rr.Res.BodyLength, 10))
		} else {
			rr.Res.DelHeader("Content-Length")
			rr.Res.DelHeader("Transfer-Encoding")
		}
		return head_code
	}

	if isKeepalive || reusedParsed {
		rr.Res.Body = temp_body
	} else if request.HasTransferEncodingToken(rr.Res.GetHeader("Transfer-Encoding"), "chunked") {
		decoded, err := request.ReadChunked(rr.Res.Body, func() ([]byte, error) {
			return nil, io.EOF
		}, maxChunkedBody())
		if err != nil {
			p.ProxyNeedClose = true
			rr.Res = response.DefaultBadGateway()
			return "502"
		}
		rr.Res.Body = decoded
		rr.Res.DelHeader("Transfer-Encoding")
		rr.Res.SetHeader("Content-Length", strconv.Itoa(len(decoded)))
	}

	// 上游靠 EOF 定界（无 Content-Length 且无 chunked）时，对 Keep-Alive 客户端必须补齐
	// Content-Length，否则客户端会一直等连接关闭导致挂死。
	if p.respReadEOF && !p.respEmptyBody && head_code != "101" && head_code != "204" && head_code != "304" &&
		rr.Res.GetHeader("Content-Length") == "" && rr.Res.GetHeader("Transfer-Encoding") == "" {
		rr.Res.SetHeader("Content-Length", strconv.Itoa(len(rr.Res.Body)))
	}

	return head_code
}

// stripResponseHopByHop 剥离上游响应里的逐跳首部及 Connection 点名的扩展首部（RFC 9110 §7.6.1）。
func stripResponseHopByHop(res *response.Response, is101 bool) {
	if res == nil {
		return
	}
	if connVal := res.GetHeader("Connection"); connVal != "" {
		for _, tok := range strings.Split(connVal, ",") {
			name := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(tok))
			if name == "" {
				continue
			}
			if is101 && strings.EqualFold(name, "Upgrade") {
				continue
			}
			res.DelHeader(name)
		}
	}
	for _, h := range []string{"Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer"} {
		res.DelHeader(h)
	}
	if !is101 {
		res.DelHeader("Connection")
		res.DelHeader("Upgrade")
	}
}

// upstreamCloseRequested 报告上游是否会在本次响应后关闭连接。
// HTTP/1.0 默认不持久，只有显式 keep-alive 才认为可复用；支持逗号分隔多 token 与大小写不敏感。
func upstreamCloseRequested(firstLine []string, connection string) bool {
	hasKeepAlive := false
	for _, token := range strings.Split(connection, ",") {
		switch strings.ToLower(strings.TrimSpace(token)) {
		case "close":
			return true
		case "keep-alive":
			hasKeepAlive = true
		}
	}
	if len(firstLine) > 0 && firstLine[0] == "HTTP/1.0" && !hasKeepAlive {
		return true
	}
	return false
}

func (p *Proxy) readFromUpstreamServer(ev *core.Event) (resData []byte, err error) {
	p.ev = ev
	p.ProxyNeedClose = false
	p.respEmptyBody = false
	p.respReadEOF = false
	p.readGotBytes = false
	p.parsedRes = nil
	if !ev.RR.Req.IsKeepalive() && ev.Upgrade != "websocket" {
		rcc := ReadConnectionClose{
			p: p,
		}
		logging.ConsoleLog.Debug().Msg("-----This is ReadConnectionClose")
		resData, err = rcc.proxyReadAll()
		p.respReadEOF = true
		if err != nil {
			if err != ProxyErrorReadFromUpstreamTimeout {
				logging.ConsoleLog.Debug().Msgf("can't read connection close %v", err.Error())
			}
			return
		}
	} else {
		rka := ReadKeepAlive{
			TryNum:          0,
			p:               p,
			allowStream:     p.allowStream && ev.Upgrade == "",
			forceUnbuffered: p.forceUnbuffered,
		}
		logging.ConsoleLog.Debug().Msg("-----This is ReadKeepAlive")
		err = rka.proxyKeepAlive()
		p.readGotBytes = rka.gotBytes
		p.respReadEOF = rka.readEOF
		if err != nil {
			if err != ProxyErrorReadFromUpstreamTimeout {
				logging.ConsoleLog.Debug().Msgf("can't read keep alive %v", err.Error())
			}
			return
		}
		p.parsedRes = rka.res
		resData = rka.finalStr
		if rka.stream == nil {
			ev.RR.Res.Body = rka.body
		}
		if rka.trailingBytes {
			p.ProxyNeedClose = true
		}
		p.respEmptyBody = rka.emptyBody && !rka.trailingBytes
		err = nil
	}
	return
}

func (p *Proxy) sendToUpstreamServer(req_data []byte) error {
	defer p.clearSendDeadline()
	for len(req_data) > 0 {
		p.refreshSendDeadline()
		n, err := p.Write(req_data)
		if err != nil {
			neterr, ok := err.(net.Error)
			if ok && neterr.Timeout() {
				logging.ConsoleLog.Debug().Msg("send to upstream server time out")
				err = ProxyErrorSendToUpstreamTimeout
				noteSendTimeout(p.ProxyAddr)
			} else {
				// 非 net.Error 的写错误（io.ErrClosedPipe、TLS 包装错误等）
				// 也必须按普通错误处理：此前这里走 Fatal（os.Exit），一条
				// 上游连接的异常写就能打死整个进程。
				logging.ConsoleLog.Debug().Msgf("send to upstream server error: %s", err.Error())
			}

			p.Close()  // close proxy connection
			return err // can't write
		}
		if n <= 0 {
			p.Close()
			return io.ErrShortWrite
		}
		req_data = req_data[n:]
	}

	return nil
}

// fast-https will send data to real server and get response from target.
// 返回上游状态码，调用方据此决定是否缓存。
func (p *Proxy) getDataFromServer(ev *core.Event, req_data []byte) (int, error) {
	method, _, _ := bytes.Cut(req_data, []byte(" "))
	reopen := func() error {
		connTimeout, readTimeout, sendTimeout := p.connectTimeout, p.readTimeout, p.sendTimeout
		allowStream, forceUnbuffered := p.allowStream, p.forceUnbuffered
		curEv, needCache := p.ev, p.ProxyNeedCache
		p.Close()
		fresh, derr := dialUpstreamContextWithTimeout(eventContext(curEv), p.ProxyAddr, p.ProxyType, p.ProxySSL, connTimeout)
		if derr != nil {
			return derr
		}
		fresh.ev = curEv
		fresh.ProxyNeedCache = needCache
		fresh.connectTimeout = connTimeout
		fresh.readTimeout = readTimeout
		fresh.sendTimeout = sendTimeout
		fresh.allowStream = allowStream
		fresh.forceUnbuffered = forceUnbuffered
		*p = *fresh
		p.bindIO()
		return p.sendToUpstreamServer(req_data)
	}

	if err := p.sendToUpstreamServer(req_data); err != nil {
		// 复用的空闲连接可能已被上游悄悄关闭：换新连接重试一次
		if !p.reused || !canReplay(string(method)) || err == ProxyErrorSendToUpstreamTimeout {
			return 0, err
		}
		if rerr := reopen(); rerr != nil {
			return 0, rerr
		}
	}

	resData, err := p.readFromUpstreamServer(ev)
	if err != nil {
		// 复用空闲连接时首次 Write 常能写进本机 TCP 缓冲，真正读首字节才暴露 EOF/RST；
		// 在尚未读到任何上游字节且方法可重放时，换新连接重试一次。
		if p.reused && !p.readGotBytes && canReplay(string(method)) && err != ProxyErrorReadFromUpstreamTimeout {
			if rerr := reopen(); rerr != nil {
				return 0, rerr
			}
			resData, err = p.readFromUpstreamServer(ev)
		}
	}
	if err != nil {
		if err != ProxyErrorReadFromUpstreamTimeout {
			logging.ConsoleLog.Debug().Msg("unhandled read form upstream server error")
		}
		return 0, err
	}

	headCode := p.ChangeHeader(ev.RR.Req.IsKeepalive(), resData, &ev.RR)
	if !ev.RR.Req.IsKeepalive() && ev.Upgrade == "" { // connection close
		if ev.RR.Res != nil && ev.RR.Res.BodyReader != nil {
			p.ProxyNeedClose = true
		} else {
			p.Close()
		}
	}
	status, _ := strconv.Atoi(headCode)
	// 这里只说明响应已经读完。HTTP 500 也算网络成功，不在这里改健康判断。
	noteHTTPResponse(p.ProxyAddr, status)

	return status, nil
}

// logProxyAccess 按响应状态与长度写一条访问日志。
func logProxyAccess(ev *core.Event, status, size int) {
	log := dynlog.DynLogger{}
	log.Status(status)
	log.Size(size)
	dynlog.Log(&log, ev)
}

// writeProxyResponse 写出响应，并按连接可复用性决定是否关闭。
func writeProxyResponse(ev *core.Event) {
	defer func() {
		if ev != nil && ev.RR.Res != nil && ev.RR.Res.BodyReader != nil {
			_ = ev.RR.Res.BodyReader.Close()
			ev.RR.Res.BodyReader = nil
		}
	}()
	if ev.RR.Req.IsKeepalive() {
		ev.Reuse = true
		if err := ev.WriteResponse(nil); err != nil || ev.IsClose {
			ev.Reuse = false
		}
		return
	}
	ev.WriteResponseClose(nil)
}

// proxyErrorResponse 把上游读取错误映射成对客户端的响应。
// 上游响应超出限额属于网关侧问题，用 502；其余沿用 500。
func proxyErrorResponse(err error) *response.Response {
	if err == ProxyErrorUpstreamBodyTooLarge {
		return response.DefaultBadGateway()
	}
	return response.DefaultServerError()
}

/*
 *************************************
 ****** Interfaces are as follows ****
 *************************************
 */
// 连接建立失败尚未发送请求。发送开始后仅允许重放幂等方法。
func canReplay(method string) bool {
	switch method {
	case "GET", "HEAD", "OPTIONS", "TRACE", "PUT", "DELETE":
		return true
	}
	return false
}

func ProxyEvent(cfg *listener.ListenCfg, ev *core.Event) {
	// 启用缓存时先查本地缓存，命中即直接回放，避免无意义建连或在全上游故障时无法服务有效缓存。
	// 升级请求（如 WebSocket）禁止走代理缓存。
	var pc *ProxyCache
	if cfg.ProxyCache != "" && !cfg.ProxyBufferingDisabled && ev.Upgrade == "" {
		zone, _ := config.Current().CacheZoneByName(cfg.ProxyCache)
		pc = NewProxyCache(zone)
		if status, ok := pc.Serve(ev); ok {
			compressResponse(cfg, ev)
			logProxyAccess(ev, status, len(ev.RR.Res.Body))
			writeProxyResponse(ev)
			return
		}
		if key, ok := pc.canCoalesce(ev); ok {
			if fetchCoalesced(cfg, pc, ev, key) {
				return
			}
		}
	}
	p, status, err := fetchUpstream(cfg, ev)
	if err != nil {
		if err == ProxyErrorDialUpstream {
			ev.RR.Res = DialFailureResponse(cfg)
		} else if pc == nil && (err == ProxyErrorSendToUpstreamTimeout || err == ProxyErrorReadFromUpstreamTimeout) {
			if !ev.RR.Req.H2 {
				ev.Close()
				ev.Reuse = false
				return
			}
			ev.RR.Res = response.DefaultBadGateway()
		} else {
			ev.RR.Res = proxyErrorResponse(err)
		}
		ev.WriteResponseClose(nil)
		return
	}
	// 仅在上游明确返回 101 Switching Protocols 且确认 Upgrade: websocket 时才进入隧道模式；
	// 若上游拒绝或忽略升级（返回 200/401/403/404 等），必须清掉升级标记并正常释放上游连接，
	// 防止攻击者借任意反代路由拿到绕过 WAF/鉴权/路径隔离的原始 TCP 隧道。
	upgraded := ev.Upgrade == "websocket" &&
		status == 101 &&
		ev.RR.Res != nil &&
		strings.EqualFold(strings.TrimSpace(ev.RR.Res.GetHeader("Upgrade")), "websocket")
	if upgraded {
		if p.ProxyConn != nil {
			_ = p.ProxyConn.SetDeadline(time.Time{})
		}
		ev.Upgraded = true
		logProxyAccess(ev, status, len(ev.RR.Res.Body))
		ev.WriteResponse(nil)
		ev.Reuse = true
		return
	}
	if ev.Upgrade != "" {
		ev.Upgrade = ""
		ev.Upgraded = false
		ev.RR.CircleData = nil
		ev.RR.ProxyConnInit = false
	}
	if ev.RR.Res != nil && ev.RR.Res.BodyReader != nil {
		// 流式响应由 BodyReader.Close 负责归还或关闭上游连接，跳过落盘缓存与整包压缩。
		writeProxyResponse(ev)
		logProxyAccess(ev, status, int(ev.RR.Res.StreamedBytes))
		return
	}
	releaseProxy(p)
	if pc != nil {
		// 保存上游原文，按每个客户端的编码偏好分别压缩。
		pc.Store(ev, status)
	}
	compressResponse(cfg, ev)
	logProxyAccess(ev, status, len(ev.RR.Res.Body))
	writeProxyResponse(ev)
}

// fetchUpstream 为普通请求和合并回源共用同一套选路、重试和被动熔断规则。
// 成功时由调用方释放连接或接管升级后的隧道。失败记账不依赖是否允许重放。
func fetchUpstream(cfg *listener.ListenCfg, ev *core.Event) (*Proxy, int, error) {
	peers, probes := orderPeers(cfg, ev, activePeers(cfg))
	tried := make(map[string]bool, len(probes))
	defer releaseUnusedProbes(probes, tried)
	for i, addr := range peers {
		if probes[addr] {
			tried[addr] = true
		}
		done := trackPeerInflight(addr)
		one := *cfg
		one.ProxyAddr = addr
		one.ProxyPeers = nil
		p, err := getProxy(ev, &ev.RR, &one)
		if err != nil {
			done()
			recordPeerFailure(addr, cfg.ProxyUpstream)
			logging.ConsoleLog.Error().Msgf("proxy: cannot dial upstream %q (path=%s): %v", addr, ev.RR.Req.Path, err)
			continue
		}
		status, err := p.getDataFromServer(ev, peerRequest(&one, ev))
		done()
		if err == nil {
			recordPeerSuccess(addr)
			return p, status, nil
		}
		p.Close()
		recordPeerFailure(addr, cfg.ProxyUpstream)
		retryable := err == ProxyErrorSendToUpstreamTimeout || err == ProxyErrorReadFromUpstreamTimeout || err == ProxyErrorDialUpstream
		if !retryable || i+1 == len(peers) || ev.Upgrade != "" || !canReplay(ev.RR.Req.Method) {
			return nil, 0, err
		}
	}
	return nil, 0, ProxyErrorDialUpstream
}

// peerRequest 按本次选中的节点构造请求，保留显式 Host 覆盖及原始缓存路径。
func peerRequest(cfg *listener.ListenCfg, ev *core.Event) []byte {
	if !cfg.PreserveHost {
		explicitHost := false
		for _, item := range cfg.ProxySetHeader {
			if strings.EqualFold(item.HeaderKey, "Host") {
				explicitHost = true
				break
			}
		}
		if !explicitHost {
			ev.RR.Req.SetHeader("Host", upstreamHost(cfg.ProxyAddr), cfg)
		}
	}
	if cfg.ProxyPassPath != "" {
		return ev.RR.Req.ByteRowTo(upstreamTarget(ev.RR.Req.Path, ev.RR.PathLocation, cfg.ProxyPassPath))
	}
	return ev.RR.Req.ByteRow()
}

func DialFailureResponse(cfg *listener.ListenCfg) *response.Response {
	res := response.DefaultServerError()
	if cfg != nil {
		response.UseFile(res, cfg.ErrorProxy)
	}
	return res
}

func ProxyFilterHandler(cfg *listener.ListenCfg, ev *core.Event) bool {
	ChangeHead(cfg, ev)
	// 应用防火墙检查已收敛到 events.EventHandler 统一执行
	return true
}

func ChangeHead(cfg *listener.ListenCfg, ev *core.Event) {
	// 先按全局 proxy 策略写入 X-Forwarded-For；下面 proxy_set_header 里的
	// 显式配置仍然可以覆盖它（与 nginx 的「后写生效」一致）。
	if ev != nil && ev.RR.Req != nil {
		// 先记下客户端连接是否复用：hop-by-hop 头剥掉后就读不到 Connection 了。
		keepalive := ev.RR.Req.IsKeepalive()
		// 先剥离逐跳头与客户端 Connection 点名头，再写入代理层生成的 X-Forwarded-For/Host，
		// 防止客户端通过 Connection 头把刚补上的代理头删掉。
		stripHopByHop(ev.RR.Req, ev.Upgrade, cfg)
		if xff := core.ForwardedForChain(cfg, ev); xff != "" {
			ev.RR.Req.SetHeader("X-Forwarded-For", xff, cfg)
		}
		// preserve_host 默认 true 原样透传；显式关闭时用上游地址，
		// 让按 Host 分虚拟主机的上游也能命中正确站点。
		if cfg != nil && !cfg.PreserveHost && strings.TrimSpace(cfg.ProxyAddr) != "" {
			ev.RR.Req.SetHeader("Host", upstreamHost(cfg.ProxyAddr), cfg)
		}
		// 剥掉 Connection 后要按客户端语义重建上游这一跳的连接头：
		// 客户端要求关闭时不补会让上游保持 keep-alive，代理按「读到连接
		// 结束」读取响应会等到超时；HTTP/1.0 的 keep-alive 则相反，默认
		// 是短连接，必须显式补回。websocket 已由 stripHopByHop 处理。
		if ev.Upgrade != "websocket" {
			switch {
			case !keepalive:
				ev.RR.Req.SetHeader("Connection", "close", cfg)
			case ev.RR.Req.Protocol == "HTTP/1.0":
				// HTTP/1.0 默认短连接，剥离后必须把 keep-alive 显式补回去。
				ev.RR.Req.SetHeader("Connection", "keep-alive", cfg)
			}
		}
	}
	for _, item := range cfg.ProxySetHeader {
		key := textproto.CanonicalMIMEHeaderKey(item.HeaderKey)
		ev.RR.Req.SetHeader(key,
			ev.GetCommandParsedStr(item.HeaderValue), cfg)
	}
}

// upstreamHost 从 proxy_pass 地址取 host:port，用于 preserve_host=false。
// 接受带不带 scheme、带路径或 userinfo 的写法。
func upstreamHost(addr string) string {
	addr = strings.TrimSpace(addr)
	if i := strings.Index(addr, "://"); i >= 0 {
		addr = addr[i+3:]
	}
	if i := strings.IndexAny(addr, "/?#"); i >= 0 {
		addr = addr[:i]
	}
	if i := strings.LastIndex(addr, "@"); i >= 0 {
		addr = addr[i+1:]
	}
	return addr
}
