package events

import (
	"bytes"
	"fast-https/core"
	"fast-https/runtime/response"
	"net/http"
	"net/http/httptest"
	"testing"
)

type trackingReadCloser struct {
	*bytes.Reader
	closed bool
}

func (t *trackingReadCloser) Close() error {
	t.closed = true
	return nil
}

func TestH2ResponseWriterStreamsBodyReaderAndCloses(t *testing.T) {
	// 1. 带 BodyLength 限制（如 Range 响应）只流式写出指定字节，并在完成后关闭底层句柄。
	rc := &trackingReadCloser{Reader: bytes.NewReader([]byte("0123456789abcdef"))}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/big.bin", nil)
	ev := core.NewEvent(nil, nil)
	ev.RR.Res = response.ResponseInit()
	ev.RR.Res.SetFirstLine(206, "Partial Content")
	ev.RR.Res.SetHeader("Content-Length", "6")
	ev.RR.Res.BodyReader = rc
	ev.RR.Res.BodyLength = 6

	out := &h2ResponseWriter{w: rec, req: req}
	if err := out.write(ev); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if !rc.closed {
		t.Fatal("expected BodyReader to be closed after streaming")
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected status 206, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != "012345" {
		t.Fatalf("expected streamed slice %q, got %q", "012345", got)
	}
	if rec.Header().Get("Content-Length") != "6" {
		t.Fatalf("expected Content-Length=6 preserved, got %q", rec.Header().Get("Content-Length"))
	}

	// 2. HEAD 请求不写出正文但仍必须关闭 BodyReader，防止 FD 泄漏。
	rcHead := &trackingReadCloser{Reader: bytes.NewReader([]byte("secret"))}
	recHead := httptest.NewRecorder()
	reqHead := httptest.NewRequest(http.MethodHead, "/big.bin", nil)
	evHead := core.NewEvent(nil, nil)
	evHead.RR.Res = response.ResponseInit()
	evHead.RR.Res.SetFirstLine(200, "OK")
	evHead.RR.Res.SetHeader("Content-Length", "6")
	evHead.RR.Res.BodyReader = rcHead
	evHead.RR.Res.BodyLength = 6

	outHead := &h2ResponseWriter{w: recHead, req: reqHead}
	if err := outHead.write(evHead); err != nil {
		t.Fatalf("HEAD write failed: %v", err)
	}
	if !rcHead.closed {
		t.Fatal("expected BodyReader to be closed on HEAD")
	}
	if recHead.Body.Len() != 0 {
		t.Fatalf("expected empty body on HEAD, got %q", recHead.Body.String())
	}
}

func TestH2HeaderSizeExceedsEarlyExit(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("X-One", "12345")
	if h2HeaderSizeExceeds(req, 4096) {
		t.Fatal("small header should not exceed 4096")
	}
	if !h2HeaderSizeExceeds(req, 100) {
		t.Fatal("header with pseudo-headers should exceed tiny limit 100")
	}
}
