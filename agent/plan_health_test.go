package main

import "testing"

func TestDrainStepHealthCases(t *testing.T) {
	cases := []struct {
		name string
		ctx  string
		want string
	}{
		{"all healthy", `{"runtime":{"upstream":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"healthy"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"healthy"}]}}}`, ""},
		{"one unhealthy", `{"runtime":{"upstream":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unhealthy"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"healthy"}]}}}`, "upstream drain 10.0.0.1:8080"},
		{"all unhealthy", `{"runtime":{"upstream":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unhealthy"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"unhealthy"}]}}}`, ""},
		{"recovered", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"healthy","healthy":false},{"location_ids":[1],"address":"10.0.0.2:8080","health":"healthy"}]}}`, ""},
		{"no samples", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unknown"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"healthy"}]}}`, ""},
		{"already drained", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unhealthy","drained":true},{"location_ids":[1],"address":"10.0.0.2:8080","health":"healthy"}]}}`, ""},
		{"only one", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unhealthy"}]}}`, ""},
		{"one healthy among several", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unhealthy"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"unknown"},{"location_ids":[1],"address":"10.0.0.3:8080","health":"healthy"}]}}`, "upstream drain 10.0.0.1:8080"},
		{"legacy false is unknown", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","healthy":false},{"location_ids":[1],"address":"10.0.0.2:8080","healthy":true}]}}`, ""},
		{"legacy true only", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","healthy":true},{"location_ids":[1],"address":"10.0.0.2:8080","healthy":true}]}}`, ""},
		{"missing health fields", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080"},{"location_ids":[1],"address":"10.0.0.2:8080"}]}}`, ""},
		{"illegal health", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"bad"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"healthy"}]}}`, ""},
		{"unknown among peers", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unhealthy"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"unknown"}]}}`, ""},
		{"all unknown", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:8080","health":"unknown"},{"location_ids":[1],"address":"10.0.0.2:8080","health":"unknown"}]}}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := drainStep("http_5xx_spike", tc.ctx)
			text := ""
			if len(got) == 1 {
				text = got[0]
			} else if len(got) > 1 {
				t.Fatalf("steps = %v", got)
			}
			if text != tc.want {
				t.Fatalf("step = %q, want %q", text, tc.want)
			}
		})
	}
}

func TestDrainStepRequiresBackupInEveryLocation(t *testing.T) {
	for _, tc := range []struct {
		name, rows string
		want       bool
	}{
		{"legacy snapshot", `{"address":"a","health":"unhealthy"},{"address":"b","health":"healthy"}`, false},
		{"unrelated healthy", `{"address":"a","health":"unhealthy","location_ids":[1,2]},{"address":"b","health":"healthy","location_ids":[1,3]}`, false},
		{"drained backup", `{"address":"a","health":"unhealthy","location_ids":[1,2]},{"address":"b","health":"healthy","location_ids":[1]},{"address":"c","health":"healthy","location_ids":[2],"drained":true}`, false},
		{"different backups", `{"address":"a","health":"unhealthy","location_ids":[1,2]},{"address":"b","health":"healthy","location_ids":[1]},{"address":"c","health":"healthy","location_ids":[2]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := drainStep("http_5xx_spike", `{"runtime":{"upstream":{"upstreams":[`+tc.rows+`]}}}`)
			if (len(got) != 0) != tc.want {
				t.Fatalf("steps = %v, want drain = %v", got, tc.want)
			}
		})
	}
}

func TestPlanHashChangesWithExecutionFields(t *testing.T) {
	steps := []string{"upstream drain 10.0.0.1:8080"}
	base := hashPlan("e1", "low", planVerifyText, planOnFailureText, steps)
	if hashPlan("e1", "low", planVerifyText, planOnFailureText, steps) != base {
		t.Fatal("same plan produced two hashes")
	}
	if hashPlan("e1", "high", planVerifyText, planOnFailureText, steps) == base {
		t.Fatal("risk change did not change the hash")
	}
	if hashPlan("e1", "low", "other", planOnFailureText, steps) == base {
		t.Fatal("verify change did not change the hash")
	}
	if hashPlan("e1", "low", planVerifyText, "stop", steps) == base {
		t.Fatal("failure strategy change did not change the hash")
	}
}
