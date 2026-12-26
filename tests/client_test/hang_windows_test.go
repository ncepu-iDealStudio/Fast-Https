//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// 暂停测试目录中已核对映像路径的 Server，保留 PID 和两个监听端口。
// 不暂停 Monitor、Agent 或守护进程。所有操作只针对临时构建。
func TestWindowsAgentHangE2E(t *testing.T) {
	if os.Getenv("FASTHTTPS_E2E_RUNTIME") != "1" {
		t.Skip("set FASTHTTPS_E2E_RUNTIME=1 for the isolated service hang test")
	}
	if runtimeBusy() {
		t.Fatal("runtime port busy")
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
	if err := copyFile(filepath.Join(repo, "config/mime.json"), filepath.Join(work, "config/mime.json")); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	port := reserveTCPPort(t)
	writeRuntimeSite(t, work, port)
	write("httpdoc/root/fast-https-health.txt", "fast-https-ok")
	write("httpdoc/root/index.html", "real-site")
	write("config/monitor.json", fmt.Sprintf(`{"interval":"1s","timeout":"350ms","service_intent":"running","health_port":%d,"port_probe":false}`, port))
	write("agent.json", fmt.Sprintf(`{"auto_restart_hang":true,"health_port":%d,"fast_https_bin":"./fast-https.exe"}`, port))
	build := exec.Command("go", "build", "-o", work+string(os.PathSeparator), ".", "./agent", "./monitor")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	bin := filepath.Join(work, "fast-https.exe")
	command := func(name string, args ...string) *exec.Cmd {
		c := exec.Command(filepath.Join(work, name+".exe"), args...)
		c.Dir = work
		for _, env := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(env), "FASTHTTPS_") && !strings.HasPrefix(strings.ToUpper(env), "INVOCATION_ID=") {
				c.Env = append(c.Env, env)
			}
		}
		return c
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, path := range []string{"logs/daemon.log", "logs/monitor/latest.json"} {
				data, _ := os.ReadFile(filepath.Join(work, path))
				t.Logf("%s: %s", path, data)
			}
		}
		if err := runStop(bin, work); err != nil {
			t.Error(err)
		}
	})
	if out, err := command("fast-https", "start").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, name := range []string{"monitor", "agent"} {
		c := command(name)
		var log bytes.Buffer
		c.Stderr = &log
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = c.Process.Kill()
			_ = c.Wait()
			if t.Failed() {
				t.Logf("%s: %s", name, log.String())
			}
		})
	}
	waitFor := func(match string, args ...string) string {
		t.Helper()
		var out []byte
		for until := time.Now().Add(18 * time.Second); time.Now().Before(until); {
			out, err = command("fast-https", args...).CombinedOutput()
			if err == nil && bytes.Contains(out, []byte(match)) {
				return string(out)
			}
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatalf("missing %q: %v %s", match, err, out)
		return ""
	}
	metrics := []string{"agent", "metrics", "--json"}
	waitFor(`"baseline_verified":true`, metrics...)
	fresh := waitFor(`"cpu_cores":`, metrics...)
	for _, key := range []string{`"cpu_busy_ratio":`, `"go_runtime":`, `"gc_window":`, `"logs+state"`} {
		if !strings.Contains(fresh, key) {
			t.Fatalf("missing %s in %s", key, fresh)
		}
	}
	tuning := waitFor(`"status":"observe"`, "agent", "tuning", "--json")
	if !strings.Contains(tuning, `"rate_rejected":0`) || !strings.Contains(tuning, `"config_generation":0`) || strings.Contains(tuning, `"proposal":`) {
		t.Fatal(tuning)
	}
	suspend := func() int {
		t.Helper()
		pid := getRuntimeSnapshot(t).Server.PID
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_SUSPEND_RESUME, false, uint32(pid))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		buf := make([]uint16, 32768)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil || !strings.EqualFold(windows.UTF16ToString(buf[:n]), bin) {
			t.Fatal("refuse to suspend unrelated process")
		}
		if status, _, _ := windows.NewLazySystemDLL("ntdll.dll").NewProc("NtSuspendProcess").Call(uintptr(h)); status != 0 {
			t.Fatalf("suspend: %x", status)
		}
		return pid
	}
	start := time.Now()
	old := suspend()
	audit := []string{"agent", "audit", "--kind", "hang_restart", "--json"}
	waitFor(`"requested"`, audit...)
	site := fmt.Sprintf("http://127.0.0.1:%d/", port)
	if err := waitHTTPBody(site, "real-site", 12*time.Second); err != nil {
		t.Fatal(err)
	}
	newPID := getRuntimeSnapshot(t).Server.PID
	if old == newPID {
		t.Fatal("no replacement")
	}
	t.Logf("site recovered %d -> %d after %s", old, newPID, time.Since(start))
	waitFor(`"verified"`, audit...)
	waitFor(`"baseline_verified":true`, metrics...)
	if suspend() != newPID {
		t.Fatal("unexpected restart")
	}
	offline := waitFor(`"cooldown"`, metrics...)
	waitFor(`"status":"unavailable"`, "agent", "tuning", "--json")
	if !strings.Contains(offline, `"cpu_cores":`) || !strings.Contains(offline, `"go_last_success_at":`) || strings.Contains(offline, `"go_runtime":`) {
		t.Fatal(offline)
	}
	history := waitFor(`"runtime_ok":false`, "agent", "metrics", "history", "--json")
	if !strings.Contains(history, fmt.Sprintf(`"instance":"%d:`, old)) || !strings.Contains(history, fmt.Sprintf(`"instance":"%d:`, newPID)) {
		t.Fatalf("history missing process boundary: %s", history)
	}
	records := waitFor(`"verified"`, audit...)
	if !json.Valid([]byte(records)) || strings.Count(records, `"requested"`) != 1 {
		t.Fatal(records)
	}
}
