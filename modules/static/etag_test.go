package static

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runStaticH2(t *testing.T, root, uri string, headers map[string]string) *response.Response {
	t.Helper()
	req := request.RequestInit(true)
	req.Method = "GET"
	req.Path = uri
	req.Protocol = "HTTP/2.0"
	for k, v := range headers {
		req.Headers[k] = v
	}
	ev := &core.Event{
		RR: core.RRcircle{
			Req: req,
			Res: response.ResponseInit(),
		},
		EventWrite: func(_ *core.Event, _ []byte) error { return nil },
	}
	cfg := &listener.ListenCfg{
		Type:       config.LOCAL,
		Path:       "/",
		StaticRoot: root,
	}
	StaticEvent(cfg, ev)
	return ev.RR.Res
}

// readH2StreamingBody 验证 H2 200 静态响应走 BodyReader 流式写出（不把整文件驻留进 Body），
// 读取完整 BodyLength 字节并关闭底层文件句柄。
func readH2StreamingBody(t *testing.T, res *response.Response, wantLen int64) string {
	t.Helper()
	if len(res.Body) != 0 {
		t.Fatalf("expected empty in-memory Body for H2 streaming response, got %d bytes", len(res.Body))
	}
	if res.BodyReader == nil {
		t.Fatal("expected non-nil BodyReader for 200 H2 static response")
	}
	defer func() { _ = res.BodyReader.Close() }()
	if res.BodyLength != wantLen {
		t.Fatalf("BodyLength = %d, want %d", res.BodyLength, wantLen)
	}
	data, err := io.ReadAll(io.LimitReader(res.BodyReader, res.BodyLength+1))
	if err != nil {
		t.Fatalf("read BodyReader: %v", err)
	}
	if int64(len(data)) != wantLen {
		t.Fatalf("streamed %d bytes, want %d", len(data), wantLen)
	}
	return string(data)
}

// assertEmptyStaticBody 验证 304 响应既无内存 Body 也未挂载流式 BodyReader。
func assertEmptyStaticBody(t *testing.T, res *response.Response) {
	t.Helper()
	if len(res.Body) != 0 {
		t.Fatalf("expected empty Body on 304, got %q", string(res.Body))
	}
	if res.BodyReader != nil {
		_ = res.BodyReader.Close()
		t.Fatal("expected nil BodyReader on 304 response")
	}
	if res.BodyLength != 0 {
		t.Fatalf("expected BodyLength=0 on 304, got %d", res.BodyLength)
	}
}

func TestStaticWeakETagAndConditionalPrecedence(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "app.txt")
	const wantPayload = "hello-etag"
	if err := os.WriteFile(fp, []byte(wantPayload), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2025, 10, 21, 7, 28, 0, 123456000, time.UTC)
	if err := os.Chtimes(fp, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	lastMod := mtime.Format(http.TimeFormat)

	// 1. 首次 GET 返回 200、携带弱 ETag，且通过流式 BodyReader 输出 10 字节正文
	res := runStaticH2(t, dir, "/app.txt", nil)
	if !strings.Contains(res.FirstLine, "200") {
		t.Fatalf("expected 200, got %q", res.FirstLine)
	}
	if gotBody := readH2StreamingBody(t, res, int64(len(wantPayload))); gotBody != wantPayload {
		t.Fatalf("initial 200 streamed body = %q, want %q", gotBody, wantPayload)
	}
	if res.Headers["Content-Length"] != "10" {
		t.Fatalf("Content-Length = %q, want 10", res.Headers["Content-Length"])
	}
	etag := res.Headers["ETag"]
	if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("expected weak ETag, got %q", etag)
	}

	// 2. If-None-Match 匹配（强/弱形式均可）-> 304 且无内存/流式正文
	res304 := runStaticH2(t, dir, "/app.txt", map[string]string{
		"If-None-Match": strings.TrimPrefix(etag, "W/"),
	})
	if !strings.Contains(res304.FirstLine, "304") {
		t.Fatalf("expected 304 on matching If-None-Match, got %q", res304.FirstLine)
	}
	assertEmptyStaticBody(t, res304)
	if res304.Headers["ETag"] != etag {
		t.Fatalf("expected ETag %q preserved on 304, got %q", etag, res304.Headers["ETag"])
	}

	// 3. RFC 9110 §13.2.2：同时携带 If-None-Match（不匹配）与 If-Modified-Since（匹配）-> 必须回 200 + 流式完整正文
	res200 := runStaticH2(t, dir, "/app.txt", map[string]string{
		"If-None-Match":     `W/"mismatch"`,
		"If-Modified-Since": lastMod,
	})
	if !strings.Contains(res200.FirstLine, "200") {
		t.Fatalf("expected 200 when If-None-Match mismatches despite matching IMS, got %q", res200.FirstLine)
	}
	if gotBody := readH2StreamingBody(t, res200, int64(len(wantPayload))); gotBody != wantPayload {
		t.Fatalf("mismatch INM 200 streamed body = %q, want %q", gotBody, wantPayload)
	}

	// 4. 仅携带 If-Modified-Since（匹配）-> 304 空正文且带 ETag
	resIMS := runStaticH2(t, dir, "/app.txt", map[string]string{
		"If-Modified-Since": lastMod,
	})
	if !strings.Contains(resIMS.FirstLine, "304") || resIMS.Headers["ETag"] != etag {
		t.Fatalf("expected 304 with ETag on matching IMS, got %q etag=%q", resIMS.FirstLine, resIMS.Headers["ETag"])
	}
	assertEmptyStaticBody(t, resIMS)

	// 5. HTTP/1.1 写出路径下同样验证 200 流式分块写出正文与 304 空正文
	runH1 := func(hdrs map[string]string) string {
		serverConn, clientConn := net.Pipe()
		defer clientConn.Close()

		done := make(chan []byte, 1)
		go func() {
			raw, _ := io.ReadAll(clientConn)
			done <- raw
		}()

		req := request.RequestInit(false)
		req.Method = "GET"
		req.Path = "/app.txt"
		req.Protocol = "HTTP/1.1"
		for k, v := range hdrs {
			req.Headers[k] = v
		}
		ev := core.NewEvent(&listener.Listener{}, serverConn)
		ev.RR = core.RRcircle{Req: req, Res: response.ResponseInit()}
		ev.EventWrite = func(e *core.Event, chunk []byte) error {
			if chunk != nil {
				_, err := e.Conn.Write(chunk)
				return err
			}
			_, err := e.Conn.Write(e.ResponseBytes())
			return err
		}
		StaticEvent(&listener.ListenCfg{Type: config.LOCAL, Path: "/", StaticRoot: dir}, ev)
		_ = serverConn.Close()
		return string(<-done)
	}

	wire200 := runH1(map[string]string{"If-None-Match": `W/"mismatch"`, "If-Modified-Since": lastMod})
	if !strings.HasPrefix(wire200, "HTTP/1.1 200 OK\r\n") || !strings.HasSuffix(wire200, "\r\n\r\n"+wantPayload) {
		t.Fatalf("unexpected H1 200 wire response: %q", wire200)
	}
	wire304 := runH1(map[string]string{"If-None-Match": etag})
	if !strings.HasPrefix(wire304, "HTTP/1.1 304 Not Modified\r\n") || !strings.HasSuffix(wire304, "\r\n\r\n") {
		t.Fatalf("expected H1 304 with empty body, got %q", wire304)
	}
}
