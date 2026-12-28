package events

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/filters"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
)

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// TestParseRequestLeadingCRLFWithBodyAndOversizedHeader 覆盖 S-01b：
// 1. 前导空行 + 带 body 时，ParseBody 边界与 headerLen 一致，不把请求头拼入 body；
// 2. 大量前导空行 + 正常请求头总长度超过 max_header_size 时，返回 431。
func TestParseRequestLeadingCRLFWithBodyAndOversizedHeader(t *testing.T) {
	t.Run("leading CRLF with body", func(t *testing.T) {
		ev, client := newParseEvent(t)
		raw := "\r\n\r\nPOST /submit HTTP/1.1\r\nHost: example.com\r\nContent-Length: 5\r\n\r\nhello"
		go func() {
			_, _ = client.Write([]byte(raw))
			time.Sleep(100 * time.Millisecond)
		}()

		if code := parseRequest(ev, filters.NewFilter()); code != 1 {
			t.Fatalf("parseRequest() = %d, want 1", code)
		}
		if got := ev.RR.Req.Body.String(); got != "hello" {
			t.Fatalf("body = %q, want %q", got, "hello")
		}
		if ev.RR.Req.Method != "POST" || ev.RR.Req.Path != "/submit" {
			t.Fatalf("request line = %s %s", ev.RR.Req.Method, ev.RR.Req.Path)
		}
	})

	t.Run("leading CRLF pushes header over max_header_size", func(t *testing.T) {
		withLimit(t, func(c *config.Fast_Https) { c.Limit.MaxHeaderSize = 64 })

		ev, client := newParseEvent(t)
		_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
		// 20 个前导 CRLF（40 字节）+ 42 字节正常头 = 82 字节 > 64 字节上限
		raw := strings.Repeat("\r\n", 20) + "GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"

		done := make(chan int, 1)
		go func() { done <- parseRequest(ev, filters.NewFilter()) }()
		go func() { _, _ = client.Write([]byte(raw)) }()

		status := readStatusLine(t, bufio.NewReader(client))
		if !strings.Contains(status, "431") {
			t.Fatalf("状态行 = %q，期望 431", status)
		}
		select {
		case code := <-done:
			if code != 0 {
				t.Fatalf("parseRequest() = %d，期望 0", code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("parseRequest 未返回")
		}
	})
}

// TestParseRequestPipelinedSmugglingWithoutContentLength 覆盖 S-01c：
// 无 Content-Length 且非 chunked 的非安全方法（POST/PUT/DELETE）按 RFC 9112 §6.3 规则 7
// 正文长度为 0，不得把同包后续 pipelined 字节当作正文转发；同时不破坏合法带 CL 的 multipart。
func TestParseRequestPipelinedSmugglingWithoutContentLength(t *testing.T) {
	smuggled := "GET /admin HTTP/1.1\r\nHost: example.com\r\n\r\n"
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			ev, client := newParseEvent(t)
			raw := method + " /api HTTP/1.1\r\nHost: example.com\r\n\r\n" + smuggled
			go func() {
				_, _ = client.Write([]byte(raw))
				time.Sleep(100 * time.Millisecond)
			}()

			if code := parseRequest(ev, filters.NewFilter()); code != 1 {
				t.Fatalf("parseRequest() = %d, want 1", code)
			}
			if ev.RR.Req.Body.Len() != 0 {
				t.Fatalf("%s without CL carried smuggled body: %q", method, ev.RR.Req.Body.String())
			}
			if bytes.Contains(ev.RR.Req.ByteRow(), []byte("GET /admin")) {
				t.Fatalf("ByteRow() leaked pipelined bytes: %q", string(ev.RR.Req.ByteRow()))
			}
		})
	}

	t.Run("multipart without Content-Length does not swallow pipelined request", func(t *testing.T) {
		ev, client := newParseEvent(t)
		raw := "POST /upload HTTP/1.1\r\nHost: example.com\r\n" +
			"Content-Type: multipart/form-data; boundary=END\r\n\r\n" + smuggled
		go func() {
			_, _ = client.Write([]byte(raw))
			time.Sleep(100 * time.Millisecond)
		}()

		if code := parseRequest(ev, filters.NewFilter()); code != 1 {
			t.Fatalf("parseRequest() = %d, want 1", code)
		}
		if ev.RR.Req.Body.Len() != 0 {
			t.Fatalf("CL-less multipart swallowed body: %q", ev.RR.Req.Body.String())
		}
	})

	t.Run("multipart with Content-Length preserved", func(t *testing.T) {
		ev, client := newParseEvent(t)
		body := "--abc\r\nContent-Disposition: form-data; name=\"k\"\r\n\r\nv\r\n--abc--\r\n"
		raw := "POST /upload HTTP/1.1\r\nHost: example.com\r\n" +
			"Content-Type: multipart/form-data; boundary=abc\r\n" +
			"Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
		go func() {
			_, _ = client.Write([]byte(raw))
			time.Sleep(100 * time.Millisecond)
		}()

		if code := parseRequest(ev, filters.NewFilter()); code != 1 {
			t.Fatalf("parseRequest() = %d, want 1", code)
		}
		if ev.RR.Req.Body.String() != body {
			t.Fatalf("multipart body = %q, want %q", ev.RR.Req.Body.String(), body)
		}
	})
}

// TestParseRequestMultipartMissingBoundaryReturns400 覆盖 S-08a 端到端拒绝。
func TestParseRequestMultipartMissingBoundaryReturns400(t *testing.T) {
	ev, client := newParseEvent(t)
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))

	raw := "POST /upload HTTP/1.1\r\nHost: example.com\r\nContent-Type: multipart/form-data\r\n\r\nhello"
	done := make(chan int, 1)
	go func() { done <- parseRequest(ev, filters.NewFilter()) }()
	go func() { _, _ = client.Write([]byte(raw)) }()

	status := readStatusLine(t, bufio.NewReader(client))
	if !strings.Contains(status, "400") {
		t.Fatalf("状态行 = %q，期望 400", status)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("parseRequest() = %d，期望 0", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("parseRequest 未返回")
	}
}

// trackingBody 用于验证 fillRequest 在空正文场景下不会调用 Read。
type trackingBody struct {
	readCalled bool
	closed     bool
	r          io.Reader
}

func (b *trackingBody) Read(p []byte) (int, error) {
	b.readCalled = true
	if b.r == nil {
		return 0, io.EOF
	}
	return b.r.Read(p)
}

func (b *trackingBody) Close() error {
	b.closed = true
	return nil
}

// TestFillRequestSkipsBodyReadWhenEmpty 覆盖 S-22a：
// ContentLength == 0 && len(TransferEncoding) == 0 时（含 DELETE / POST）统一跳过读取。
func TestFillRequestSkipsBodyReadWhenEmpty(t *testing.T) {
	for _, method := range []string{http.MethodDelete, http.MethodPost, http.MethodGet} {
		t.Run("empty/"+method, func(t *testing.T) {
			tb := &trackingBody{}
			r, err := http.NewRequest(method, "https://example.com/items/1", nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Body = tb
			r.ContentLength = 0
			r.TransferEncoding = nil

			req := request.RequestInit(true)
			if code := fillRequest(req, r); code != 0 {
				t.Fatalf("fillRequest() = %d, want 0", code)
			}
			if tb.readCalled {
				t.Fatalf("%s with ContentLength=0 must not call Body.Read", method)
			}
			if !tb.closed {
				t.Fatalf("%s with ContentLength=0 must close Body", method)
			}
		})
	}

	t.Run("DELETE with streaming body still read", func(t *testing.T) {
		tb := &trackingBody{r: strings.NewReader("payload")}
		r, err := http.NewRequest(http.MethodDelete, "https://example.com/items/1", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Body = tb
		r.ContentLength = -1

		req := request.RequestInit(true)
		if code := fillRequest(req, r); code != 0 {
			t.Fatalf("fillRequest() = %d, want 0", code)
		}
		if !tb.readCalled {
			t.Fatal("DELETE with unknown ContentLength=-1 must read body")
		}
		if req.Body.String() != "payload" {
			t.Fatalf("body = %q, want %q", req.Body.String(), "payload")
		}
		if req.GetContentLength() != "7" {
			t.Fatalf("Content-Length = %q, want 7", req.GetContentLength())
		}
	})

	t.Run("H2 body read error rejected as 400", func(t *testing.T) {
		r, _ := http.NewRequest(http.MethodPost, "https://example.com/upload", nil)
		r.Body = io.NopCloser(errReader{err: errors.New("stream reset")})
		r.ContentLength = -1

		if code := fillRequest(request.RequestInit(true), r); code != http.StatusBadRequest {
			t.Fatalf("fillRequest(err body) = %d, want 400", code)
		}
	})

	t.Run("H2 response applies security headers", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
		ev := core.NewEvent(nil, nil)
		ev.RR.Req = request.RequestInit(true)
		ev.RR.Res = response.ResponseInit()
		ev.RR.Res.SetFirstLine(200, "OK")
		ev.RR.Res.SetBody([]byte("ok"))

		w := &h2ResponseWriter{w: rec, req: req}
		if err := w.write(ev); err != nil {
			t.Fatalf("write: %v", err)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
		}
	})

	t.Run("H2 asterisk only allowed for OPTIONS", func(t *testing.T) {
		rGet, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
		rGet.URL.Path = "*"
		if code := fillRequest(request.RequestInit(true), rGet); code != http.StatusBadRequest {
			t.Fatalf("H2 GET * = %d, want 400", code)
		}

		rOpt, _ := http.NewRequest(http.MethodOptions, "https://example.com", nil)
		rOpt.URL.Path = "*"
		if code := fillRequest(request.RequestInit(true), rOpt); code != 0 {
			t.Fatalf("H2 OPTIONS * = %d, want 0", code)
		}
	})
}
