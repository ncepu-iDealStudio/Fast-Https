package cmd

import (
	"errors"
	"fast-https/cmd/internal/procctl"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckRunningInstanceAtRemovesSelfPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fast-https.pid")
	if err := procctl.WritePid(path); err != nil {
		t.Fatal(err)
	}

	if err := checkRunningInstanceAt(path); err != nil {
		t.Fatalf("stale PID pointing to the current process blocked startup: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale PID file to be removed, stat error: %v", err)
	}
}

func TestCheckRunningInstanceAtRejectsOtherLivePID(t *testing.T) {
	pid := os.Getppid()
	if pid == os.Getpid() || !procctl.Running(pid) {
		t.Skip("no other accessible live process")
	}
	path := filepath.Join(t.TempDir(), "fast-https.pid")
	if err := procctl.WritePidTo(path, pid); err != nil {
		t.Fatal(err)
	}

	if err := checkRunningInstanceAt(path); err == nil {
		t.Fatal("another live process must still block duplicate startup")
	}
	if got, err := procctl.ReadPid(path); err != nil || got != pid {
		t.Fatalf("another process's PID file was changed: pid=%d err=%v", got, err)
	}
}

func TestRemoveOwnedPIDFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fast-https.pid")
	pid := os.Getpid()
	if err := procctl.WritePidTo(path, pid); err != nil {
		t.Fatal(err)
	}
	if err := removeOwnedPIDFile(path, pid+1); err != nil {
		t.Fatal(err)
	}
	if got, err := procctl.ReadPid(path); err != nil || got != pid {
		t.Fatalf("PID file belonging to another process was changed: pid=%d err=%v", got, err)
	}
	if err := removeOwnedPIDFile(path, pid); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected owned PID file to be removed, stat error: %v", err)
	}
	if err := removeOwnedPIDFile(path, pid); err != nil {
		t.Fatalf("cleanup must be idempotent: %v", err)
	}
}

func TestCheckRunningInstanceAtMissingPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fast-https.pid")
	if err := checkRunningInstanceAt(path); err != nil {
		t.Fatalf("missing PID file must allow startup: %v", err)
	}
}
