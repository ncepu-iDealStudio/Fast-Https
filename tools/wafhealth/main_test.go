package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	for _, tt := range []struct{ name, input, status, note string }{
		{"monitor", `{"schema_version":"1","waf":{"enabled":true,"mode":"monitor","blocked_total":8,"exclusions_count":1}}`, "observe_only", "monitor_does_not_block"},
		{"enforce", `{"schema_version":"1","waf":{"enabled":true,"mode":"enforce","inspected_total":0},"server":{"version":"synthetic-private"}}`, "enforcing", "no_observed_inspections"},
		{"disabled", `{"schema_version":"1","waf":{"enabled":false,"mode":"disabled"}}`, "disabled", ""},
		{"absent", `{"schema_version":"1"}`, "unknown", "waf_state_missing"},
		{"inconsistent", `{"schema_version":"1","waf":{"enabled":true,"mode":"synthetic-private"}}`, "unknown", "waf_state_inconsistent"},
		{"null", `{"schema_version":"1","waf":{"enabled":null,"mode":"enforce"}}`, "unknown", "waf_state_missing"},
		{"unknown schema", `{"schema_version":"synthetic-private"}`, "", ""},
		{"invalid", `{"schema_version":"1"}{}`, "", ""},
		{"oversize", strings.Repeat(" ", maxSnapshotBytes+1), "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			err := generate(strings.NewReader(tt.input), &out)
			if tt.status == "" {
				if err == nil || out.Len() != 0 || strings.Contains(err.Error(), "synthetic-private") {
					t.Fatalf("wanted safe failure: out=%q err=%v", out.String(), err)
				}
				return
			}
			var r report
			if err != nil || json.Unmarshal(out.Bytes(), &r) != nil || r.Status != tt.status {
				t.Fatalf("got %q / %v; want %s", out.String(), err, tt.status)
			}
			if strings.Contains(out.String(), "synthetic-private") || !strings.Contains(out.String(), tt.note) {
				t.Fatalf("unexpected disclosure or missing note in %q", out.String())
			}
		})
	}
}
