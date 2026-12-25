package static

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
)

// serveNamed 与 serveStatic 相同，但可以指定文件名与完整的 ListenCfg。
func serveNamed(t *testing.T, cfg *listener.ListenCfg, name, method, accept string) string {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	ev := core.NewEvent(&listener.Listener{}, server)
	ev.RR.Req = request.RequestInit(false)
	ev.RR.Req.Method = method
	ev.RR.Req.Path = "/" + name
	ev.RR.Req.Headers["Accept-Encoding"] = accept
	ev.RR.ReqBuf = make([]byte, 4096)
	ev.RR.Res = response.ResponseInit()
	return readPipe(t, client, server, func() {
		if getResBytes(&dynlog.DynLogger{}, cfg, cfg.StaticRoot+"/"+name, "close", ev) != 1 {
			t.Error("expected file")
		}
	})
}

// R-07 回归：压缩响应的 Content-Length 必须是压缩后的字节数。
// 旧实现写成原始文件大小，客户端会按错误长度截断或一直等后续字节。
func TestStaticCompressedContentLengthMatchesBody(t *testing.T) {
	dir := t.TempDir()
	raw := strings.Repeat("compress-me-", 64)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &listener.ListenCfg{Path: "/", StaticRoot: dir, Zip: config.ZIP_GZIP}

	resp := serveNamed(t, cfg, "big.txt", "GET", "gzip")
	parts := strings.SplitN(resp, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("响应不完整：%q", resp)
	}
	if !strings.Contains(parts[0], "Content-Encoding: gzip") {
		t.Fatalf("缺少 gzip 编码：%q", parts[0])
	}
	want := strconv.Itoa(len(parts[1]))
	if !strings.Contains(parts[0], "Content-Length: "+want) {
		t.Fatalf("Content-Length 应为压缩后长度 %s，实际头：%q", want, parts[0])
	}
}

// R-07：已压缩类型默认跳过，不再二次压缩。
func TestStaticSkipsPrecompressedTypes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pic.png"), []byte(strings.Repeat("x", 512)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &listener.ListenCfg{
		Path:         "/",
		StaticRoot:   dir,
		Zip:          config.ZIP_GZIP,
		CompressSkip: config.DefaultCompressSkipTypes,
	}

	resp := serveNamed(t, cfg, "pic.png", "GET", "gzip")
	if strings.Contains(resp, "Content-Encoding") {
		t.Fatalf("png 不应被压缩：%q", resp)
	}
}

// R-07：小于 min_length 的响应不压缩。
func TestStaticRespectsCompressMinLength(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tiny.txt"), []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &listener.ListenCfg{
		Path:        "/",
		StaticRoot:  dir,
		Zip:         config.ZIP_GZIP,
		CompressMin: 1024,
	}

	resp := serveNamed(t, cfg, "tiny.txt", "GET", "gzip")
	if strings.Contains(resp, "Content-Encoding") {
		t.Fatalf("小于 min_length 的文件不应压缩：%q", resp)
	}
}

// R-01：指向站点根之外的符号链接必须可被识别并拒绝。
func TestSymlinkRejectedOutsideRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), link); err != nil {
		t.Skipf("当前环境无法创建符号链接：%v", err)
	}

	if !symlinkRejected(root, link) {
		t.Fatal("指向根外的符号链接应被拒绝")
	}
}

// R-01：根内普通文件不应被误杀。
func TestSymlinkAllowsRegularFileInsideRoot(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "ok.txt")
	if err := os.WriteFile(file, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if symlinkRejected(root, file) {
		t.Fatal("根内普通文件不应被拒绝")
	}
}
