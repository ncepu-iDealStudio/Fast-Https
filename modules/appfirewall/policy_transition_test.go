package appfirewall

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"testing"

	"fast-https/config"
	"fast-https/runtime/listener"
)

// This is an in-process snapshot transition contract. It does not update
// an active config file or simulate negotiated HTTP on the wire.
func TestPolicyTransitionRetainsLastValidMode(t *testing.T) {
	t.Cleanup(ShutdownWAF)
	rules := []string{"xss", "cmdi"}
	loc := &listener.ListenCfg{AppFireWall: rules}
	path := "/metadata"
	const normal = "Quarterly meeting"
	const dataBlock = `<script type="application/json">{}</script>`
	var stageHashes = make(map[string][32]byte)
	for _, step := range []struct {
		label string
		mode  string
		want  string
	}{
		{"A", "monitor", "monitor"},
		{"B", "enforce", "enforce"},
		{"invalid", "bad-mode", "enforce"},
		{"restore-A", "monitor", "monitor"},
	} {
		policy := cfgWith(rules, &config.WAFConfig{Mode: step.mode, BlockThreshold: 50, LogThreshold: 25})
		before := current.Load()
		serialized, err := json.Marshal(policy)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(serialized)
		stageHashes[step.label] = digest
		err = BuildWAF(policy)
		if step.label == "invalid" {
			if err == nil || current.Load() != before {
				t.Fatal("invalid update must keep the very same last valid snapshot")
			}
		} else if err != nil || current.Load() == before {
			t.Fatalf("stage=%s did not publish a new snapshot: %v", step.label, err)
		}
		snap, _ := Snapshot()
		if snap.Mode != step.want || !snap.Enabled || snap.BlockThreshold != 50 {
			t.Fatalf("stage=%s unexpected control state: %+v", step.label, snap)
		}
		for _, h2 := range []bool{false, true} {
			for _, in := range []struct {
				body string
				mime string
				want bool
			}{
				{normal, "text/plain", true},
				{dataBlock, "text/html", step.want == "monitor"},
			} {
				ev := testEvent("POST", path, in.body)
				ev.RR.Req.H2 = h2
				ev.RR.Req.Headers["Content-Type"] = in.mime
				got := Allowed(loc, ev)
				if got != in.want || ev.RR.Req.Body.String() != in.body {
					t.Fatalf("stage=%s h2=%v mime=%s allow=%v expected=%v or body changed", step.label, h2, in.mime, got, in.want)
				}
				t.Logf("phase=%s pid=%d config_sha256=%x requested=%s actual=%s h2_metadata=%v mime=%s allowed=%v", step.label, os.Getpid(), digest, step.mode, snap.Mode, h2, in.mime, got)
			}
		}
	}
	if stageHashes["A"] == stageHashes["B"] || stageHashes["A"] != stageHashes["restore-A"] {
		t.Fatal("fixture A and B must be distinct and A byte-identically restored")
	}
}
