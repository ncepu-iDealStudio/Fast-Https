//go:build windows

package servicecmd

import (
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestRestartHistoryRollingLimit(t *testing.T) {
	var history restartHistory
	now := time.Now()
	for _, tc := range []struct {
		after int
		want  bool
	}{{0, true}, {15, true}, {30, true}, {59, false}, {60, true}, {61, false}, {75, true}, {150, true}} {
		if history.allow(now.Add(time.Duration(tc.after)*time.Second)) != tc.want {
			t.Fatalf("unexpected restart decision at %d seconds", tc.after)
		}
	}
}

func TestWatchdogStopIsScopedAndPreventsStart(t *testing.T) {
	t.Chdir(t.TempDir())
	name, err := stopEventName()
	if err != nil {
		t.Fatal(err)
	}
	stop, err := newEvent(name)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(stop)
	if _, err := newEvent(name); !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		t.Fatalf("duplicate supervisor: %v", err)
	}
	t.Run("other directory", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if handled, err := StopSupervised(); err != nil || handled {
			t.Fatalf("unrelated directory stopped server: %v, %v", handled, err)
		}
	})
	if err := windows.SetEvent(stop); err != nil {
		t.Fatal(err)
	}
	if retry, err := restartHistory(nil).watchServer(stop, 0, func(windows.Handle) (*os.Process, error) {
		t.Fatal("started after stop")
		return nil, nil
	}); retry || err != nil {
		t.Fatalf("retry=%v, err=%v", retry, err)
	}
}
