package appfirewall

import (
	"strconv"
	"testing"
	"time"
)

func TestSeparateLogPressure(t *testing.T) {
	l := &safeLogRateLimiter{clock: func() time.Time { return time.Unix(100, 0) }}
	l.reset()
	for i := range logLimiterMaxKeys {
		l.allow(strconv.Itoa(i))
	}
	for range logRateLimitPerSec {
		l.allow("0")
	}
	l.allow("new")
	if l.quota.Load() != 1 || l.capacity.Load() != 1 {
		t.Fatal("counters must be independent")
	}
	l.reset()
	if l.quota.Load() != 0 || l.capacity.Load() != 0 {
		t.Fatal("reset")
	}
}
