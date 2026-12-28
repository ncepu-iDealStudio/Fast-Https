package metrics

import (
	"sync/atomic"
	"time"
)

// 固定桶上界：1ms、5ms、10ms、25ms、50ms、100ms、250ms、500ms、1s、5s，另加 +Inf。
// 计数是累积的：桶 le=N 表示耗时 ≤ N 的请求数。
var durationBounds = [...]time.Duration{
	time.Millisecond,
	5 * time.Millisecond,
	10 * time.Millisecond,
	25 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
	time.Second,
	5 * time.Second,
}

const durationInfIndex = len(durationBounds)

var (
	durationCount   atomic.Uint64
	durationBuckets [durationInfIndex + 1]atomic.Uint64
)

// DurationHistogram 是 /runtime 的 request_duration 对象，单位毫秒。
type DurationHistogram struct {
	Unit    string           `json:"unit"`
	Count   uint64           `json:"count"`
	Buckets []DurationBucket `json:"buckets"`
}

// DurationBucket 是一个累积桶。Le 为毫秒数（JSON number）或 "+Inf"。
type DurationBucket struct {
	Le    any    `json:"le"`
	Count uint64 `json:"count"`
}

// durationBucketIndex 返回耗时 d 命中的唯一互斥桶下标（热路径仅需 1 次原子加）。
func durationBucketIndex(d time.Duration) int {
	for i, bound := range durationBounds {
		if d <= bound {
			return i
		}
	}
	return durationInfIndex
}

// ObserveDuration 把一次 EventHandler 耗时打进直方图（互斥桶单次原子加，快照时求前缀和）。
func ObserveDuration(d time.Duration) {
	if d < 0 {
		d = 0
	}
	durationCount.Add(1)
	durationBuckets[durationBucketIndex(d)].Add(1)
}

// DurationSnapshot 返回当前累积耗时直方图。通过前缀和汇总保证桶计数严格单调不减。
func DurationSnapshot() DurationHistogram {
	h := DurationHistogram{
		Unit:    "ms",
		Buckets: make([]DurationBucket, 0, durationInfIndex+1),
	}
	var cumulative uint64
	for i, bound := range durationBounds {
		cumulative += durationBuckets[i].Load()
		h.Buckets = append(h.Buckets, DurationBucket{
			Le:    float64(bound.Milliseconds()),
			Count: cumulative,
		})
	}
	cumulative += durationBuckets[durationInfIndex].Load()
	h.Buckets = append(h.Buckets, DurationBucket{
		Le:    "+Inf",
		Count: cumulative,
	})
	h.Count = cumulative
	return h
}

func resetDuration() {
	durationCount.Store(0)
	for i := range durationBuckets {
		durationBuckets[i].Store(0)
	}
}
