package main

import (
	"encoding/json"
	"flag"
	"os"
	"testing"
	"time"

	"fast-https/agent/model"
)

// 只有显式传入测试参数才允许读取模型环境变量。常规回归仅复核人工标签。
var liveAnalysis = flag.Bool("analysis-live", false, "使用已配置的模型回放脱敏的固定案例")

func TestAnalysisLabeledReplay(t *testing.T) {
	var provider model.Provider
	if *liveAnalysis {
		url, name := os.Getenv("FASTHTTPS_AGENT_MODEL_URL"), os.Getenv("FASTHTTPS_AGENT_MODEL")
		if url == "" || name == "" {
			t.Fatal("model endpoint and model name required")
		}
		provider = model.FromEnv(url, name, "", "", os.Getenv("FASTHTTPS_AGENT_MODEL_KEY"))
	}
	// 在请求前固定期望分类与首选假设，标签不进入请求。使用重建的事件，不依赖现场日志。
	cases := []struct {
		name, kind, intent, collection, process, probe, snapshot, class, first string
	}{
		{"management", "unreachable", "running", "unreachable", "alive", "healthy", "", "management_unavailable", "management_path"},
		{"hang", "unreachable", "running", "unreachable", "alive", "failed", "", "hang_suspected", "resource_pressure"},
		{"probe", "unreachable", "running", "unreachable", "alive", "invalid", "", "probe_invalid", "probe_config"},
		{"unknown", "unreachable", "unknown", "unreachable", "absent", "", "", "unavailable_unknown", "undetermined"},
		{"missing", "unreachable", "running", "unreachable", "absent", "failed", "", "process_missing", "process_exit"},
		{"protocol", "unreachable", "running", "bad_json", "alive", "", "", "monitor_fault", "monitor_protocol"},
		{"network", "5xx_ratio", "", "", "", "", `{"runtime":{"upstreams":[{"health":"unhealthy"},{"health":"healthy"}]}}`, "http_5xx_spike", "upstream_network"},
		{"application", "5xx_ratio", "", "", "", "", `{"runtime":{"upstreams":[{"health":"healthy","last_http_status":503}]}}`, "http_5xx_spike", "upstream_http"},
		{"expiry", "certificate_expiring", "", "", "", "", "", "certificate_expiring", "certificate_expiry"},
		{"read", "certificate_read_error", "", "", "", "", "", "certificate_read_error", "certificate_read"},
		{"maintenance", "unreachable", "maintenance", "unreachable", "absent", "failed", "", "planned_stop", ""},
		{"transient", "collect_error", "running", "unreachable", "alive", "healthy", "", "collection_warning", ""},
	}
	var rules, requested, valid, matched, skipped int
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now := time.Date(2026, 12, 1, 1, 2, 3, 0, time.UTC)
			task := openTask{kind: c.kind, context: c.snapshot}
			if c.kind == "5xx_ratio" {
				task.observation = `{"requests":120,"responses_5xx":12}`
			}
			if c.intent != "" {
				task.incidentID = incidentA
				task.eventTime = now.Format(time.RFC3339)
				e := incidentEvidence{IncidentID: incidentA, Intent: ServiceIntent(c.intent), Interval: 1000}
				for i := 2; i >= 0; i-- {
					if c.kind == "collect_error" && i != 0 {
						continue
					}
					e.History = append(e.History, Observation{At: now.Add(-time.Duration(i) * time.Second), Collection: c.collection, Process: c.process, Probe: c.probe, Instance: "fixture"})
				}
				raw, _ := json.Marshal(e)
				task.observation = string(raw)
			}
			d := diagnose(c.kind, "", "", c.snapshot)
			if triage, ok := task.triage(); ok {
				d = triage
			}
			if d.Classification != c.class {
				t.Fatalf("rule=%s want=%s", d.Classification, c.class)
			}
			rules++
			if c.first == "" {
				if choicesFor(c.class) != nil {
					t.Fatal("unexpected model request")
				}
				skipped++
				t.Logf("rule=%s skipped", c.class)
				return
			}
			catalog := choicesFor(c.class)["possible_causes"]
			if catalog[c.first] == "" {
				t.Fatal("unknown label")
			}
			if provider == nil {
				return
			}
			requested++
			out := requestAnalysis(t.Context(), provider, task, d.Classification)
			var summary struct {
				Causes []string `json:"possible_causes"`
			}
			if out.status != "success" || json.Unmarshal([]byte(out.result), &summary) != nil || len(summary.Causes) == 0 {
				t.Fatalf("rule=%s outcome=%s ms=%d", c.class, out.status, out.duration)
			}
			for key, label := range catalog {
				if label == summary.Causes[0] {
					valid++
					if key == c.first {
						matched++
					}
					t.Logf("rule=%s first=%s ms=%d", c.name, key, out.duration)
					if key != c.first {
						t.Logf("rule=%s expected=%s", c.name, c.first)
					}
					return
				}
			}
			t.Fatal("unknown hypothesis")
		})
	}
	t.Logf("rule=%d skip=%d live=%d valid=%d match=%d", rules, skipped, requested, valid, matched)
}
