package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentMetricsHistoryQuery(t *testing.T) {
	dir := t.TempDir()
	query := func(flags ...string) (string, int) {
		out, _, code := runCLI(t, append([]string{"agent", "metrics", "history", "--json", "--state-dir", dir}, flags...)...)
		return out, code
	}
	if out, code := query("--since", "2026-01-01T00:00:00Z"); code != 0 || !strings.Contains(out, "samples") {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "metrics.db")); !os.IsNotExist(err) {
		t.Fatal("read created database")
	}
	for _, flags := range [][]string{{"--since", "bad"}, {"--limit", "0"}, {"--limit", "1001"}, {"--since", "2026-01-02T00:00:00Z", "--until", "2026-01-01T00:00:00Z"}} {
		if out, code := query(flags...); code != 2 {
			t.Fatalf("%v exit=%d %s", flags, code, out)
		}
	}
}
