package dynlog

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
)

func TestPathTypeName(t *testing.T) {
	cases := map[uint16]string{
		config.LOCAL:       "LOCAL",
		config.PROXY_HTTP:  "PROXY_HTTP",
		config.PROXY_HTTPS: "PROXY_HTTPS",
		config.PROXY_TCP:   "PROXY_TCP",
		config.REWRITE:     "REWRITE",
		99:                 "",
	}
	for typ, want := range cases {
		if got := pathTypeName(typ); got != want {
			t.Errorf("pathTypeName(%d) = %q, want %q", typ, got, want)
		}
	}
}

// fieldTime 是 zerolog 时间戳的兼容占位：调用本身不得 panic
func TestFieldTimeIsNoop(t *testing.T) {
	fieldTime(nil, nil, nil)
}

// countJSONObjectKeys 逐 token 扫描单行 JSON 对象，统计顶层每个 key 的出现次数；
// 不能用 json.Unmarshal 到 map，因为标准库会静默后写覆盖同名重复键。
func countJSONObjectKeys(t *testing.T, rawLine string) map[string]int {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(rawLine))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		t.Fatalf("expected JSON object start, got %v (err=%v) in %q", tok, err, rawLine)
	}
	counts := make(map[string]int)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			t.Fatalf("read key token: %v in %q", err, rawLine)
		}
		key, ok := keyTok.(string)
		if !ok {
			t.Fatalf("expected string key, got %T in %q", keyTok, rawLine)
		}
		counts[key]++
		var discard any
		if err := dec.Decode(&discard); err != nil {
			t.Fatalf("decode value for key %q: %v", key, err)
		}
	}
	return counts
}

// TestLogRegisterReloadNoDuplicateFields 回归 Issue #47 / PERF-010：
// 多次 reload 反复调用 LogRegister（以及配置中含重复字段名）不得导致访问日志字段成倍重复，
// 修改 LogFormat 后 reload 应原子切换为新字段集。
func TestLogRegisterReloadNoDuplicateFields(t *testing.T) {
	origFormat := config.Current().LogFormat
	t.Cleanup(func() {
		config.Current().LogFormat = origFormat
		LogRegister()
	})

	logDir := t.TempDir()
	logging.SetConsoleEcho(false)
	t.Cleanup(func() {
		logging.CloseLogFiles()
		logging.SetConsoleEcho(true)
	})
	if err := logging.Open(logDir); err != nil {
		t.Fatalf("logging.Open: %v", err)
	}

	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	ev := core.NewEvent(&listener.Listener{Port: "8080"}, serverConn)
	ev.Type = config.LOCAL
	ev.RR.Req = request.RequestInit(false)
	ev.RR.Req.Method = "GET"
	ev.RR.Req.Path = "/health"
	ev.RR.Req.Headers["Host"] = "example.com"
	ev.RR.Req.Headers["User-Agent"] = "test-agent/1.0"

	var dl DynLogger
	dl.Status(200)
	dl.Size(42)

	// 1. 模拟连续 5 次 reload 调用 LogRegister（且配置中故意混入重复字段名）
	config.Current().LogFormat = []string{"ip_port", "method", "path", "status", "size", "status", "method"}
	for range 5 {
		LogRegister()
	}
	if got := len(*logFields.Load()); got != 5 {
		t.Fatalf("len(logFields) after 5 reloads = %d, want 5", got)
	}
	Log(&dl, ev)

	// 2. 模拟修改 LogFormat 后再次 reload：旧字段 path/size 不应残留
	config.Current().LogFormat = []string{"method", "status"}
	for range 3 {
		LogRegister()
	}
	if got := len(*logFields.Load()); got != 2 {
		t.Fatalf("len(logFields) after format switch = %d, want 2", got)
	}
	Log(&dl, ev)

	accessPath := filepath.Join(logDir, logging.AccessLogName)
	raw, err := os.ReadFile(accessPath)
	if err != nil {
		t.Fatalf("read access.log: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("expected 2 access log lines, got %d: %q", len(lines), string(raw))
	}

	firstCounts := countJSONObjectKeys(t, string(lines[0]))
	for k, c := range firstCounts {
		if c != 1 {
			t.Fatalf("duplicate JSON key %q (count=%d) in line 1: %s", k, c, string(lines[0]))
		}
	}
	for _, wantKey := range []string{logging.FieldRemoteAddr, logging.FieldMethod, logging.FieldPath, logging.FieldStatus, logging.FieldSize} {
		if firstCounts[wantKey] != 1 {
			t.Errorf("line 1 missing expected key %q: %s", wantKey, string(lines[0]))
		}
	}

	secondCounts := countJSONObjectKeys(t, string(lines[1]))
	for k, c := range secondCounts {
		if c != 1 {
			t.Fatalf("duplicate JSON key %q (count=%d) in line 2: %s", k, c, string(lines[1]))
		}
	}
	if secondCounts[logging.FieldPath] != 0 || secondCounts[logging.FieldSize] != 0 {
		t.Errorf("stale fields leaked after reload format switch: %s", string(lines[1]))
	}
	if secondCounts[logging.FieldMethod] != 1 || secondCounts[logging.FieldStatus] != 1 {
		t.Errorf("line 2 missing switched keys: %s", string(lines[1]))
	}

	// 确保无多余后台读取阻塞
	_, _ = io.Copy(io.Discard, strings.NewReader(""))
}
