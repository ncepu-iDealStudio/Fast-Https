package proxy

import (
	"bytes"
	"errors"
	"fast-https/config"
	"fast-https/infra/logging"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"io"
	"net"
	"strconv"
	"strings"
)

var headerEndSep = []byte("\r\n\r\n")

const (
	TRY_READ_LEN        = 2048
	READ_BYTES_LEN      = 4096
	READ_BODY_BYTES_LEN = 1024
	CHUNCKED_BODY_SIZE  = 8192
)

// parseState 表示 tryToParse 对已缓冲上游响应字节的解析状态，
// 与待读取的正文字节数分离，避免负数状态码与字节数混用。
type parseState int

const (
	parseDone parseState = iota
	parseNeedMoreBody
	parseNeedHeader
	parseChunked
	parseCloseDelimited
	parseStream
	// parseInterim 表示读到 1xx 中间响应（100 Continue / 103 Early Hints 等），
	// 调用方应丢弃这段并继续读最终响应。101 是协议升级，不按中间响应处理。
	parseInterim
	parseBodyTooLarge
	parseBadFraming
)

type ReadKeepAlive struct {
	TryNum       int
	finalStr     []byte
	bodyPosition int
	res          *response.Response
	body         []byte
	p            *Proxy
	// emptyBody 表示刚解析的响应在协议上必然没有 body（HEAD / 204 / 304）。
	// 这类响应不需要等上游关闭，调用方可以复用连接。
	emptyBody bool
	// trailingBytes 表示空 body 响应的头部之后还读到了字节。上游违约时
	// 连接不能复用，否则残留字节会污染下一个请求。
	trailingBytes bool
	// readEOF 表示该响应走 readUntilEOF，无显式帧长度，连接不可复用。
	readEOF bool
	// gotBytes 表示已从上游读到至少 1 字节。
	gotBytes bool
	// allowStream 允许对 SSE 或无缓冲 location 启用流式 BodyReader 透传。
	allowStream bool
	// forceUnbuffered 对应 location 的 proxy_buffering=false。
	forceUnbuffered bool
	stream          io.ReadCloser
	streamLen       int64
}

// tryToParse 解析已缓冲的上游响应头部，返回还需继续读取的正文字节数与解析状态。
func (rka *ReadKeepAlive) tryToParse(tmpData []byte) (int, parseState) {

	tmpLen := len(tmpData)
	if tmpLen < 4 {
		return 0, parseNeedHeader
	}

	i := bytes.Index(tmpData, headerEndSep)
	if i == -1 {
		rka.TryNum = rka.TryNum + 1
		return 0, parseNeedHeader
	}
	if limit := maxUpstreamHeader(); limit > 0 && i+4 > limit {
		return 0, parseBodyTooLarge
	}

	res := response.ResponseInit()
	// 只解析头部块，避免把整个响应体转成 string 再拷贝一遍。
	if err := res.HttpResParse(string(tmpData[:i+4])); err != nil && err != response.ResponseOk {
		return 0, parseBadFraming
	}
	rka.res = res
	rka.bodyPosition = i + 4

	// 1xx（101 升级除外）是中间响应：没有 body，后面还会跟最终响应。
	// 必须先于 HEAD 判断，否则会被当成最终响应结束读取并丢掉真正的响应。
	code := responseStatusCode(res)
	if code >= 100 && code < 200 && code != 101 {
		return 0, parseInterim
	}
	// 仅在真正收到上游 101 Switching Protocols 时才在 \r\n\r\n 处结束读取；
	// 不能仅凭客户端发了 Upgrade 请求头就跳过非 101 响应的 body 帧解析。
	if code == 101 {
		rka.body = tmpData[i+4:]
		return 0, parseDone
	}

	// HEAD 的响应永远没有 body，即使头里带 Content-Length（那是 GET 的长度）。
	// 不先判 HEAD 会按 CL 去读一个永远不来的 body，直到读超时。
	if rka.isHeadRequest() {
		rka.body = nil
		rka.emptyBody = true
		rka.trailingBytes = tmpLen > i+4
		return 0, parseDone
	}

	// 204 / 304 在协议上也没有 body。304 允许带 Content-Length（表示 200
	// 时正文的长度），不能按它去读正文，否则同样会等到读超时。
	if bodylessStatus(res) {
		rka.body = nil
		rka.emptyBody = true
		rka.trailingBytes = tmpLen > i+4
		return 0, parseDone
	}

	if rka.allowStream && shouldStreamUpstreamResponse(res, code, rka.forceUnbuffered) {
		initial := tmpData[i+4:]
		if request.HasTransferEncodingToken(res.GetHeader("Transfer-Encoding"), "chunked") {
			rka.stream = newChunkedStreamReader(rka.p, initial)
			rka.streamLen = -1
			return 0, parseStream
		}
		if clStr := res.GetHeader("Content-Length"); clStr != "" {
			cl, err := strconv.ParseInt(strings.TrimSpace(clStr), 10, 64)
			if err != nil || cl < 0 {
				return 0, parseBadFraming
			}
			if cl == 0 {
				rka.body = nil
				rka.trailingBytes = len(initial) > 0
				return 0, parseDone
			}
			rka.stream = newFixedLenStreamReader(rka.p, initial, cl)
			rka.streamLen = cl
			return 0, parseStream
		}
		rka.readEOF = true
		rka.stream = newEOFStreamReader(rka.p, initial)
		rka.streamLen = -1
		return 0, parseStream
	}

	// RFC 9112 §6.3 规则 3：Transfer-Encoding 与 Content-Length 同时存在时优先按 Transfer-Encoding 解码。
	if request.HasTransferEncodingToken(res.GetHeader("Transfer-Encoding"), "chunked") {
		rka.body = tmpData[i+4:]
		return 0, parseChunked
	} else if clStr := res.GetHeader("Content-Length"); clStr != "" {
		contentLength, err := strconv.Atoi(strings.TrimSpace(clStr))
		if err != nil || contentLength < 0 {
			return 0, parseBadFraming
		}
		if limit := maxChunkedBody(); limit > 0 && contentLength > limit {
			return 0, parseBodyTooLarge
		}
		alreadyRead := tmpLen - i - 4
		needRead := contentLength - alreadyRead
		if needRead <= 0 {
			rka.body = tmpData[i+4 : i+4+contentLength]
			if needRead < 0 {
				rka.trailingBytes = true
			}
			return 0, parseDone
		}
		rka.body = tmpData[i+4:]
		return needRead, parseNeedMoreBody
	} else {
		// HTTP/1.0 风格「靠关闭连接表示响应结束」，只能读到 EOF，
		// 且这条连接不进入复用池。
		rka.body = tmpData[i+4:]
		rka.readEOF = true
		return 0, parseCloseDelimited
	}
}

// isHeadRequest 报告当前请求是否为 HEAD。rka.p / ev / Req 在单测里可能缺失。
func (rka *ReadKeepAlive) isHeadRequest() bool {
	if rka.p == nil || rka.p.ev == nil || rka.p.ev.RR.Req == nil {
		return false
	}
	return strings.EqualFold(rka.p.ev.RR.Req.Method, "HEAD")
}

// responseStatusCode 从状态行里取状态码；解析失败返回 0。
func responseStatusCode(res *response.Response) int {
	parts := strings.SplitN(res.FirstLine, " ", 3)
	if len(parts) < 2 {
		return 0
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0
	}
	return code
}

// bodylessStatus 报告状态码是否在协议上必然没有 body（204 / 304）。
func bodylessStatus(res *response.Response) bool {
	code := responseStatusCode(res)
	return code == 204 || code == 304
}

// readUntilEOF 读到上游关闭连接为止，把剩余 body 追加到响应里。
// 只有「既没有 Content-Length 也没有 chunked」的旧式响应会走到这里。
// 累计长度受 max_body_size 限制：无长度声明的响应不能让上游无限撑大内存。
func (rka *ReadKeepAlive) readUntilEOF() error {
	limit := maxChunkedBody()
	if limit > 0 && len(rka.body) > limit {
		return ProxyErrorUpstreamBodyTooLarge
	}
	buf := make([]byte, READ_BYTES_LEN)
	for {
		n, err := rka.Read(buf)
		if n > 0 {
			rka.body = append(rka.body, buf[:n]...)
			if limit > 0 && len(rka.body) > limit {
				return ProxyErrorUpstreamBodyTooLarge
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
				noteReadTimeout(proxyAddrOf(rka))
				return ProxyErrorReadFromUpstreamTimeout
			}
			return err
		}
		if n == 0 {
			return nil
		}
	}
}

// parseChunked 解码上游的 chunked 响应体，并按解码后的实际长度改写响应头。
// 此前实现只把带 chunk 帧的原始 body 原样透传，客户端会收到 chunk 元数据
// 以及与实际内容矛盾的 Content-Length。
func (rka *ReadKeepAlive) parseChunked() error {
	buf := make([]byte, CHUNCKED_BODY_SIZE)
	var readErr error
	body, err := request.ReadChunked(rka.body, func() ([]byte, error) {
		n, rerr := rka.Read(buf)
		if n > 0 {
			return buf[:n], nil
		}
		if rerr != nil {
			readErr = rerr
			return nil, rerr
		}
		return nil, io.EOF
	}, maxChunkedBody())
	if err != nil {
		if neterr, ok := readErr.(net.Error); ok && neterr.Timeout() {
			noteReadTimeout(proxyAddrOf(rka))
			return ProxyErrorReadFromUpstreamTimeout
		}
		if errors.Is(err, request.ErrBodyTooLarge) {
			return ProxyErrorUpstreamBodyTooLarge
		}
		return err
	}
	rka.res.DelHeader("Transfer-Encoding")
	rka.res.SetHeader("Content-Length", strconv.Itoa(len(body)))
	rka.res.Body = body
	rka.body = body
	return nil
}

func maxChunkedBody() int {
	if config.Current().Limit.MaxBodySize > 0 {
		return config.Current().Limit.MaxBodySize
	}
	return config.DEFAULT_MAX_BODY_SIZE
}

func maxUpstreamHeader() int {
	if config.Current().Limit.MaxHeaderSize > 0 {
		return config.Current().Limit.MaxHeaderSize
	}
	return config.DEFAULT_MAX_HEADER_SIZE
}

func (rka *ReadKeepAlive) Read(data []byte) (int, error) {
	if rka.p != nil {
		rka.p.refreshReadDeadline()
	}
	if rka.p.ProxyType == config.PROXY_HTTP {
		return rka.p.ProxyConn.Read(data)
	} else if rka.p.ProxyType == config.PROXY_HTTPS {
		return rka.p.ProxyTlsConn.Read(data)
	} else {
		logging.PrintErr("--proxy read error")
		return 0, nil
	}
}

func proxyAddrOf(rka *ReadKeepAlive) string {
	if rka == nil || rka.p == nil {
		return ""
	}
	return rka.p.ProxyAddr
}

// debug by zhangjiayue
// ReadBytes 读满 Content-Length 承诺的 body。任何读错误都必须上抛：
// 上游半响应即断开/重置时，把截断数据当 200 回给客户端（更糟的是
// 落进缓存）等于投毒；超时同样按错误处理而不是交付半截 body。
func (rka *ReadKeepAlive) ReadBytes(size int) error {
	totalLen := size
	bufSize := READ_BYTES_LEN
	if totalLen < bufSize {
		bufSize = totalLen
	}
	tmpBuf := make([]byte, bufSize)
	for totalLen > 0 {
		readLen := len(tmpBuf)
		if totalLen < readLen {
			readLen = totalLen
		}
		tempLen, err := rka.Read(tmpBuf[:readLen])
		if tempLen > 0 {
			rka.body = append(rka.body, tmpBuf[:tempLen]...)
			totalLen -= tempLen
			if totalLen <= 0 {
				return nil
			}
		}
		if err != nil {
			if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
				noteReadTimeout(proxyAddrOf(rka))
				return ProxyErrorReadFromUpstreamTimeout
			}
			return err
		}
		if tempLen == 0 {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}

func (rka *ReadKeepAlive) proxyKeepAlive() error {
	tmpByte := make([]byte, TRY_READ_LEN)
	for {
		// 先解析已缓冲的数据：1xx 之后可能已经带着最终响应到达，
		// 这时不能再 Read，否则会一直等到超时。
		need, state := rka.tryToParse(rka.finalStr)
		switch state {
		case parseDone:
			return nil
		case parseStream:
			rka.res.Body = nil
			rka.res.BodyReader = rka.stream
			rka.res.BodyLength = rka.streamLen
			rka.res.BodyStream = true
			return nil
		case parseNeedMoreBody:
			return rka.ReadBytes(need)
		case parseChunked:
			if err := rka.parseChunked(); err != nil {
				logging.ConsoleLog.Debug().Msgf("proxy: decode chunked body: %v", err)
				return err
			}
			return nil
		case parseCloseDelimited:
			// 无 Content-Length、无 chunked：按 HTTP/1.0 语义读到连接关闭。
			// 这条连接不会复用，调用方会据 ProxyNeedClose 关闭它。
			return rka.readUntilEOF()
		case parseInterim:
			// 丢弃中间响应，只保留同一段数据里最终响应的开头。
			rest := append([]byte(nil), rka.finalStr[rka.bodyPosition:]...)
			rka.finalStr = rest
			rka.body = nil
			rka.res = nil
			rka.emptyBody = false
			continue
		case parseBodyTooLarge:
			return ProxyErrorUpstreamBodyTooLarge
		case parseBadFraming:
			return errors.New("proxy: invalid upstream Content-Length")
		}
		// parseNeedHeader：头还没读完整，先按头部上限拦截再继续读。
		if limit := maxUpstreamHeader(); limit > 0 && len(rka.finalStr) > limit {
			return ProxyErrorUpstreamBodyTooLarge
		}
		lenOnce, err := rka.Read(tmpByte)
		if lenOnce > 0 {
			rka.gotBytes = true
			rka.finalStr = append(rka.finalStr, tmpByte[:lenOnce]...)
		}
		if err != nil {
			if lenOnce > 0 && err == io.EOF {
				continue
			}
			neterr, ok := err.(net.Error)
			if ok && neterr.Timeout() {
				noteReadTimeout(proxyAddrOf(rka))
				return ProxyErrorReadFromUpstreamTimeout
			} else if ok {
				logging.ConsoleLog.Debug().Msgf("proxy: unhandled net error: %v", err)
				return err // can't read
			} else {
				// 原来这里调 logger.Fatal，会直接 os.Exit(1) 把整个进程带走。
				logging.ConsoleLog.Error().Msgf("proxy: can't convert net error: %v", err)
				return err
			}
		}
		if lenOnce == 0 {
			return io.ErrUnexpectedEOF
		}
	}
}

type ReadConnectionClose struct {
	p *Proxy
}

// 短连接也按请求方法与最终响应帧读取。只有确实没有长度的响应才读到 EOF。
func (rcc *ReadConnectionClose) proxyReadAll() ([]byte, error) {
	r := ReadKeepAlive{
		p:               rcc.p,
		allowStream:     rcc.p != nil && rcc.p.allowStream,
		forceUnbuffered: rcc.p != nil && rcc.p.forceUnbuffered,
	}
	err := r.proxyKeepAlive()
	rcc.p.readGotBytes = r.gotBytes
	if err != nil {
		rcc.p.Close()
		return nil, err
	}
	rcc.p.respEmptyBody = r.emptyBody
	if r.emptyBody {
		r.res.DelHeader("Transfer-Encoding")
	}
	if r.stream != nil {
		rcc.p.ProxyNeedClose = true
	}
	// 事件路径复用解析结果，避免把完整正文重新拼接、转成字符串再解析。
	if ev := rcc.p.ev; ev != nil && ev.RR.Res != nil {
		rcc.p.parsedRes = r.res
		ev.RR.Res.Body = r.body
		return r.finalStr, nil
	}
	r.res.Body = r.body
	return r.res.GenerateResponse(), nil
}
