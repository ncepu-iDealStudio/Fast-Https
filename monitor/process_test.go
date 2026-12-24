//go:build windows || linux

package main

import (
	"fmt"
	"os"
	"testing"
)

func TestProcessAliveRuntimeDown(t *testing.T) {
	h := newHarness(t)
	pid := os.Getpid()
	if err := os.WriteFile(h.runner.cfg.PidFile, []byte(fmt.Sprintf(`{"pid":%d}`, pid)), 0600); err != nil {
		t.Fatal(err)
	}
	srv := snapshotServer(t, func() string { return snapshotBody(pid, "start", 0) })
	h.pointAt(srv.URL)
	obs, _ := h.observe()
	p := obs.Process
	if p.MemoryBytes == nil || *p.MemoryBytes == 0 || p.Identity == "" || p.Source == "" || p.State != "alive" {
		t.Fatalf("no verified memory %+v", p)
	}
	srv.Close()
	obs, _ = h.observe()
	if obs.Kind == CollectOK || obs.Process.MemoryBytes == nil || obs.Process.Identity != p.Identity {
		t.Fatalf("lost independent process sample %+v", obs.Process)
	}
	h.runner.confirmedIdentity = "previous-process"
	obs, _ = h.observe()
	if obs.Process.MemoryBytes != nil || obs.Process.State != "unknown" {
		t.Fatalf("reused PID: %+v", obs.Process)
	}
}

func TestProcessIdentityMismatch(t *testing.T) {
	h := newHarness(t)
	pid := os.Getpid()
	if err := os.WriteFile(h.runner.cfg.PidFile, []byte(fmt.Sprintf(`{"pid":%d}`, pid)), 0600); err != nil {
		t.Fatal(err)
	}
	h.pointAt(snapshotServer(t, func() string { return snapshotBody(pid+1, "start", 0) }).URL)
	obs, _ := h.observe()
	if obs.Process.MemoryBytes != nil || obs.Process.State != "unknown" {
		t.Fatalf("wrong PID: %+v", obs.Process)
	}
}

func TestMemoryUnavailable(t *testing.T) {
	if _, err := observeProcess(-1); err == nil {
		t.Fatal("invalid PID accepted")
	}
	h := newHarness(t)
	h.pointAt(snapshotServer(t, func() string { return snapshotBody(os.Getpid(), "start", 0) }).URL)
	obs, _ := h.observe()
	if obs.Process.State != "absent" || obs.Process.MemoryBytes != nil {
		t.Fatalf("missing pid: %+v", obs.Process)
	}
}
