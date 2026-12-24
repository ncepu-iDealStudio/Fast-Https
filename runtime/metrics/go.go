package metrics

import (
	"runtime"
	"runtime/debug"
	rm "runtime/metrics"
)

type GoSnapshot struct {
	Goroutines     int    `json:"goroutines"`
	HeapInUseBytes uint64 `json:"heap_inuse_bytes"`
	GCCount        int64  `json:"gc_cycles_total"`
	PauseNS        int64  `json:"gc_pause_ns_total"`
}

// HeapInuse = 堆对象 + 已分配给对象但尚未使用的空间。避免为监控调用 ReadMemStats 暂停业务。
func goSnapshot() GoSnapshot {
	s := []rm.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/heap/unused:bytes"}}
	rm.Read(s)
	var gc debug.GCStats
	debug.ReadGCStats(&gc)
	return GoSnapshot{runtime.NumGoroutine(), s[0].Value.Uint64() + s[1].Value.Uint64(), gc.NumGC, gc.PauseTotal.Nanoseconds()}
}
