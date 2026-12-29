package appfirewall

import (
	"fast-https/config"
	"testing"
)

func TestAllLocationPolicyIDs(t *testing.T) {
	names := config.WAFDetectorNames()
	// Exhaustive for the current catalog; review this bound on expansion.
	if len(names) > 16 {
		t.Fatal("review exhaustive test bound")
	}
	seen := make(map[policyID]bool)
	for m := 0; m < 1<<len(names); m++ {
		var rules []string
		for i, n := range names {
			if m&(1<<i) != 0 {
				rules = append(rules, n)
			}
		}
		id := locationPolicyID(rules)
		if seen[id] {
			t.Fatal("collision", m)
		}
		seen[id] = true
		if len(rules) > 0 && locationPolicyID(append(rules, rules[0])) != id {
			t.Fatal("duplicate changed set")
		}
	}
	if locationPolicyID([]string{"sql", "XSS"}) != locationPolicyID([]string{"xss", "sqli"}) {
		t.Fatal("order or alias")
	}
}
func BenchmarkLocationPolicyID(b *testing.B) {
	names := config.WAFDetectorNames()
	b.ReportAllocs()
	for b.Loop() {
		_ = locationPolicyID(names)
	}
}
