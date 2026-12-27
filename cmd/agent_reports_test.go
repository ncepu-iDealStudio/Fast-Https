package cmd

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentReportsComparablePreviewIdempotentAndModelPrivacy(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE points(at_ns INTEGER PRIMARY KEY,sample TEXT NOT NULL);
		CREATE TABLE site_points(at_ns INTEGER NOT NULL,site_key TEXT NOT NULL,sample TEXT NOT NULL,PRIMARY KEY(at_ns,site_key));
	`); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Minute)
	since := now.Add(-time.Hour)
	// 当前时段写入 5 个高 5xx 样本；上周同期不写样本，验证不可比提示与单期事实
	for i := range 5 {
		ts := since.Add(time.Duration(i*10) * time.Minute).UnixNano()
		if _, err := db.Exec(`INSERT INTO site_points VALUES(?,?,?)`,
			ts, "api.secret-domain.example:443",
			`{"interval_ms":600000,"runtime_ok":true,"instance":"1:1","qps":40,"p95_le_ms":600,"http_5xx_ratio":0.12}`); err != nil {
			t.Fatal(err)
		}
	}

	// 1. --preview 绝不写库、绝不泄露真实域名与事故 ID
	outPrev, _, codePrev := runCLI(t, "agent", "reports", "create",
		"--state-dir", dir,
		"--since", since.Format(time.RFC3339),
		"--until", now.Format(time.RFC3339),
		"--baseline", "last_week",
		"--site", "api.secret-domain.example:443",
		"--incident-id", "inc_secret_999",
		"--preview", "--json")
	if codePrev != 0 {
		t.Fatalf("preview failed: code=%d %s", codePrev, outPrev)
	}
	prevData := decodeOneDocument(t, outPrev)["data"].(map[string]any)
	repPrev := prevData["report"].(map[string]any)
	if repPrev["comparable"] != false {
		t.Fatalf("missing last_week data must be incomparable: %+v", repPrev)
	}
	payloadRaw, _ := json.Marshal(repPrev["outbound_preview"].(map[string]any)["payload"])
	if strings.Contains(string(payloadRaw), "secret-domain") || strings.Contains(string(payloadRaw), "inc_secret_999") {
		t.Fatalf("outbound payload leaked domain or incident_id: %s", payloadRaw)
	}
	if !strings.Contains(string(payloadRaw), `"site_alias":"site_1"`) {
		t.Fatalf("expected pseudonym site_1 in outbound payload: %s", payloadRaw)
	}
	// --preview 不应创建 agent.db
	if _, err := os.Stat(filepath.Join(dir, "agent.db")); !os.IsNotExist(err) {
		t.Fatal("--preview should not create agent.db")
	}

	// 2. 模拟 OpenAI 兼容端点，验证：调用模型、重复提交幂等复用 report_id 不重复请求模型
	var modelCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"possible_causes\":[\"上游响应超时导致 5xx 升高\"],\"missing_evidence\":[\"上游应用日志\"],\"checks\":[\"检查上游日志\"]}"}}]}`))
	}))
	defer srv.Close()
	cfgPath := filepath.Join(dir, "agent.json")
	if err := os.WriteFile(cfgPath, []byte(`{"model_url":"`+srv.URL+`","model":"local-test","model_key":"sk-super-secret","model_analysis":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 检查 model status 绝不泄露密钥原文，并提示 explain_still_active=true
	outStatus, _, codeStatus := runCLI(t, "agent", "model", "status", "--agent-config", cfgPath, "--json")
	if codeStatus != 0 || strings.Contains(outStatus, "sk-super-secret") {
		t.Fatalf("model status leaked key or failed: code=%d %s", codeStatus, outStatus)
	}
	statusData := decodeOneDocument(t, outStatus)["data"].(map[string]any)
	if statusData["local_key_source"] != "file" || statusData["explain_still_active"] != true {
		t.Fatalf("unexpected model status: %+v", statusData)
	}

	// 生成报告（第 1 次调用模型）
	createArgs := []string{"agent", "reports", "create",
		"--state-dir", dir,
		"--since", since.Format(time.RFC3339),
		"--until", now.Format(time.RFC3339),
		"--baseline", "last_week",
		"--site", "api.secret-domain.example:443",
		"--agent-config", cfgPath,
		"--use-model", "--json"}
	out1, _, code1 := runCLI(t, createArgs...)
	if code1 != 0 {
		t.Fatalf("create1 failed: code=%d %s", code1, out1)
	}
	d1 := decodeOneDocument(t, out1)["data"].(map[string]any)
	repID := d1["report"].(map[string]any)["report_id"].(string)
	if modelCalls.Load() != 1 {
		t.Fatalf("expected 1 model call, got %d", modelCalls.Load())
	}

	// 重复提交相同参数必须复用 report_id，且模型调用次数保持为 1
	out2, _, code2 := runCLI(t, createArgs...)
	if code2 != 0 {
		t.Fatalf("create2 failed: code=%d %s", code2, out2)
	}
	d2 := decodeOneDocument(t, out2)["data"].(map[string]any)
	if d2["reused"] != true || d2["report"].(map[string]any)["report_id"] != repID || modelCalls.Load() != 1 {
		t.Fatalf("duplicate create did not reuse report without calling model: calls=%d d2=%+v", modelCalls.Load(), d2)
	}

	// list & get 可重新查回报告
	outList, _, codeList := runCLI(t, "agent", "reports", "list", "--state-dir", dir, "--json")
	if codeList != 0 || !strings.Contains(outList, repID) {
		t.Fatalf("reports list failed: code=%d %s", codeList, outList)
	}
	outGet, _, codeGet := runCLI(t, "agent", "reports", "get", repID, "--state-dir", dir, "--json")
	if codeGet != 0 || !strings.Contains(outGet, "upstream_5xx_spike") {
		t.Fatalf("reports get failed: code=%d %s", codeGet, outGet)
	}

	// model_disabled=true 时连通测试不发包且返回 error
	cfgDisabled := filepath.Join(dir, "agent-disabled.json")
	if err := os.WriteFile(cfgDisabled, []byte(`{"model_url":"`+srv.URL+`","model":"local-test","model_disabled":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeTest := modelCalls.Load()
	outTest, _, codeTest := runCLI(t, "agent", "model", "test", "--agent-config", cfgDisabled, "--target", "local", "--json")
	if codeTest != 0 || modelCalls.Load() != beforeTest {
		t.Fatalf("model_disabled should block connectivity ping: code=%d calls=%d %s", codeTest, modelCalls.Load(), outTest)
	}
}
