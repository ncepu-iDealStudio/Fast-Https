package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopRuntimeAlwaysLocal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FASTHTTPS_RUNTIME_URL", "https://remote.invalid/runtime")
	if err := os.WriteFile(Binary(dir), []byte("placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd, err := command(context.Background(), dir, []string{"runtime", "status"})
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Join(cmd.Environ(), "\n")
	if strings.Contains(env, "remote.invalid") || !strings.Contains(env, "FASTHTTPS_RUNTIME_URL=http://127.0.0.1:9088/runtime") {
		t.Fatal("desktop runtime URL is not local")
	}
}

// TestEnvelopeVectors 用 testdata/envelopes.jsonl 逐条验证 --json 封套解析。
//
// 桌面端所有命令都靠这层解析，成功/失败/带警告/缺字段的形状必须稳定；
// 加一种响应只需往数据文件里加一行，不必改测试代码。
func TestEnvelopeVectors(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "envelopes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for line := 1; sc.Scan(); line++ {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		var c struct {
			Name         string `json:"name"`
			Raw          string `json:"raw"`
			WantOK       bool   `json:"want_ok"`
			WantCommand  string `json:"want_command"`
			WantDataName string `json:"want_data_name"`
			WantError    string `json:"want_error"`
		}
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatalf("testdata/envelopes.jsonl:%d: %v", line, err)
		}
		t.Run(c.Name, func(t *testing.T) {
			var env Envelope[struct {
				Name string `json:"name"`
			}]
			if err := json.Unmarshal([]byte(c.Raw), &env); err != nil {
				t.Fatalf("解析封套失败：%v", err)
			}
			if env.OK != c.WantOK || env.Command != c.WantCommand {
				t.Fatalf("ok=%v command=%q，期望 %v / %q", env.OK, env.Command, c.WantOK, c.WantCommand)
			}
			if c.WantDataName != "" && env.Data.Name != c.WantDataName {
				t.Fatalf("data.name=%q，期望 %q", env.Data.Name, c.WantDataName)
			}
			err := env.Err()
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != c.WantError {
				t.Fatalf("错误文案=%q，期望 %q", got, c.WantError)
			}
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
}

// TestEnvelopeErrorFromStdout 失败封套落在 stdout，命令行退出码非 0 时
// 必须先把封套里的 error.message 取出来，否则界面只剩「exit status 10」。
func TestEnvelopeErrorFromStdout(t *testing.T) {
	out := []byte(`{"ok":false,"command":"site.add","request_id":null,` +
		`"error":{"code":"CONFLICT","message":"site conflict: server_name localhost already used by default"},` +
		`"warnings":[]}`)
	err := envelopeError(out)
	if err == nil {
		t.Fatal("失败封套应解析出错误")
	}
	if !strings.Contains(err.Error(), "already used by default") {
		t.Errorf("错误应带原始 message，得到 %q", err.Error())
	}

	cases := []struct {
		name string
		in   []byte
		want bool
	}{
		{"空输出", nil, false},
		{"纯文本", []byte("plain text output"), false},
		{"截断的 JSON", []byte(`{"ok":false`), false},
		{"成功封套", []byte(`{"ok":true,"data":{}}`), false},
	}
	for _, c := range cases {
		if got := envelopeError(c.in) != nil; got != c.want {
			t.Errorf("%s: envelopeError = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestFatalMessage 旧命令失败时 zerolog 输出 JSON，Run 要把它翻译成
// 人话错误，而不是把整行 JSON 甩给界面（曾表现为「点停止弹一堆 JSON」）。
func TestFatalMessage(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"level":"fatal","kind":"console","time":"2026-11-10T14:00:00+08:00","message":"fast-https stop failed: access denied"}`, "fast-https stop failed: access denied"},
		{`{"level":"error","message":"write pid failed"}`, "write pid failed"},
		{"plain text output", ""},
		{`{"level":"info","message":"not an error"}`, ""},
	}
	for i, c := range cases {
		if got := fatalMessage(c.in); got != c.want {
			t.Errorf("case %d: fatalMessage(%q) = %q, want %q", i, c.in, got, c.want)
		}
	}
}
