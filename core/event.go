// Package core 定义所有功能模块共享的请求事件、处理器注册表与响应写出契约。
package core

import (
	"crypto/rand"
	"encoding/hex"
	"fast-https/config"
	"fast-https/infra/logging"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	READ_HEADER_BUF_LEN = 4096
	READ_BODY_BUF_LEN   = 4096
)

type RRcircleCommandVal struct {
	Map      map[string]string
	replacer *strings.Replacer
}

// callback item
type RRcircleHandler struct {
	ParseCommandHandler func(*listener.ListenCfg, *Event)
	FilterHandler       func(*listener.ListenCfg, *Event) bool
	RRHandler           func(*listener.ListenCfg, *Event)
}

// request and response circle
type RRcircle struct {
	Req    *request.Request
	ReqBuf []byte
	Res    *response.Response
	ResBuf []byte

	CircleInit bool
	IsCircle   bool // default is true
	CircleNum  int
	// uri after re
	OriginPath    string
	PathLocation  []int
	ProxyConnInit bool

	CircleHandler    RRcircleHandler
	CircleCommandVal RRcircleCommandVal
	Ev               *Event
	CircleData       interface{}
}

// each request event is saved in this struct
type Event struct {
	// this server is multi-platform,
	// crypto/tls package uses the same interfaces
	// so we use net.Conn
	Conn    net.Conn
	Stream  interface{}
	LisInfo *listener.Listener
	Type        uint16
	Upgrade     string
	Upgraded    bool
	RR          RRcircle
	Reuse       bool
	CacheLookup bool
	CacheHit    bool
	// RequestID 由服务端为每条 HTTP 请求独立生成（UUID v4 随机数，不信任客户端入参），
	// 用于关联安全日志、WAF 事件、访问日志与可选响应头 X-Request-ID。
	RequestID   string

	EventWrite func(*Event, []byte) error
	IsClose    bool
	ReadReady  bool
	WriteReady bool
	closeOnce  sync.Once
}

func (ev *Event) EventReuse() bool { return ev.Reuse }

// ResetRequestID 清空上一条 keep-alive 请求的追踪标识，防止跨请求误复用。
func (ev *Event) ResetRequestID() {
	if ev != nil {
		ev.RequestID = ""
	}
}

// EnsureRequestID 为当前请求生成并返回服务端可信随机 UUID v4 标识（不含任何隐私信息）。
// 同一条请求（含内部改写与日志记录）内幂等返回同一个标识。
func (ev *Event) EnsureRequestID() string {
	if ev == nil {
		return ""
	}
	if ev.RequestID != "" {
		return ev.RequestID
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	ev.RequestID = string(out[:])
	return ev.RequestID
}

func NewEvent(l *listener.Listener, conn net.Conn) *Event {
	each_event := Event{
		Conn:    conn,
		LisInfo: l,
		Reuse:   false,

		IsClose:    false, // not close
		ReadReady:  true,  // need read
		WriteReady: false, // needn't write
		RR: RRcircle{
			Ev:            nil, // include each other
			IsCircle:      true,
			CircleInit:    false,
			ProxyConnInit: false,
			CircleCommandVal: RRcircleCommandVal{
				Map: make(map[string]string), // init CircleCommandVal map
			},
		},
	}
	each_event.RR.Ev = &each_event

	return &each_event
}

func (ev *Event) CheckIfTimeOut(err error) bool {
	if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
		return true
	}
	return false
}

// readBufPool 复用热路径上的读缓冲。池化 *[]byte 避免 Put([]byte) 产生切片头装箱分配（SA6002）。
var readBufPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, READ_HEADER_BUF_LEN)
		return &b
	},
}

// GetReadBuf 取一个热路径读缓冲。归还后调用方不得再引用它或其别名。
func GetReadBuf() []byte { return *readBufPool.Get().(*[]byte) }

// PutReadBuf 归还读缓冲。
func PutReadBuf(b []byte) {
	if cap(b) >= READ_HEADER_BUF_LEN {
		b = b[:READ_HEADER_BUF_LEN]
		readBufPool.Put(&b)
	}
}

// ReadRequestInto 从连接读入调用方提供的缓冲，返回有效前缀。
// 返回 nil 表示连接已不可读（对端关闭、超时或其他错误）。
// attention: row str only can be used when parse FirstLine or Headers
// only for HTTP/1.1
func (ev *Event) ReadRequestInto(buf []byte) []byte {
	now := time.Now()
	ev.Conn.SetReadDeadline(now.Add(config.Current().Limit.ReadTimeoutDuration()))
	n, err := ev.Conn.Read(buf)
	if err != nil {
		if err == io.EOF { // read None, remoteAddr is closed
			// 连接被对端关闭是高频噪音：桌面端状态轮询、浏览器预连接、
			// 端口探测都会每秒触发多次，记 info 会把正常日志刷掉。
			// 降到 debug，info 只留给真正的业务事件。
			logging.ConsoleLog.Debug().Msgf("%s closed", ev.Conn.RemoteAddr())
			return nil
		}
		if ev.CheckIfTimeOut(err) {
			logging.PrintWarn("Warn --core " + ev.Conn.RemoteAddr().String() + " read timeout")
			return nil
		} else { // other error can not handle temporarily
			logging.PrintWarn("Error --core "+ev.Conn.RemoteAddr().String()+" reading from client", err.Error())
		}
		return nil
	}

	return buf[:n]
}

func (ev *Event) WriteResponse(data []byte) error {
	return ev.EventWrite(ev, data)
}

// SetWriteTimeout 刷新写超时。模块绕过 EventWrite 直接写连接时（静态文件）
// 必须在写之前调用，否则 write_timeout 不会生效。
func (ev *Event) SetWriteTimeout() {
	ev.Conn.SetWriteDeadline(time.Now().Add(config.Current().Limit.WriteTimeoutDuration()))
}

// ResponseBytes is the bytes written for this response.
// HEAD keeps the headers, including Content-Length, and omits the body.
func (ev *Event) ResponseBytes() []byte {
	// 安全响应头在唯一出口统一补齐，各模块不必各写一遍。
	response.ApplySecurityHeaders(ev.RR.Res)
	// 开启请求追踪时以当前请求的服务端标识覆盖 X-Request-ID，防止缓存或上游泄露他人标识。
	if ev != nil && ev.RR.Res != nil && ev.RequestID != "" && config.Current().Security.RequestIDHeaderEnabled() {
		response.ReplaceHeaderFold(ev.RR.Res, "X-Request-ID", ev.RequestID)
	}
	if ev.RR.Req != nil && ev.RR.Req.Method == "HEAD" {
		return ev.RR.Res.GenerateHeaderBytes()
	}
	return ev.RR.Res.GenerateResponse()
}

// only close the connection
// only for HTTP/1.1
// Close closes the connection once. Later calls do nothing and do not log.
func (ev *Event) Close() {
	ev.closeOnce.Do(func() {
		ev.IsClose = true
		if ev.Conn != nil {
			_ = ev.Conn.Close()
		}
	})
}

func (ev *Event) WriteResponseClose(data []byte) {
	ev.Reuse = false
	ev.WriteResponse(data)
	// 连接级拒绝发生在请求解析之前，此时 Req 为空，按 HTTP/1.1 处理。
	if ev.RR.Req == nil || !ev.RR.Req.H2 { // TODO: impove this
		ev.Close()
	}
}
