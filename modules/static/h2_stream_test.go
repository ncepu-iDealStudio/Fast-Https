package static

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestStaticH2UsesStreamingBodyReader(t *testing.T) {
	dir := t.TempDir()
	content := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err := os.WriteFile(filepath.Join(dir, "video.bin"), content, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 完整文件：H2 下应挂载 BodyReader 而非整文件读入 Body
	req := request.RequestInit(true)
	req.Method = "GET"
	req.Path = "/video.bin"
	req.Protocol = "HTTP/2.0"
	ev := &core.Event{
		RR:         core.RRcircle{Req: req, Res: response.ResponseInit()},
		EventWrite: func(_ *core.Event, _ []byte) error { return nil },
	}
	cfg := &listener.ListenCfg{Type: config.LOCAL, Path: "/", StaticRoot: dir}
	StaticEvent(cfg, ev)

	if len(ev.RR.Res.Body) != 0 {
		t.Fatalf("expected empty in-memory Body for H2 streaming, got %d bytes", len(ev.RR.Res.Body))
	}
	if ev.RR.Res.BodyReader == nil {
		t.Fatal("expected non-nil BodyReader for H2 static file")
	}
	got, err := io.ReadAll(io.LimitReader(ev.RR.Res.BodyReader, ev.RR.Res.BodyLength))
	_ = ev.RR.Res.BodyReader.Close()
	if err != nil {
		t.Fatalf("read BodyReader: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("got %q, want %q", string(got), string(content))
	}

	// 2. Range 请求：同样走 BodyReader 且 Seek 到起始偏移
	reqRange := request.RequestInit(true)
	reqRange.Method = "GET"
	reqRange.Path = "/video.bin"
	reqRange.Protocol = "HTTP/2.0"
	reqRange.Headers["Range"] = "bytes=10-15"
	evRange := &core.Event{
		RR:         core.RRcircle{Req: reqRange, Res: response.ResponseInit()},
		EventWrite: func(_ *core.Event, _ []byte) error { return nil },
	}
	StaticEvent(cfg, evRange)

	if evRange.RR.Res.BodyReader == nil || evRange.RR.Res.BodyLength != 6 {
		t.Fatalf("expected BodyReader with length 6, got reader=%v len=%d", evRange.RR.Res.BodyReader, evRange.RR.Res.BodyLength)
	}
	gotRange, err := io.ReadAll(io.LimitReader(evRange.RR.Res.BodyReader, evRange.RR.Res.BodyLength))
	_ = evRange.RR.Res.BodyReader.Close()
	if err != nil {
		t.Fatalf("read range BodyReader: %v", err)
	}
	if string(gotRange) != "ABCDEF" {
		t.Fatalf("got range %q, want %q", string(gotRange), "ABCDEF")
	}
}
