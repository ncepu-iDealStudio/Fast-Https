//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// 只终止隔离目录中的 Server，确认真实 HTTP 恢复和主动停机语义。
func TestWindowsWatchdogE2E(t *testing.T) {
	if os.Getenv("FASTHTTPS_E2E_RUNTIME") != "1" {
		t.Skip("set FASTHTTPS_E2E_RUNTIME=1 to test Windows crash recovery")
	}
	if runtimeBusy() {
		t.Fatal("runtime port is busy")
	}
	repo, err := findRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	for _, dir := range []string{"config/cert", "config/conf.d", "httpdoc/root", "logs"} {
		if err := os.MkdirAll(filepath.Join(work, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyFile(filepath.Join(repo, "config", "mime.json"), filepath.Join(work, "config", "mime.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "httpdoc/root/index.html"), []byte("watchdog"), 0644); err != nil {
		t.Fatal(err)
	}
	port := reserveTCPPort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	writeRuntimeSite(t, work, port)
	bin := filepath.Join(work, "watchdog-test.exe")
	build := exec.Command("go", "build", "-o", bin, "fast-https.go")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	t.Setenv("FASTHTTPS_FOREGROUND", "")
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("FASTHTTPS_DAEMON", "")
	pidPath := filepath.Join(work, "fast-https.pid")
	logPath := filepath.Join(work, "logs/daemon.log")
	t.Cleanup(func() {
		if t.Failed() {
			data, _ := os.ReadFile(logPath)
			t.Logf("daemon log: %s", data)
		}
		if err := runStop(bin, work); err != nil {
			t.Error(err)
		}
	})
	check := func() int {
		t.Helper()
		if err := waitPortState(addr, true, 8*time.Second); err != nil {
			t.Fatal(err)
		}
		client := http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://" + addr + "/")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || string(body) != "watchdog" {
			t.Fatalf("HTTP recovery: %d %q %v", resp.StatusCode, body, err)
		}
		data, err := os.ReadFile(pidPath)
		var record struct{ PID int }
		if err != nil || json.Unmarshal(data, &record) != nil || record.PID <= 0 || getRuntimeSnapshot(t).Server.PID != record.PID {
			t.Fatalf("PID mismatch: %s, %v", data, err)
		}
		return record.PID
	}
	start := func() int {
		t.Helper()
		c := exec.Command(bin, "start")
		c.Dir = work
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("start: %v %s", err, out)
		}
		pid := check()
		if !bytes.Contains(out, []byte(fmt.Sprintf("pid %d,", pid))) {
			t.Fatalf("wrong server PID: %s", out)
		}
		return pid
	}
	crash := func(pid int) {
		t.Helper()
		p, err := os.FindProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Release()
		if err := p.Kill(); err != nil {
			t.Fatal(err)
		}
		if err := waitPortState(addr, false, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	assertDown := func() {
		t.Helper()
		time.Sleep(2600 * time.Millisecond)
		if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
			t.Fatalf("PID not cleaned up: %v", err)
		}
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			c.Close()
			t.Fatal("unexpected restart")
		}
	}
	stopped := func() {
		t.Helper()
		if err := runStop(bin, work); err != nil {
			t.Fatal(err)
		}
		assertDown()
	}
	waitLog := func(marker string) {
		t.Helper()
		for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
			data, _ := os.ReadFile(logPath)
			if bytes.Contains(data, []byte(marker)) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("missing daemon log marker %q", marker)
	}
	first := start()
	begin := time.Now()
	crash(first)
	second := check()
	if second == first {
		t.Fatal("server PID did not change")
	}
	t.Logf("HTTP recovered %d -> %d in %s", first, second, time.Since(begin))
	stopped()
	crash(start())
	waitLog("watchdog: restarting")
	duplicate := exec.Command(bin, "start")
	duplicate.Dir = work
	if err := duplicate.Run(); err == nil {
		t.Fatal("second supervisor started during restart delay")
	}
	stopped() // 重启等待期间仍能取消。
	pid := start()
	for i := 0; i < 3; i++ {
		crash(pid)
		pid = check()
	}
	crash(pid)
	waitLog("restart limit reached")
	assertDown()
	pid = start()
	if err := os.WriteFile(filepath.Join(work, "config/fast-https.json"), []byte("{"), 0644); err != nil {
		t.Fatal(err)
	}
	crash(pid)
	waitLog("failed before ready")
	writeRuntimeSite(t, work, port)
	assertDown()
}
