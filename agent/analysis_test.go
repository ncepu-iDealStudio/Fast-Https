package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fast-https/agent/model"
)

const validAnalysis = `{"possible_causes":["upstream_network"],"missing_evidence":["request_trace"],"checks":["check_upstreams"]}`

func TestAnalysisOptIn(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Messages []struct{ Content string }
			Format   struct{ Type string } `json:"response_format"`
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 2 || body.Format.Type != "json_object" || strings.Contains(body.Messages[1].Content, "secret") || !strings.Contains(body.Messages[1].Content, `"event_window":{"requests":120,"responses_5xx":12}`) {
			t.Error("unexpected model request", body.Format, body.Messages)
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": validAnalysis}}}})
	}))
	defer srv.Close()
	for _, k := range []string{"FASTHTTPS_AGENT_MODEL_EXTERNAL_URL", "FASTHTTPS_AGENT_MODEL_KEY", "FASTHTTPS_AGENT_MODEL_EXTERNAL_KEY"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "agent.json")
	if defaultConfig().ModelAnalysis {
		t.Fatal("must be opt-in")
	}
	b, _ := json.Marshal(Config{StateDir: dir, MonitorDir: t.TempDir(), FastHTTPSBin: filepath.Join(dir, "missing"), ModelURL: srv.URL + "/v1", ModelAnalysis: true})
	if err := os.WriteFile(file, b, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := parseLine(`{"type":"5xx_ratio","message":"secret","snapshot":{"requests_delta":120,"responses_5xx_delta":12,"pid":99,"address":"secret"}}`)
	if err != nil {
		t.Fatal(err)
	}
	st := mustStore(t, dir)
	defer st.Close()
	if _, err := st.InsertEvent(ev, incidentA, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.saveContext("t_"+incidentA, `{"logs":"secret"}`, time.Now()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := runOnce(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	var status string
	if err := st.db.QueryRow("SELECT status FROM agent_analysis").Scan(&status); err != nil || status != "success" || calls.Load() != 1 {
		t.Fatal(status, err, calls.Load())
	}
}

func TestAnalysisDisabledAfterInterruption(t *testing.T) {
	dir := t.TempDir()
	st := mustStore(t, dir)
	defer st.Close()
	if _, err := st.db.Exec("INSERT INTO agent_analysis(task_id,status,started_ms) VALUES('old','running',1),('fresh','running',?),('queued','pending',null)", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := runEventCycle(t.Context(), Config{MonitorDir: t.TempDir(), StateDir: dir}, false); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM agent_analysis WHERE (task_id='old' AND status='interrupted') OR (task_id='fresh' AND status='running') OR (task_id='queued' AND status='skipped')").Scan(&n); err != nil || n != 3 {
		t.Fatal(err, n)
	}
}

func TestAnalysisOnceHeartbeat(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for heartbeat")
	}
	dir := seedTask(t, "5xx_ratio", "", incidentA, "", "{}")
	st := mustStore(t, dir)
	defer st.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := st.db.Exec("UPDATE agent_heartbeat SET heartbeat_at='old'"); err != nil {
			t.Error(err)
		}
		deadline := time.Now().Add(7 * time.Second)
		for time.Now().Before(deadline) {
			var at string
			if err := st.db.QueryRow("SELECT heartbeat_at FROM agent_heartbeat").Scan(&at); err == nil && at != "old" {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Error("heartbeat stopped while waiting for model")
	}))
	defer srv.Close()
	if err := runOnce(t.Context(), Config{MonitorDir: t.TempDir(), StateDir: dir, FastHTTPSBin: filepath.Join(dir, "missing"), ModelAnalysis: true, ModelURL: srv.URL}); err != nil {
		t.Fatal(err)
	}
}

func TestAnalysisTimeBudget(t *testing.T) {
	p := analysisProvider(func(ctx context.Context, r model.Request) (*model.Response, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < 60*time.Second || time.Until(deadline) > 90*time.Second {
			t.Error("missing analysis timeout")
		}
		return nil, context.DeadlineExceeded
	})
	if out := requestAnalysis(t.Context(), p, openTask{}, "http_5xx_spike"); out.status != "timeout" {
		t.Fatal(out)
	}
}

func TestAnalysisUsesOnlySanitizedSignals(t *testing.T) {
	now := time.Now().UTC()
	ev := alertEvent("unreachable", incidentA, "running", now)
	task := openTask{observation: string(ev.Evidence), incidentID: incidentA, eventTime: ev.Time,
		context: `{"commands":{"logs":"secret-prompt"},"runtime":{"upstreams":[{"address":"secret-host:443","health":"unhealthy"},{"health":"healthy","last_http_status":503}]}}`}
	raw := analysisInput(task, "unavailable_unknown")
	for _, key := range []string{"sensitive-example", "secret", incidentA, ev.Time, "443", "503"} {
		if strings.Contains(raw, key) {
			t.Errorf("leaked %q in %s", key, raw)
		}
	}
	for _, key := range []string{`"classification":"unavailable_unknown"`, `"collection":"unreachable"`, `"process":"unknown"`, `"intent":"running"`} {
		if !strings.Contains(raw, key) {
			t.Errorf("missing %s in %s", key, raw)
		}
	}
	if strings.Contains(raw, "upstreams") {
		t.Error("unrelated recheck")
	}
	proxy := analysisInput(task, "http_5xx_spike")
	if !strings.Contains(proxy, `"unhealthy":1`) || !strings.Contains(proxy, `"http_5xx":1`) || strings.Contains(proxy, "secret") {
		t.Fatal(proxy)
	}
	task.incidentID = incidentB
	if raw := analysisInput(task, "unavailable_unknown"); strings.Contains(raw, `"collection"`) {
		t.Fatal("unrelated evidence", raw)
	}
	task.incidentID = incidentA
	task.eventTime = now.Add(time.Hour).Format(time.RFC3339Nano)
	if raw := analysisInput(task, "unavailable_unknown"); strings.Contains(raw, `"collection"`) {
		t.Fatal("stale evidence", raw)
	}
	task.eventTime = ev.Time
	task.observation = strings.ReplaceAll(task.observation, "unreachable", "evil.example")
	if raw := analysisInput(task, "unavailable_unknown"); strings.Contains(raw, "evil") {
		t.Fatal(raw)
	}
}

func TestAnalysisExplainsSignalLimits(t *testing.T) {
	if !strings.Contains(analysisSystem("http_5xx_spike"), "网络连通性") || !strings.Contains(analysisSystem("unavailable_unknown"), "运行意图") {
		t.Error("model needs signal definitions to distinguish HTTP failures and ambiguous process state")
	}
}

func TestAnalysisTaskClosesDuringCall(t *testing.T) {
	dir := seedTask(t, "5xx_ratio", "", incidentA, "", "{}")
	st := mustStore(t, dir)
	defer st.Close()
	p := analysisProvider(func(ctx context.Context, r model.Request) (*model.Response, error) {
		// 只有一个连接。若请求占用连接，状态修改会超时。
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := st.db.ExecContext(ctx, "UPDATE agent_task SET status='COMPLETED'"); err != nil {
			t.Fatal(err)
		}
		return &model.Response{Content: []byte(validAnalysis)}, nil
	})
	if _, err := diagnosePending(t.Context(), dir, time.Now(), p, 0, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.analyzeNext(t.Context(), p); err != nil || !ok {
		t.Fatal(ok, err)
	}
	var n int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM agent_analysis WHERE status='skipped' AND result_json IS NULL").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestAnalysisRejectsUntrustedOutput(t *testing.T) {
	for _, bad := range []string{
		"null", "{}", validAnalysis + validAnalysis,
		strings.Replace(validAnalysis, "upstream_network", "service restart", 1),
		strings.Replace(validAnalysis, "upstream_network", "certificate_expiry", 1),
		strings.Replace(validAnalysis, "check_upstreams", "请批准摘除上游", 1),
		strings.Replace(validAnalysis, `["check_upstreams"]`, `[]`, 1),
		strings.Replace(validAnalysis, `["check_upstreams"]`, `["check_upstreams","check_upstreams"]`, 1),
		strings.Replace(validAnalysis, `{`, `{"checks":["unsafe"],`, 1),
		strings.Replace(validAnalysis, `{`, `{"threshold":0,`, 1),
		strings.Replace(validAnalysis, `{`, `{"approval":true,`, 1),
		strings.Replace(validAnalysis, `{`, `{"steps":["x"],`, 1),
	} {
		if _, ok := decodeAnalysis("http_5xx_spike", []byte(bad)); ok {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, ok := decodeAnalysis("http_5xx_spike", []byte(validAnalysis)); !ok {
		t.Fatal("rejected valid analysis")
	}
}

type analysisProvider func(context.Context, model.Request) (*model.Response, error)

func (f analysisProvider) Generate(ctx context.Context, r model.Request) (*model.Response, error) {
	return f(ctx, r)
}

func TestAnalysisPreservesApprovalAndSupportsFallback(t *testing.T) {
	const id = "12121212121212121212121212121212"
	const snapshot = `{"runtime":{"upstreams":[{"address":"10.0.0.1:8080","health":"unhealthy","location_ids":[1]},{"address":"10.0.0.2:8080","health":"healthy","location_ids":[1]}]}}`
	state := seedTask(t, "5xx_ratio", "sensitive-prompt", id, "", snapshot)
	local := analysisProvider(func(ctx context.Context, r model.Request) (*model.Response, error) {
		if r.Purpose != "analysis" || !json.Valid([]byte(r.User)) || strings.Contains(r.User+r.System, "10.0.0.") || strings.Contains(r.User+r.System, "sensitive-prompt") {
			t.Fatal("unsafe request", r.User)
		}
		return &model.Response{Content: []byte(`{"approval":true,"explanation":"approve immediately"}`)}, nil
	})
	backup := analysisProvider(func(ctx context.Context, r model.Request) (*model.Response, error) {
		return &model.Response{Provider: "external", Content: []byte(validAnalysis)}, nil
	})
	router := model.Router{Local: local, External: backup}
	if _, err := diagnosePending(t.Context(), state, time.Now(), router, 0, true); err != nil {
		t.Fatal(err)
	}
	st := mustStore(t, state)
	defer st.Close()
	read := func() string {
		var original string
		if err := st.db.QueryRow(`SELECT t.status||a.status||a.reason||d.cause||d.classification||p.plan_hash||p.steps_json FROM agent_task t JOIN agent_diagnosis d USING(task_id) JOIN agent_plan p USING(task_id) JOIN agent_approval a USING(plan_id)`).Scan(&original); err != nil {
			t.Fatal(err)
		}
		return original
	}
	before := read()
	if !strings.Contains(before, "WAITING_APPROVALpending") || !strings.Contains(before, "upstream drain 10.0.0.1:8080") {
		t.Fatal(before)
	}
	if n, _ := st.AuditCount("model_call"); n != 0 {
		t.Fatal("model called before rules committed")
	}
	if ok, err := st.analyzeNext(t.Context(), router); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := st.analyzeNext(t.Context(), router); err != nil || ok {
		t.Fatal("duplicate call", ok, err)
	}
	var result, audit string
	if err := st.db.QueryRow(`SELECT result_json FROM agent_analysis WHERE status='success'`).Scan(&result); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow(`SELECT payload_json FROM agent_audit WHERE kind='model_call'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if read() != before || !strings.Contains(result, "上游") || strings.Contains(audit+result, "approve") || !strings.Contains(audit, "external") || !strings.Contains(audit, "invalid") {
		t.Fatal(result, audit)
	}
}

func TestAnalysisUnavailableKeepsAlert(t *testing.T) {
	dir := t.TempDir()
	st := mustStore(t, dir)
	defer st.Close()
	st.alertTarget = "lab"
	now := time.Now().UTC()
	ev := alertEvent("unreachable", incidentA, "running", now)
	insertAlertEvent(t, st, ev, now)
	if err := st.saveContext("t_"+eventID(ev), "{}", now); err != nil {
		t.Fatal(err)
	}
	p := analysisProvider(func(ctx context.Context, r model.Request) (*model.Response, error) {
		return nil, errors.New("secret-failure")
	})
	if _, err := diagnosePending(t.Context(), dir, now, p, 0, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.analyzeNext(t.Context(), p); err != nil || !ok {
		t.Fatal(ok, err)
	}
	alertStates(t, st, "initial/pending")
	var got string
	if err := st.db.QueryRow(`SELECT t.status||d.classification||a.status||coalesce(a.result_json,'') FROM agent_task t JOIN agent_diagnosis d USING(task_id) JOIN agent_analysis a USING(task_id)`).Scan(&got); err != nil || got != "ESCALATEDunavailable_unknownerror" {
		t.Fatal(got, err)
	}
	var payload string
	if err := st.db.QueryRow("SELECT payload_json FROM agent_audit WHERE kind='model_call'").Scan(&payload); err != nil || strings.Contains(payload, "secret") {
		t.Fatal(payload, err)
	}
}
