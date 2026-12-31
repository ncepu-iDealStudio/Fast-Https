package proxy

import (
	"bytes"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
)

const maxStreamChunkHeaderLine = 4096

// isEventStreamResponse 判断上游响应是否应当启用无缓冲实时流式透传：
//   - location 显式配置了 proxy_buffering: false；
//   - 上游响应 Content-Type 媒体类型为 text/event-stream（SSE）；
//   - 上游响应显式携带 X-Accel-Buffering: no（常见于 AI / LLM 流式推理后端）。
func shouldStreamUpstreamResponse(res *response.Response, code int, forceUnbuffered bool) bool {
	if res == nil || code < 200 || code == 204 || code == 304 {
		return false
	}
	if forceUnbuffered {
		return true
	}
	if isEventStreamContentType(res.GetHeader("Content-Type")) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(res.GetHeader("X-Accel-Buffering")), "no")
}

func isEventStreamContentType(ct string) bool {
	media, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(media), "text/event-stream")
}

func readFromProxyUpstream(p *Proxy, dst []byte) (int, error) {
	if p == nil {
		return 0, io.EOF
	}
	p.refreshReadDeadline()
	n, err := p.Read(dst)
	if err != nil {
		if neterr, ok := err.(net.Error); ok && neterr.Timeout() {
			noteReadTimeout(p.ProxyAddr)
			return n, ProxyErrorReadFromUpstreamTimeout
		}
	}
	return n, err
}

// finishProxyStream 在流式 BodyReader 关闭时回收或销毁上游连接：
// 仅当整段响应分帧完整消费、无多读尾随字节且上游未要求关闭连接时才归还连接池；
// 客户端中途断连、上游超时或任何分帧错误一律直接关闭上游连接。
func finishProxyStream(p *Proxy, completedCleanly bool) error {
	if p == nil {
		return nil
	}
	if completedCleanly && !p.ProxyNeedClose {
		releaseProxy(p)
		return nil
	}
	return p.Close()
}

type chunkStreamState uint8

const (
	chunkStateHeader chunkStreamState = iota
	chunkStateData
	chunkStateCRLF
	chunkStateTrailers
	chunkStateDone
	chunkStateErr
)

// chunkedStreamReader 以 O(1) 内存增量解码上游 Transfer-Encoding: chunked 响应流。
type chunkedStreamReader struct {
	p         *Proxy
	buf       []byte
	scratch   [4096]byte
	rem       int64
	state     chunkStreamState
	err       error
	completed bool
	closeOnce sync.Once
}

func newChunkedStreamReader(p *Proxy, initial []byte) *chunkedStreamReader {
	return &chunkedStreamReader{
		p:     p,
		buf:   append([]byte(nil), initial...),
		state: chunkStateHeader,
	}
}

func (r *chunkedStreamReader) fail(err error) (int, error) {
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	r.state = chunkStateErr
	r.err = err
	if r.p != nil {
		r.p.ProxyNeedClose = true
	}
	return 0, err
}

func (r *chunkedStreamReader) fillBuf() error {
	n, err := readFromProxyUpstream(r.p, r.scratch[:])
	if n > 0 {
		r.buf = append(r.buf, r.scratch[:n]...)
		if err == io.EOF {
			if r.p != nil {
				r.p.ProxyNeedClose = true
			}
			return nil
		}
	}
	if err != nil {
		return err
	}
	if n == 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (r *chunkedStreamReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	for {
		switch r.state {
		case chunkStateDone:
			return 0, io.EOF
		case chunkStateErr:
			return 0, r.err
		case chunkStateHeader:
			for !bytes.Contains(r.buf, []byte("\r\n")) {
				if len(r.buf) > maxStreamChunkHeaderLine {
					return r.fail(request.ErrChunkedBody)
				}
				if err := r.fillBuf(); err != nil {
					return r.fail(err)
				}
			}
			line, rest, _ := bytes.Cut(r.buf, []byte("\r\n"))
			if len(line) > maxStreamChunkHeaderLine || bytes.ContainsAny(line, "\r\n") {
				return r.fail(request.ErrChunkedBody)
			}
			r.buf = rest
			sizeToken := line
			if i := bytes.IndexByte(line, ';'); i >= 0 {
				sizeToken = line[:i]
			}
			n, err := strconv.ParseUint(strings.TrimSpace(string(sizeToken)), 16, 64)
			if err != nil || n > math.MaxInt64 {
				return r.fail(request.ErrChunkedBody)
			}
			if n == 0 {
				r.state = chunkStateTrailers
				continue
			}
			r.rem = int64(n)
			r.state = chunkStateData

		case chunkStateData:
			if len(r.buf) > 0 {
				want := len(dst)
				if want > len(r.buf) {
					want = len(r.buf)
				}
				if int64(want) > r.rem {
					want = int(r.rem)
				}
				copy(dst, r.buf[:want])
				r.buf = r.buf[want:]
				r.rem -= int64(want)
				if r.rem == 0 {
					r.state = chunkStateCRLF
				}
				return want, nil
			}
			want := len(dst)
			if int64(want) > r.rem {
				want = int(r.rem)
			}
			n, err := readFromProxyUpstream(r.p, dst[:want])
			if n > 0 {
				r.rem -= int64(n)
				if r.rem == 0 {
					r.state = chunkStateCRLF
				}
				if err != nil {
					if err == io.EOF {
						err = io.ErrUnexpectedEOF
					}
					r.state = chunkStateErr
					r.err = err
					if r.p != nil {
						r.p.ProxyNeedClose = true
					}
					return n, nil
				}
				return n, nil
			}
			if err != nil {
				return r.fail(err)
			}
			return r.fail(io.ErrUnexpectedEOF)

		case chunkStateCRLF:
			for len(r.buf) < 2 {
				if err := r.fillBuf(); err != nil {
					return r.fail(err)
				}
			}
			if r.buf[0] != '\r' || r.buf[1] != '\n' {
				return r.fail(request.ErrChunkedBody)
			}
			r.buf = r.buf[2:]
			r.state = chunkStateHeader

		case chunkStateTrailers:
			var readErr error
			rest, err := request.ConsumeChunkTrailers(r.buf, func() ([]byte, error) {
				n, rerr := readFromProxyUpstream(r.p, r.scratch[:])
				if n > 0 {
					if rerr == io.EOF && r.p != nil {
						r.p.ProxyNeedClose = true
					}
					return append([]byte(nil), r.scratch[:n]...), nil
				}
				if rerr != nil {
					readErr = rerr
					return nil, rerr
				}
				return nil, io.ErrUnexpectedEOF
			})
			r.buf = nil
			if err != nil {
				if readErr == ProxyErrorReadFromUpstreamTimeout {
					return r.fail(readErr)
				}
				return r.fail(err)
			}
			if len(rest) > 0 && r.p != nil {
				r.p.ProxyNeedClose = true
			}
			r.completed = len(rest) == 0
			r.state = chunkStateDone
			return 0, io.EOF
		}
	}
}

func (r *chunkedStreamReader) Close() error {
	var err error
	r.closeOnce.Do(func() {
		err = finishProxyStream(r.p, r.completed)
	})
	return err
}

// fixedLenStreamReader 以固定 Content-Length 增量透传上游响应体。
type fixedLenStreamReader struct {
	p             *Proxy
	buf           []byte
	rem           int64
	trailingBytes bool
	failed        bool
	closeOnce     sync.Once
}

func newFixedLenStreamReader(p *Proxy, initial []byte, total int64) *fixedLenStreamReader {
	trailing := false
	if int64(len(initial)) > total {
		initial = initial[:total]
		trailing = true
		if p != nil {
			p.ProxyNeedClose = true
		}
	}
	return &fixedLenStreamReader{
		p:             p,
		buf:           append([]byte(nil), initial...),
		rem:           total - int64(len(initial)),
		trailingBytes: trailing,
	}
}

func (r *fixedLenStreamReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if len(r.buf) > 0 {
		n := copy(dst, r.buf)
		r.buf = r.buf[n:]
		return n, nil
	}
	if r.rem <= 0 {
		return 0, io.EOF
	}
	want := len(dst)
	if int64(want) > r.rem {
		want = int(r.rem)
	}
	n, err := readFromProxyUpstream(r.p, dst[:want])
	if n > 0 {
		r.rem -= int64(n)
		if r.rem == 0 {
			if err == io.EOF && r.p != nil {
				r.p.ProxyNeedClose = true
			}
			return n, nil
		}
		if err != nil {
			r.failed = true
			if err == io.EOF {
				return n, io.ErrUnexpectedEOF
			}
			return n, err
		}
		return n, nil
	}
	if err != nil {
		r.failed = true
		if err == io.EOF {
			return 0, io.ErrUnexpectedEOF
		}
		return 0, err
	}
	r.failed = true
	return 0, io.ErrUnexpectedEOF
}

func (r *fixedLenStreamReader) Close() error {
	var err error
	r.closeOnce.Do(func() {
		clean := !r.failed && !r.trailingBytes && len(r.buf) == 0 && r.rem == 0
		err = finishProxyStream(r.p, clean)
	})
	return err
}

// eofStreamReader 增量透传靠上游关闭连接定界（无 Content-Length 且无 chunked）的流式响应。
type eofStreamReader struct {
	p         *Proxy
	buf       []byte
	closeOnce sync.Once
}

func newEOFStreamReader(p *Proxy, initial []byte) *eofStreamReader {
	if p != nil {
		p.ProxyNeedClose = true
	}
	return &eofStreamReader{
		p:   p,
		buf: append([]byte(nil), initial...),
	}
}

func (r *eofStreamReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if len(r.buf) > 0 {
		n := copy(dst, r.buf)
		r.buf = r.buf[n:]
		return n, nil
	}
	n, err := readFromProxyUpstream(r.p, dst)
	if n > 0 {
		if err == io.EOF {
			return n, io.EOF
		}
		return n, err
	}
	if err != nil {
		return 0, err
	}
	return 0, io.EOF
}

func (r *eofStreamReader) Close() error {
	var err error
	r.closeOnce.Do(func() {
		if r.p != nil {
			err = r.p.Close()
		}
	})
	return err
}
