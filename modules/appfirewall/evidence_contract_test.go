package appfirewall

import (
	"testing"

	"fast-https/config"
	"fast-https/runtime/listener"
)

// This test supplies only a normal business document. It proves selection
// and a non-blocking control, not positive detector effectiveness.
func TestDetectorEvidenceContract(t *testing.T) {
	for _, detector := range config.WAFDetectorNames() {
		t.Run(detector, func(t *testing.T) {
			rules := []string{detector}
			loc := &listener.ListenCfg{AppFireWall: rules}
			for _, mode := range []string{"disabled", "monitor", "enforce"} {
				t.Run(mode, func(t *testing.T) {
					t.Cleanup(ShutdownWAF)
					if err := BuildWAF(cfgWith(rules, &config.WAFConfig{Mode: mode})); err != nil {
						t.Fatal(err)
					}
					ev := testEvent("POST", "/notes", "Quarterly meeting")
					ev.RR.Req.Headers["Content-Type"] = "text/plain"
					st := current.Load()
					if mode == "disabled" {
						if st != nil || !Allowed(loc, ev) {
							t.Fatal("disabled mode must not inspect or block")
						}
						return
					}
					if st == nil || st.mode != mode || st.globalEngine != nil ||
						len(st.activeDetectors) != 1 || st.activeDetectors[0] != detector {
						t.Fatalf("incorrect single-location policy for %s", detector)
					}
					engine := st.engineFor(loc)
					if engine == nil {
						t.Fatalf("no engine for %s", detector)
					}
					result := engine.Check(toHTTPRequest(ev))
					if result.TotalScore != 0 || result.Blocked || len(result.Findings) != 0 || !Allowed(loc, ev) {
						t.Fatalf("benign document must be allowed, score=%d findings=%d", result.TotalScore, len(result.Findings))
					}
				})
			}
		})
	}
}
