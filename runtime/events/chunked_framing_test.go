package events

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"fast-https/core"
	"fast-https/runtime/filters"
	"fast-https/runtime/listener"
)

const e2eChunkedBody = "b\r\nhello world\r\n0\r\n\r\n"

type upstreamResult struct {
	contentLength int64
	transferEnc   []string
	body          string
	err           error
}

// 真实端到端复现：客户端经 net.Pipe 走完整的 parseRequest 管线：
//
//   - A: CL=5 + TE=chunked（CL.TE 走私）按 RFC 9112 §6.1/§6.3 在入口直接 400 拒绝
//   - B: 合法 TE=chunked 上传解码后改写为 Content-Length: 11，严格上游（net/http）完整接收。
func TestParseRequestChunkedForwardsConsistentFraming(t *testing.T) {
	t.Run("CL.TE smuggling rejected with 400", func(t *testing.T) {
		ev, client := newParseEvent(t)
		_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
		raw := "POST /index.html HTTP/1.1\r\nHost: example.com\r\n" +
			"Content-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n" + e2eChunkedBody

		codeCh := make(chan int, 1)
		go func() { codeCh <- parseRequest(ev, filters.NewFilter()) }()
		go func() { _, _ = client.Write([]byte(raw)) }()

		status := readStatusLine(t, bufio.NewReader(client))
		if !strings.Contains(status, "400") {
			t.Fatalf("status = %q, want 400", status)
		}
		select {
		case code := <-codeCh:
			if code != 0 {
				t.Fatalf("parseRequest() = %d, want 0", code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("parseRequest timed out")
		}
	})

	t.Run("legit chunked upload", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skipf("loopback listen unavailable: %v", err)
		}
		defer ln.Close()

		resultCh := make(chan upstreamResult, 1)
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				resultCh <- upstreamResult{err: err}
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			req, err := http.ReadRequest(bufio.NewReader(conn))
			if err != nil {
				resultCh <- upstreamResult{err: err}
				return
			}
			body, err := io.ReadAll(req.Body)
			resultCh <- upstreamResult{
				contentLength: req.ContentLength,
				transferEnc:   req.TransferEncoding,
				body:          string(body),
				err:           err,
			}
		}()

		server, client := net.Pipe()
		defer client.Close()
		raw := "POST /index.html HTTP/1.1\r\nHost: example.com\r\n" +
			"Transfer-Encoding: chunked\r\n\r\n" + e2eChunkedBody
		go func() {
			_, _ = client.Write([]byte(raw))
			time.Sleep(150 * time.Millisecond)
		}()

		ev := core.NewEvent(&listener.Listener{}, server)
		codeCh := make(chan int, 1)
		go func() { codeCh <- parseRequest(ev, filters.NewFilter()) }()
		select {
		case code := <-codeCh:
			if code != 1 {
				t.Fatalf("parseRequest() = %d, want 1", code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("parseRequest timed out")
		}

		upstream, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatalf("dial upstream: %v", err)
		}
		defer upstream.Close()
		forwarded := ev.RR.Req.ByteRow()
		if _, err := upstream.Write(forwarded); err != nil {
			t.Fatalf("write forwarded bytes: %v", err)
		}

		select {
		case got := <-resultCh:
			if got.err != nil {
				t.Fatalf("strict upstream rejected forwarded request: %v\n%s", got.err, forwarded)
			}
			if got.contentLength != 11 {
				t.Fatalf("upstream ContentLength = %d, want 11\n%s", got.contentLength, forwarded)
			}
			if len(got.transferEnc) != 0 {
				t.Fatalf("upstream TransferEncoding = %v, want empty\n%s", got.transferEnc, forwarded)
			}
			if got.body != "hello world" {
				t.Fatalf("upstream body = %q, want %q", got.body, "hello world")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("upstream never parsed the forwarded request")
		}
	})
}
