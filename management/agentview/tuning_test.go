package agentview

import (
	"encoding/json"
	"testing"
)

func TestDiskTrialStrictRecovery(t *testing.T) {
	var s SystemMetrics
	if err := json.Unmarshal([]byte(`{"disks":[{"role":"state","total_bytes":1073741824,"available_bytes":100},{"role":"logs","total_bytes":10000000000,"available_bytes":200}]}`), &s); err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]int64{"state": (512 << 20) + 1, "logs": 1500000001} {
		p := diskTrial(&s, role)
		if p == nil || p.Proposed != want || p.Scope != role {
			t.Fatalf("expected strictly above recovery thresholds: %+v", p)
		}
	}
	if diskTrial(&s, "unknown") != nil {
		t.Fatal("unrecognized role")
	}
}
