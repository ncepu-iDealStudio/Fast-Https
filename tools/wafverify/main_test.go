package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWAFVerifyRunSmoke(t *testing.T) {
	out := t.TempDir()
	if err := run(out, true); err != nil {
		t.Fatalf("wafverify run failed: %v", err)
	}
	for _, rel := range []string{
		"environment/env.json",
		"results/matrix.csv",
		"results/matrix.json",
		"results/summary.json",
		"logs/safe.log",
		"logs/backend_received.jsonl",
		"manifest.json",
	} {
		if _, err := os.Stat(filepath.Join(out, rel)); err != nil {
			t.Fatalf("expected artifact %s missing: %v", rel, err)
		}
	}
}
