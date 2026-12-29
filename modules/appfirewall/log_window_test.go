package appfirewall

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fast-https/infra/logging"

	"github.com/guardianwaf/guardianwaf"
)

func TestWAFLogWindowFullAndReclaimsExpiredKeys(t *testing.T) {
	now := time.Unix(100, 0)
	l := &safeLogRateLimiter{clock: func() time.Time { return now }}
	l.reset()
	for i := range logLimiterMaxKeys {
		if ok, _ := l.allow("fixture-" + strconv.Itoa(i)); !ok {
			t.Fatalf("slot %d should be admitted", i)
		}
	}
	if ok, _ := l.allow("new-key"); ok {
		t.Fatal("full window admitted a new key")
	}

	for i := 1; i < logRateLimitPerSec; i++ {
		if ok, _ := l.allow("fixture-0"); !ok {
			t.Fatalf("full map changed the existing key quota at %d", i)
		}
	}
	if ok, _ := l.allow("fixture-0"); ok {
		t.Fatal("existing key exceeded its log quota")
	}
	now = now.Add(time.Second)
	if ok, n := l.allow("fixture-0"); !ok || n != 1 {
		t.Fatalf("next window: got (%t, %d), want (true, 1)", ok, n)
	}
	if ok, _ := l.allow("new-key"); ok {
		t.Fatal("previous-window keys must not be evicted yet")
	}
	now = now.Add(time.Second)
	if ok, _ := l.allow("new-key"); !ok {
		t.Fatal("expired slots should make room for a new key")
	}
	if len(l.buckets) != 2 {
		t.Fatalf("want current key and retained recent key; got %d slots", len(l.buckets))
	}
}

// Directly exercise the logger with a synthetic decision; no WAF payload or traffic.
func TestWAFLogWindowWritesStructuredSuppressionSummary(t *testing.T) {
	now := time.Unix(100, 0)
	l := &safeLogRateLimiter{clock: func() time.Time { return now }}
	l.reset()
	original := logLimiter
	logLimiter = l
	t.Cleanup(func() { logLimiter = original })

	dir := t.TempDir()
	if err := logging.Open(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logging.CloseLogFiles)
	ev := testEvent("GET", "/health?source=synthetic", "")
	result := guardianwaf.Result{}
	const calls = logRateLimitPerSec + 3
	for range calls {
		logWAFEvent(ev, "monitor", "waf_monitor", false, result, nil)
	}
	now = now.Add(time.Second)
	logWAFEvent(ev, "monitor", "waf_monitor", false, result, nil)

	f, err := os.Open(filepath.Join(dir, logging.SafeLogName))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	count := 0
	for scanner.Scan() {
		count++
		var line struct {
			Event      string `json:"event_type"`
			Path       string `json:"path"`
			Blocked    *bool  `json:"blocked"`
			Suppressed *int   `json:"suppressed_prev_sec"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if line.Event != "waf_monitor" || line.Path != "/health" || line.Blocked == nil || *line.Blocked {
			t.Fatalf("unexpected audit record: %s", scanner.Bytes())
		}
		if count == logRateLimitPerSec+1 {
			if line.Suppressed == nil || *line.Suppressed != calls-logRateLimitPerSec {
				t.Fatalf("unexpected rollover record: %s", scanner.Bytes())
			}
			t.Logf("rollover evidence: %s", scanner.Bytes())
		} else if line.Suppressed != nil {
			t.Fatal("same-window record carried a rollover count")
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if count != logRateLimitPerSec+1 {
		t.Fatalf("got %d records; want %d in old window plus one rollover", count, logRateLimitPerSec)
	}
	t.Logf("same-window attempted=%d written=%d; rollover written=1", calls, count-1)
}

func TestWAFLogWindowConcurrentQuota(t *testing.T) {
	l := &safeLogRateLimiter{clock: func() time.Time { return time.Unix(100, 0) }}
	l.reset()
	var wg sync.WaitGroup
	var emitted atomic.Int32
	for range 64 {
		wg.Go(func() {
			if ok, _ := l.allow("same-key"); ok {
				emitted.Add(1)
			}
		})
	}
	wg.Wait()
	if emitted.Load() != logRateLimitPerSec {
		t.Fatalf("emitted=%d; want %d", emitted.Load(), logRateLimitPerSec)
	}
}
