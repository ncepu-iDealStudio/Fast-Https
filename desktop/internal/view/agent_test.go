package view

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAgentInstancePaths(t *testing.T) {
	dir := t.TempDir()
	if localDir(dir, "../other") || localDir(dir, filepath.Dir(dir)) || !localDir(dir, "state/agent") {
		t.Fatal("directory isolation")
	}
	if err := os.WriteFile(filepath.Join(dir, "blocked"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if writableDir(filepath.Join(dir, "blocked", "agent")) == nil {
		t.Fatal("file as parent")
	}
}

func TestWorkerOwnership(t *testing.T) {
	exe, _ := os.Executable()
	stamp, err := processStamp(os.Getpid(), exe)
	if err != nil || stamp == "" {
		t.Fatal(stamp, err)
	}
	owner := workerOwner{PID: os.Getpid(), Stamp: stamp, Token: "0123456789abcdef0123456789abcdef", Path: exe}
	if !owner.matches(exe) {
		t.Fatal("live owner not recognized")
	}
	if owner.matches(exe + "other") {
		t.Fatal("other path")
	}
	owner.Stamp += "0"
	if owner.matches(exe) {
		t.Fatal("pid reused")
	}
}
func TestMonitorFreshness(t *testing.T) {
	now := time.Now()
	if recent(now.Add(-time.Minute), now, 5*time.Second) || recent(now.Add(time.Minute), now, 5*time.Second) || !recent(now, now, 5*time.Second) {
		t.Fatal("freshness")
	}
}
func TestNoAgentWithoutBinaries(t *testing.T) {
	dir := t.TempDir()
	s := InspectAgent(dir)
	if s.Agent != "missing" || s.Monitor != "missing" || s.Ready {
		t.Fatal(s)
	}
	if _, err := ManageAgent(dir, "enable", 5, true, ""); err == nil {
		t.Fatal("enabled without binaries")
	}
}
