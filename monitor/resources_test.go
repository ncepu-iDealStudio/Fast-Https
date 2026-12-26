package main

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestCPUAndGCWindows(t *testing.T) {
	at := time.Unix(1700000000, 0)
	a := ProcessSample{Identity: "1:1", State: "alive", SampledAt: at, cpuSeconds: ptr(1.0)}
	b := ProcessSample{Identity: a.Identity, State: "alive", SampledAt: at.Add(2 * time.Second), cpuSeconds: ptr(4.0)}
	if got := processCores(a, b, time.Second); got == nil || *got != 1.5 {
		t.Fatalf("CPU cores %v", got)
	}
	for _, bad := range []ProcessSample{{}, {Identity: "1:2", SampledAt: at, cpuSeconds: ptr(1.)}, {Identity: a.Identity, SampledAt: at, cpuSeconds: ptr(5.)}, {Identity: a.Identity, SampledAt: at.Add(-time.Minute), cpuSeconds: ptr(1.)}} {
		if processCores(bad, b, time.Second) != nil {
			t.Error("invalid process baseline accepted")
		}
	}
	if got := busyRatio(cpuTimes{100, 30}, cpuTimes{200, 55}); got == nil || *got != 0.75 {
		t.Fatalf("system CPU %v", got)
	}
	if busyRatio(cpuTimes{100, 30}, cpuTimes{100, 40}) != nil || busyRatio(cpuTimes{100, 30}, cpuTimes{102, 33}) != nil {
		t.Fatal("broken host counters")
	}
	prev := &GoSample{GCCount: ptr(uint64(3)), PauseNS: ptr(uint64(100))}
	next := &GoSample{GCCount: ptr(uint64(5)), PauseNS: ptr(uint64(1000100))}
	if w := gcWindow(prev, next, 2); w == nil || w.CyclesPerSecond != 1 || w.PauseRatio != 0.0005 {
		t.Fatalf("GC window %+v", w)
	}
	if gcWindow(next, prev, 1) != nil || gcWindow(nil, next, 1) != nil || gcWindow(prev, &GoSample{}, 1) != nil {
		t.Fatal("bad GC baseline")
	}
}

func TestResourceVolumes(t *testing.T) {
	read := func(path string) (uint64, *Capacity) {
		switch path {
		case "logs", "same":
			return 1, capacity(100, 5)
		case "state":
			return 2, capacity(200, 100)
		}
		return 0, nil
	}
	if d := sampleVolumes("logs", "same", read); len(d) != 1 || d[0].Role != "logs+state" || d[0].UsedRatio != 0.95 {
		t.Fatalf("same volume %+v", d)
	}
	if d := sampleVolumes("logs", "state", read); len(d) != 2 || d[1].UsedRatio != 0.5 {
		t.Fatal(d)
	}
	if d := sampleVolumes("missing", "state", read); len(d) != 1 || d[0].Role != "state" {
		t.Fatal(d)
	}
	if capacity(0, 0) != nil || capacity(1, 2) != nil {
		t.Fatal("invalid capacity")
	}
}

func TestNativeResources(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip()
	}
	p, err := observeProcess(os.Getpid())
	if err != nil || p.cpuSeconds == nil {
		t.Fatalf("process %+v %v", p, err)
	}
	cpu, mem := readSystem()
	dir := t.TempDir()
	_, disk := readVolume(dir)
	if cpu.Total == 0 || mem == nil || disk == nil {
		t.Fatalf("missing resource cpu=%+v memory=%+v disk=%+v", cpu, mem, disk)
	}
	t.Logf("cpu=%+v memory=%+v disk=%+v", cpu, mem, disk)
}
