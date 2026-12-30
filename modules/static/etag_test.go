package static

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"io"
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
	if ev.RR.Res != nil && ev.RR.Res.BodyReader != nil {
		data, err := io.ReadAll(ev.RR.Res.BodyReader)
		_ = ev.RR.Res.BodyReader.Close()
		ev.RR.Res.BodyReader = nil
		if err != nil {
			t.Fatalf("read H2 BodyReader: %v", err)
		}
		ev.RR.Res.Body = data
	}
	return ev.RR.Res
}

func TestStaticWeakETagAndConditionalPrecedence(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "app.txt")
	if err := os.WriteFile(fp, []byte("hello-etag"), 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2025, 10, 21, 7, 28, 0, 123456000, time.UTC)
	if err := os.Chtimes(fp, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	lastMod := mtime.Format(http.TimeFormat)

	// 1. 首次 GET 返回 200 并携带弱 ETag
	res := runStaticH2(t, dir, "/app.txt", nil)
	if !strings.Contains(res.FirstLine, "200") {
		t.Fatalf("expected 200, got %q", res.FirstLine)
	}
	etag := res.Headers["ETag"]
	if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("expected weak ETag, got %q", etag)
	}

	// 2. If-None-Match 匹配（强/弱形式均可）-> 304 且无正文
	res304 := runStaticH2(t, dir, "/app.txt", map[string]string{
		"If-None-Match": strings.TrimPrefix(etag, "W/"),
	})
	if !strings.Contains(res304.FirstLine, "304") {
		t.Fatalf("expected 304 on matching If-None-Match, got %q", res304.FirstLine)
	}
	if len(res304.Body) != 0 {
		t.Fatalf("expected empty body on 304, got %q", string(res304.Body))
	}
	if res304.Headers["ETag"] != etag {
		t.Fatalf("expected ETag %q preserved on 304, got %q", etag, res304.Headers["ETag"])
	}

	// 3. RFC 9110 §13.2.2：同时携带 If-None-Match（不匹配）与 If-Modified-Since（匹配）-> 必须回 200
	res200 := runStaticH2(t, dir, "/app.txt", map[string]string{
		"If-None-Match":     `W/"mismatch"`,
		"If-Modified-Since": lastMod,
	})
	if !strings.Contains(res200.FirstLine, "200") || string(res200.Body) != "hello-etag" {
		t.Fatalf("expected 200 when If-None-Match mismatches despite matching IMS, got %q body=%q", res200.FirstLine, string(res200.Body))
	}

	// 4. 仅携带 If-Modified-Since（匹配）-> 304 且带 ETag
	resIMS := runStaticH2(t, dir, "/app.txt", map[string]string{
		"If-Modified-Since": lastMod,
	})
	if !strings.Contains(resIMS.FirstLine, "304") || resIMS.Headers["ETag"] != etag {
		t.Fatalf("expected 304 with ETag on matching IMS, got %q etag=%q", resIMS.FirstLine, resIMS.Headers["ETag"])
	}
}
