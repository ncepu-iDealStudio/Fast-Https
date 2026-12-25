// Package events 将接受的连接分发给已注册的 HTTP/1.1 与 HTTP/2 处理器。
package events

import (
	"context"
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/color"
	"fast-https/infra/logging"
	"fast-https/runtime/filters"
	"fast-https/runtime/listener"
	"fast-https/runtime/metrics"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"net"
	"strconv"
	"time"
)

func HandleEvent(l *listener.Listener, conn net.Conn, ctx context.Context) {
	ev := core.NewEvent(l, conn)
	defer ev.Close()
	stopWatch := watchClose(ctx, ev)
	defer stopWatch()

	fif := filters.NewFilter() // Filter interface

	// 连接级钩子（黑名单、全局限流）在 HTTP 解析前就会写拒绝响应，
	// 因此 EventWrite 必须在 ConnFilter 之前装配，否则写响应时空指针。
	ev.EventWrite = EventWrite

	if !fif.Fif.ConnFilter(ev) {
		metrics.NoteRejected()
		return
	}

	for {
		select {
		case <-ctx.Done():
			logging.ConsoleLog.Debug().Msgf("Server on port %s is shutting down...\n", l.Port)
			return
		default:
			// websocket and tcp proxy through this
			if fif.Fif.ListenFilter(ev) {
				return
			}

			// parse failure and read timeout share this exit
			if parseRequest(ev, fif) != 1 {
				return
			}

			EventHandler(ev, fif)

			if !ev.EventReuse() {
				return
			}
		}
	}
}

// watchClose closes the connection when the listener context is cancelled,
// so a blocked read returns and the handler goroutine can exit.
func watchClose(ctx context.Context, ev *core.Event) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			ev.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// distribute event
func EventHandler(ev *core.Event, fif *filters.Filter) {
	metrics.RequestBegin()
	started := time.Now()
	defer func() {
		metrics.ObserveDuration(time.Since(started))
		line := ""
		if ev != nil && ev.RR.Res != nil {
			line = ev.RR.Res.FirstLine
		}
		metrics.RequestEnd(line)
	}()
	// keep-alive 复用同一个 Response：进入本请求前清掉上一条的状态行，
	// 否则漏设 FirstLine 的路径会把上一请求的码算进本请求。
	if ev.RR.Res != nil {
		ev.RR.Res.FirstLine = ""
	}

	// 保留路径（如 ACME http-01 挑战）在 location 匹配之前应答：
	// 挑战响应不能依赖站点根目录里是否恰好有那个文件。
	if core.RequestHandled(ev) {
		return
	}

	// Host 校验先于路由：enforce 模式下未命中任何 server_name 直接 421，
	// 不落到默认 server（默认 off，保持既有回落行为）。
	if filters.HostCheckRejects(ev) {
		ev.RR.Res = response.DefaultMisdirected()
		ev.WriteResponseClose(nil)
		return
	}

	cfg, ok := fif.Fif.RequestFilter(ev)
	if !ok {
		// dynlog.Log(&ev.Log, ev, "")
		ev.RR.Res = response.DefaultNotFound()
		ev.WriteResponseClose(nil)
		return
	}
	// found specific "servername && url"

	if core.LocationRejected(cfg, ev) {
		return
	}

	// 方法限制在认证/防火墙之前：允许的方法列表是路由契约，
	// 不该因为缺凭据而先返回 401。
	if !filters.MethodAllowed(cfg, ev.RR.Req.Method) {
		ev.RR.Res = response.DefaultMethodNotAllowed(cfg.AllowMethods)
		ev.WriteResponseClose(nil)
		return
	}

	if core.AuthRejected(cfg, ev) {
		return
	}
	// 应用防火墙：全项目唯一的检测检查点（location 匹配与认证之后，
	// handler 分发之前），每请求恰好一次；未配置防火墙时零开销放行。
	// 经 core.Services 钩子注入，runtime 不反向依赖功能包。
	if core.WAFRejected(cfg, ev) {
		return
	}
	ev.Type = cfg.Type
	// according to user's confgure and requets endporint handle events
	handler, ok := core.Handler(int(cfg.Type))
	if !ok || handler.RRHandler == nil {
		// 启动期 MissingHandlers 会拦下这种配置，这里只兜住运行期被撤销注册的极端情况。
		// 这条 500 之前完全静默，配置改错时看不出是哪个路由缺处理器。
		host, path := "", ""
		if ev.RR.Req != nil {
			host, path = ev.RR.Req.GetHost(), ev.RR.Req.Path
		}
		logging.ConsoleLog.Error().Msgf("events: no handler for type %d (host=%s path=%s), returning 500",
			cfg.Type, host, path)
		ev.RR.Res = response.DefaultServerError()
		ev.WriteResponseClose(nil)
		return
	}
	ev.RR.CircleHandler = handler
	if ev.RR.CircleHandler.ParseCommandHandler == nil {
		ev.RR.CircleHandler.ParseCommandHandler = core.DefaultParseCommandHandler
	}
	ev.RR.CircleHandler.ParseCommandHandler(cfg, ev)
	if !ev.RR.CircleHandler.FilterHandler(cfg, ev) {
		return
	}
	ev.RR.CircleHandler.RRHandler(cfg, ev)
}

func parseRequest(ev *core.Event, fif *filters.Filter) int {
	rr := &ev.RR
	// save request information to ev.RR.Req
	if !rr.CircleInit {
		rr.Req = request.RequestInit(false) // Create a request Object
		rr.Res = response.ResponseInit()    // Create a res Object
		rr.CircleInit = true
		rr.ReqBuf = make([]byte, core.READ_BODY_BUF_LEN)
	} else {
		rr.Req.Flush()
		resetEventState(ev)
	}

	// 读缓冲从池里取：byte_row 可能别名这段缓冲，但 parseRequest
	// 返回前所有需要保留的内容都已拷贝进 Req/Body，归还后无人再读它
	readBuf := core.GetReadBuf()
	defer core.PutReadBuf(readBuf)

	// read data (bytes and str) from socket
	byte_row := ev.ReadRequestInto(readBuf)

	if byte_row == nil { // 首次读到 EOF 或超时：只算连接结束，不计数
		return 0
	}

	// 头可能分多次到达：读完整或判非法为止。
	// 超过头长度上限按 431 拒绝（R-11），畸形请求仍按 400，两者语义不同：
	// 431 告诉客户端"头太长，改配置或精简 Cookie"，400 表示请求语法错误。
	for {
		parse := rr.Req.ParseHeader(byte_row)
		if parse == request.RequestOk {
			break
		}
		if parse != request.RequestNeedReadMore {
			// 畸形请求拒绝处理，不能带着空/半截头走进后续管线
			ev.RR.Res = response.DefaultBadRequest()
			ev.WriteResponseClose(nil)
			metrics.NoteParseError()
			return 0
		}
		if len(byte_row) > maxHeaderSize() {
			logReject(ev, "header_too_large", "http.servers_limit.max_header_size")
			ev.RR.Res = response.DefaultRequestHeaderFieldsTooLarge()
			ev.WriteResponseClose(nil)
			metrics.NoteParseError()
			return 0
		}
		ev.Conn.SetReadDeadline(time.Now().Add(time.Second * 30))
		n, err := ev.Conn.Read(rr.ReqBuf)
		if err != nil || n == 0 {
			metrics.NoteAborted()
			return 0
		}
		byte_row = append(byte_row, rr.ReqBuf[:n]...)
	}

	if !fif.Fif.HttpParseFilter(rr) {
		return -300
	}

	// parse host
	rr.Req.ParseHost(ev.LisInfo)

	// R-13：声明长度已经超限就直接 413，不发 100 Continue，
	// 让客户端在上传前就知道被拒，而不是先传完几 MB 再收到 413。
	if limit := maxBodySize(); limit > 0 {
		if cl := rr.Req.GetContentLength(); cl != "" {
			if n, err := strconv.Atoi(cl); err == nil && n > limit {
				logReject(ev, "body_too_large", "http.servers_limit.max_body_size")
				ev.RR.Res = response.DefaultPayloadTooLarge()
				ev.WriteResponseClose(nil)
				metrics.NoteAborted()
				return 0
			}
		}
	}
	// R-08：客户端要求 100-continue 且长度未超限时才回 100，再读 body。
	writeContinueIfExpected(ev, rr.Req)

	if err := rr.Req.ParseBody(byte_row); err != nil {
		logging.ConsoleLog.Debug().Msgf("%s", color.Red(err.Error()))
	}

	if request.HasToken(rr.Req.HeaderFold("Transfer-Encoding"), "chunked") {
		body, err := request.ReadChunked(rr.Req.Body.Bytes(), func() ([]byte, error) {
			ev.Conn.SetReadDeadline(time.Now().Add(time.Second))
			n, err := ev.Conn.Read(rr.ReqBuf)
			if err != nil {
				return nil, err
			}
			return append([]byte(nil), rr.ReqBuf[:n]...), nil
		}, maxBodySize())
		if err != nil {
			logging.ConsoleLog.Debug().Msgf("%s", color.Red(err.Error()))
			metrics.NoteAborted()
			return 0
		}
		rr.Req.Body.Reset()
		rr.Req.Body.Write(body)
		// 解码后的 body 与客户端原始帧描述（TE: chunked / 旧 Content-Length）
		// 已不一致。转发前按实际长度重写，避免 TE+旧 CL 的 CL.TE 请求走私，
		// 以及 TE+裸 body 被严格上游判为 400。
		rr.Req.FixRequestFraming()
		return 1
	}

	// 请求体可能随首个数据包完整到达（ParseBody 一次就读完了），此时下面的
	// 增量读取循环不会执行——所以超限检查不能只放在循环里，否则「一次性发完
	// 的超大 body」会完全绕过 max_body_size。
	tooLarge := func() bool {
		limit := maxBodySize()
		return limit > 0 && rr.Req.Body.Len() > limit
	}
	// 超过 max_body_size 必须回 413 再关闭，不能静默断连：客户端只看到连接
	// 被重置时，分不清「服务端拒绝」和「网络故障」。
	rejectTooLarge := func() {
		logging.ConsoleLog.Debug().Msgf("%s", color.Red("read body too big"))
		logReject(ev, "body_too_large", "http.servers_limit.max_body_size")
		ev.RR.Res = response.DefaultPayloadTooLarge()
		ev.WriteResponseClose(nil)
		metrics.NoteAborted()
	}
	if tooLarge() {
		rejectTooLarge()
		return 0
	}

	// headerOtherData := make([]byte, core.READ_BODY_BUF_LEN)
	for {
		if rr.Req.RequestBodyValid() {
			break
		} else {
			ev.Conn.SetReadDeadline(time.Now().Add(1 * time.Second))
			datasize, err := ev.Conn.Read(rr.ReqBuf)
			if err != nil { // read error, like time out
				logging.ConsoleLog.Debug().Msgf("%s", color.Red("read body error"))
				metrics.NoteAborted()
				return 0
			}
			byte_row = append(byte_row, rr.ReqBuf[:datasize]...)
			rr.Req.TryFixBody(rr.ReqBuf[:datasize])
			if tooLarge() {
				rejectTooLarge()
				return 0
			}
		}
	}

	return 1
}

func maxBodySize() int {
	if config.Current().Limit.MaxBodySize > 0 {
		return config.Current().Limit.MaxBodySize
	}
	return config.DEFAULT_MAX_BODY_SIZE
}

func maxHeaderSize() int {
	if config.Current().Limit.MaxHeaderSize > 0 {
		return config.Current().Limit.MaxHeaderSize
	}
	return config.DEFAULT_MAX_HEADER_SIZE
}

// writeContinueIfExpected 在客户端声明 Expect: 100-continue 且长度未超限时
// 先回一条 100 Continue，再进入 body 读取。HTTP/2 与 HTTP/1.0 不发：
// 前者由协议层处理，后者没有 100-continue 语义。
func writeContinueIfExpected(ev *core.Event, req *request.Request) {
	if ev == nil || req == nil || req.H2 || req.Protocol != "HTTP/1.1" {
		return
	}
	if !request.HasToken(req.HeaderFold("Expect"), "100-continue") {
		return
	}
	ev.Conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, _ = ev.Conn.Write([]byte("HTTP/1.1 100 Continue\r\n\r\n"))
}

// resetEventState 清掉 keep-alive 复用连接上属于"上一个请求"的连接级状态。
// 请求对象由 Request.Flush 清理，这里补 Event/RRcircle 上会被 handler 改写的字段，
// 否则上一个请求的 Upgrade、代理连接标记、命令变量会串到下一个请求。
func resetEventState(ev *core.Event) {
	ev.Upgrade = ""
	ev.Reuse = false
	ev.RR.ProxyConnInit = false
	ev.RR.CircleData = nil
	ev.RR.OriginPath = ""
	for k := range ev.RR.CircleCommandVal.Map {
		delete(ev.RR.CircleCommandVal.Map, k)
	}
}

// logReject 写一条结构化拒绝日志。
// reject_reason 是新契约字段；reason 复用安全日志既有字段，
// 这样 logs query --reason 不用改就能过滤到这些记录。
func logReject(ev *core.Event, reason, rule string) {
	ip := ""
	if ev != nil && ev.Conn != nil {
		addr := ev.Conn.RemoteAddr().String()
		if host, _, err := net.SplitHostPort(addr); err == nil {
			ip = host
		} else {
			ip = addr
		}
	}
	logging.Safe().Warn().
		Str("reject_reason", reason).
		Str("reason", reason).
		Str("rule", rule).
		Str("remote_ip", ip).
		Msg("request rejected")
}

func EventWrite(ev *core.Event, _data []byte) error {
	//fmt.Printf("%p", ev)
	ev.Conn.SetWriteDeadline(time.Now().Add(time.Second * 30))
	data := ev.ResponseBytes()
	// data := []byte("HTTP/1.1 200 OK\r\nContent-Length: 11\r\n\r\nhello world")
	for len(data) > 0 {
		n, err := ev.Conn.Write(data)
		if err != nil {
			ev.Reuse = false
			if ev.CheckIfTimeOut(err) {
				logging.PrintWarn("Warn  --core " + ev.Conn.RemoteAddr().String() + " write timeout")
				return err
			} else { // other error can not handle temporarily
				logging.PrintWarn("Error --core "+ev.Conn.RemoteAddr().String()+" writing to client ", err.Error())
				return err
			}
		}
		data = data[n:]
	}
	return nil
}
