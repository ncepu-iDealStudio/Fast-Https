package appfirewall

import (
	"strconv"
	"testing"
)

// In-memory bookkeeping benchmark; no HTTP requests, detectors, or disk writes.
func BenchmarkWAFLogBookkeeping(b *testing.B) {
	for _, tc := range []struct {
		name  string
		slots int
	}{
		{"single", 1},
		{"full", logLimiterMaxKeys},
	} {
		b.Run(tc.name, func(b *testing.B) {
			logLimiter.reset()
			b.Cleanup(logLimiter.reset)
			for i := range tc.slots {
				logLimiter.allow("synthetic-" + strconv.Itoa(i))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				logLimiter.allow("synthetic-0")
			}
		})
	}
}
