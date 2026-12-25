package listener

import (
	"io"
	"net"
	"os"

	"fast-https/runtime/metrics"
)

// 位于 TLS 之下。上层仍能识别 *tls.Conn，管理端口与上游拨号不经过这里。
type trafficListener struct{ net.Listener }

func (l trafficListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &trafficConn{c}, nil
}

type trafficConn struct{ net.Conn }

func (c *trafficConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		metrics.AddIncomingBytes(uint64(n))
	}
	return n, err
}
func (c *trafficConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		metrics.AddOutgoingBytes(uint64(n))
	}
	return n, err
}

// 静态文件按有界分片调用底层 sendfile，流式响应逐次 Write 入账。
func (c *trafficConn) ReadFrom(r io.Reader) (int64, error) {
	src := r
	limit, limited := r.(*io.LimitedReader)
	if limited {
		src = limit.R
	}
	if _, file := src.(*os.File); !file {
		return io.Copy(struct{ io.Writer }{c}, r)
	}
	var total int64
	for {
		const chunk = 256 << 10
		size := int64(chunk)
		if limited {
			if limit.N <= 0 {
				return total, nil
			}
			size = min(size, limit.N)
		}
		n, err := io.CopyN(c.Conn, src, size)
		total += n
		if limited {
			limit.N -= n
		}
		if n > 0 {
			metrics.AddOutgoingBytes(uint64(n))
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}
