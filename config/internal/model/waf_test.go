package model

import (
	"math"
	"strings"
	"testing"
)

func TestNormalizeWAFDetector(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"sql", "sqli", true},
		{"SQL", "sqli", true},
		{"sqli", "sqli", true},
		{"xss", "xss", true},
		{"ssti", "ssti", true},
		{"nosqli", "nosqli", true},
		{"smuggling", "smuggling", true},
		{"openredirect", "openredirect", true},
		{"graphql", "graphql", true},
		{"crlf", "crlf", true},
		{"ldapi", "ldapi", true},
		{"unknown", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeWAFDetector(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("NormalizeWAFDetector(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestValidateWAF(t *testing.T) {
	if err := ValidateWAF(nil); err != nil {
		t.Fatalf("nil waf should be valid: %v", err)
	}
	valid := &WAFConfig{
		Mode:           "enforce",
		BlockThreshold: 60,
		LogThreshold:   25,
		Detectors:      []string{"sql", "xss", "ssti", "crlf"},
		Multipliers:    map[string]float64{"sqli": 1.5, "xss": 0.8},
		Exclusions: []WAFExclusion{
			{Path: "/api/webhook", Detectors: []string{"sqli"}, Reason: "signed webhook payload"},
		},
	}
	if err := ValidateWAF(valid); err != nil {
		t.Fatalf("valid waf config rejected: %v", err)
	}

	invalids := []struct {
		name string
		cfg  *WAFConfig
		sub  string
	}{
		{"bad mode", &WAFConfig{Mode: "block"}, "waf.mode"},
		{"log >= block", &WAFConfig{BlockThreshold: 40, LogThreshold: 40}, "less than"},
		{"log >= default block", &WAFConfig{LogThreshold: 50}, "less than"},
		{"block too high", &WAFConfig{BlockThreshold: 2000}, "block_threshold"},
		{"unknown detector", &WAFConfig{Detectors: []string{"magic"}}, "unknown detector"},
		{"zero multiplier", &WAFConfig{Multipliers: map[string]float64{"sqli": 0}}, "multipliers"},
		{"NaN multiplier", &WAFConfig{Multipliers: map[string]float64{"sqli": math.NaN()}}, "multipliers"},
		{"too large multiplier", &WAFConfig{Multipliers: map[string]float64{"sqli": 6.0}}, "multipliers"},
		{"exclusion no slash", &WAFConfig{Exclusions: []WAFExclusion{{Path: "api", Detectors: []string{"sqli"}}}}, "must start with '/'"},
		{"exclusion empty detectors", &WAFConfig{Exclusions: []WAFExclusion{{Path: "/api"}}}, "must be non-empty"},
		{"exclusion unknown detector", &WAFConfig{Exclusions: []WAFExclusion{{Path: "/api", Detectors: []string{"nope"}}}}, "unknown detector"},
		{"global root bypass forbidden", &WAFConfig{Exclusions: []WAFExclusion{{Path: "/", Detectors: WAFDetectorNames()}}}, "forbidden"},
		{"double-slash root bypass forbidden", &WAFConfig{Exclusions: []WAFExclusion{{Path: "//", Detectors: WAFDetectorNames()}}}, "forbidden"},
		{"dot segment rejected", &WAFConfig{Exclusions: []WAFExclusion{{Path: "/api/../admin", Detectors: []string{"sqli"}}}}, "dot segments"},
		{"dot root rejected", &WAFConfig{Exclusions: []WAFExclusion{{Path: "/.", Detectors: []string{"sqli"}}}}, "dot segments"},
		{"query in exclusion rejected", &WAFConfig{Exclusions: []WAFExclusion{{Path: "/api/webhook?ok=1", Detectors: []string{"sqli"}}}}, "must not contain"},
		{"backslash in exclusion rejected", &WAFConfig{Exclusions: []WAFExclusion{{Path: `/api\webhook`, Detectors: []string{"sqli"}}}}, "must not contain"},
		{"control char in exclusion rejected", &WAFConfig{Exclusions: []WAFExclusion{{Path: "/api\nwebhook", Detectors: []string{"sqli"}}}}, "control characters"},
	}
	for _, tc := range invalids {
		err := ValidateWAF(tc.cfg)
		if err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.sub) {
			t.Errorf("%s: error = %q, want substring %q", tc.name, err.Error(), tc.sub)
		}
	}
}
