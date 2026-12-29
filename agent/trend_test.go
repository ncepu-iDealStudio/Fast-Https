package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fast-https/agent/model"
)

type stubTrendModel struct {
	calls   int
	lastReq model.Request
	reply   string
	err     error
}

func (s *stubTrendModel) Generate(_ context.Context, req model.Request) (*model.Response, error) {
	s.calls++
	s.lastReq = req
	if s.err != nil {
		return nil, s.err
	}
	return &model.Response{Provider: "local", Model: "stub", Content: json.RawMessage(s.reply)}, nil
}

func TestModelDisabledBlocksAllCalls(t *testing.T) {
	cfg := defaultConfig()
	cfg.ModelURL = "http://127.0.0.1:11434/v1"
	cfg.Model = "qwen2.5"
	cfg.ModelAnalysis = true
	if cfg.models() == nil {
		t.Fatal("expected provider when enabled")
	}
	cfg.ModelDisabled = true
	if cfg.models() != nil {
		t.Fatal("ModelDisabled=true must return nil provider (zero model calls)")
	}
}

func TestEvaluateTrendScenariosAndDivergence(t *testing.T) {
	cpu90 := 0.90
	p20 := 20.0
	p800 := 800.0
	probeOK := true

	cases := []struct {
		name      string
		in        TrendEvalInput
		wantClass string
	}{
		{
			name:      "healthy high throughput",
			in:        TrendEvalInput{WindowMinutes: 60, Granularity: "raw", Samples: 60, CoverageRatio: 0.95, QPSMean: 250, P95MaxMS: &p20, ErrorRatio: 0.001, HostCPUMean: &cpu90},
			wantClass: "healthy_high_throughput",
		},
		{
			name:      "sustained overload",
			in:        TrendEvalInput{WindowMinutes: 60, Granularity: "raw", Samples: 60, CoverageRatio: 0.95, QPSMean: 250, P95MaxMS: &p800, ErrorRatio: 0.08, HostCPUMean: &cpu90},
			wantClass: "sustained_overload",
		},
		{
			name:      "health page ok but api 5xx",
			in:        TrendEvalInput{WindowMinutes: 60, Granularity: "raw", SiteAlias: "site_1", Samples: 60, CoverageRatio: 0.95, QPSMean: 40, ErrorRatio: 0.12, ActiveProbeOK: &probeOK},
			wantClass: "upstream_5xx_spike",
		},
		{
			name:      "shared backend failure",
			in:        TrendEvalInput{WindowMinutes: 60, Granularity: "raw", SiteAlias: "site_1", Samples: 60, CoverageRatio: 0.95, QPSMean: 40, ErrorRatio: 0.15, SharedBackendFail: true},
			wantClass: "shared_backend_failure",
		},
		{
			name:      "host busy but sites healthy",
			in:        TrendEvalInput{WindowMinutes: 60, Granularity: "raw", Samples: 60, CoverageRatio: 0.95, QPSMean: 15, P95MaxMS: &p20, ErrorRatio: 0, HostCPUMean: &cpu90},
			wantClass: "host_busy_sites_healthy",
		},
		{
			name:      "coverage gap",
			in:        TrendEvalInput{WindowMinutes: 60, Granularity: "raw", Samples: 2, CoverageRatio: 0.1},
			wantClass: "coverage_gap",
		},
		{
			name:      "maintenance",
			in:        TrendEvalInput{WindowMinutes: 60, Granularity: "raw", Samples: 30, CoverageRatio: 0.8, MaintenanceActive: true},
			wantClass: "maintenance",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateTrendFacts(t.Context(), tc.in, nil)
			if got.RuleClassification != tc.wantClass || got.ModelStatus != "disabled" {
				t.Fatalf("got=%+v want=%s", got, tc.wantClass)
			}
		})
	}

	// 模型与规则出现分歧时，显式标出分歧且不覆盖规则结论；外发文本不含真实域名/IP
	stub := &stubTrendModel{reply: `{"possible_causes":["服务发生严重过载故障"],"missing_evidence":["无"],"checks":["观察"]}`}
	in := TrendEvalInput{WindowMinutes: 60, Granularity: "raw", SiteAlias: "site_1", Samples: 60, CoverageRatio: 0.95, QPSMean: 250, P95MaxMS: &p20, ErrorRatio: 0, HostCPUMean: &cpu90}
	got := EvaluateTrendFacts(t.Context(), in, stub)
	if got.RuleClassification != "healthy_high_throughput" || got.ModelStatus != "success" || got.Divergence == "" {
		t.Fatalf("expected rule preserved with divergence notice, got %+v", got)
	}
	if stub.calls != 1 || strings.Contains(stub.lastReq.User, "example.com") || strings.Contains(stub.lastReq.User, "127.0.0.1") {
		t.Fatalf("outbound model payload leaked raw identifiers: %s", stub.lastReq.User)
	}

	// 模型输出含写操作时必须判为 invalid
	mutStub := &stubTrendModel{reply: `{"possible_causes":["请执行 config apply 修复"],"missing_evidence":["无"],"checks":["观察"]}`}
	gotMut := EvaluateTrendFacts(t.Context(), in, mutStub)
	if gotMut.ModelStatus != "invalid" {
		t.Fatalf("mutating model output should be invalid, got %+v", gotMut)
	}

	// 验证 migrateV13 建表成功
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.Exec(`INSERT INTO agent_report(report_id,request_hash,created_at,since_at,until_at,granularity,status,summary_json) VALUES('r1','h1',?,?,?,'1m','ready','{}')`,
		time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("agent_report table missing: %v", err)
	}
}
