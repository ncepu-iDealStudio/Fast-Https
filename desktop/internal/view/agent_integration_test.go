//go:build windows

package view

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// 显式指定同一轮构建的三个程序，在全新的工作目录中验证，不读写用户配置。
func TestDesktopAgentLifecycle(t *testing.T) {
	src := os.Getenv("FASTHTTPS_9A_BIN")
	if src == "" {
		t.Skip("set FASTHTTPS_9A_BIN to directory of three test binaries")
	}
	if c, e := net.DialTimeout("tcp", "127.0.0.1:9088", time.Second); e == nil {
		c.Close()
		t.Fatal("9088 in use")
	}
	dir := t.TempDir()
	t.Setenv("FASTHTTPS_AGENT_MODEL_URL", "")
	t.Setenv("FASTHTTPS_AGENT_MODEL_EXTERNAL_URL", "")
	t.Setenv("FASTHTTPS_MONITOR_DIR", "")
	t.Setenv("FASTHTTPS_AGENT_DIR", "")
	t.Setenv("FASTHTTPS_RUNTIME_URL", "")
	t.Setenv("FASTHTTPS_PID_FILE", "")
	for _, exe := range []string{"fast-https.exe", "fast-https-monitor.exe", "fast-https-agent.exe"} {
		data, e := os.ReadFile(filepath.Join(src, exe))
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(dir, exe), data, 0700); e != nil {
			t.Fatal(e)
		}
	}
	write := func(p, body string) {
		path := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	write("config/fast-https.json", `{"log_root":"./logs","http":{"include":["./conf.d"]}}`)
	write("config/conf.d/a.json", fmt.Sprintf(`{"listen":[%d],"server_name":"localhost","location":[{"url":"/","type":"local","root":"./www","index":["index.html"]}]}`, port))
	write("www/index.html", "ok")
	write("config/mime.json", `{}`)
	defer func() {
		if _, err := StopServerWithMonitor(dir); err != nil {
			t.Error("cleanup", err)
		}
	}()
	msg, err := StartServerWithMonitor(dir)
	t.Log(msg)
	if err != nil {
		t.Fatal(err)
	}
	s := InspectAgent(dir)
	if !s.Ready || s.Agent != "stopped" || s.LastCollect == "" || s.Model || s.Alerts || s.Recovery {
		t.Fatalf("before enable %+v", s)
	}
	// 模拟守护进程重新拉起服务前 PID 暂时缺失的窗口。
	pidPath := filepath.Join(dir, "fast-https.pid")
	record, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(pidPath); err != nil {
		t.Fatal(err)
	}
	_, stopErr := StopServerWithMonitor(dir)
	write("fast-https.pid", string(record))
	if stopErr == nil {
		t.Fatal("reported stopped without PID while supervisor is active")
	}
	if x := InspectAgent(dir); x.MonitorPID != s.MonitorPID {
		t.Fatal("monitor stopped without server identity")
	}
	// 另一份二进制使用本实例状态目录，不能重复启用或在停服时绕过它。
	other := t.TempDir()
	for _, name := range []string{"fast-https.exe", "fast-https-agent.exe", "fast-https-monitor.exe", "config/fast-https.json", "config/mime.json", "www/index.html"} {
		data, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		if e := os.MkdirAll(filepath.Dir(filepath.Join(other, name)), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(other, name), data, 0700); e != nil {
			t.Fatal(e)
		}
	}
	func() {
		token := "0123456789abcdef0123456789abcdef"
		cmd := exec.Command(workerPath(other, "agent"), "-desktop-session", token)
		cmd.Dir = dir
		setDetached(cmd)
		if e := cmd.Start(); e != nil {
			t.Fatal(e)
		}
		defer func() {
			write("state/desktop/"+token+".stop", "")
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case e := <-done:
				if e != nil {
					t.Error(e)
				}
			case <-time.After(6 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Error("test agent timeout")
			}
		}()
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); {
			s = InspectAgent(dir)
			if s.Problem == "external" {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if s.Problem != "external" {
			t.Fatalf("shared state not detected: %+v", s)
		}
		if _, err := StopServerWithMonitor(dir); err == nil {
			t.Fatal("stop skipped external agent")
		}
	}()
	s = InspectAgent(dir)
	manage := func(action string, seconds int, auto bool) {
		var err error
		s, err = ManageAgent(dir, action, seconds, auto, s.Revision)
		if err != nil {
			t.Fatalf("%s: %v (%+v)", action, err, s)
		}
	}
	manage("preview", 2, true)
	if _, err := os.Stat(filepath.Join(dir, "config/monitor.json")); !os.IsNotExist(err) {
		t.Fatal("preview wrote settings")
	}
	start := time.Now()
	manage("enable", 2, true)
	wait := func() {
		for until := time.Now().Add(18 * time.Second); !s.Verified && time.Now().Before(until); {
			time.Sleep(500 * time.Millisecond)
			s = InspectAgent(dir)
		}
		if !s.Verified || s.EffectiveMS != 2000 || !s.Auto {
			t.Fatalf("verification %+v", s)
		}
	}
	wait()
	t.Log("first verified sample", time.Since(start))
	a, m, p := s.AgentPID, s.MonitorPID, s.ServerPID
	manage("preview", -1, false)
	manage("save", -1, false)
	if s.Auto || s.MonitorPID != m || s.ServerPID != p || s.AgentPID != a {
		t.Fatal("startup setting restarted an existing process")
	}
	manage("preview", -1, true)
	manage("save", -1, true)
	manage("start", 0, false)
	if a != s.AgentPID || m != s.MonitorPID {
		t.Fatal("duplicate worker")
	}
	manage("restart", 0, false)
	wait()
	if s.AgentPID == a || s.MonitorPID != m || s.ServerPID != p {
		t.Fatal("restart scope")
	}
	manage("stop", 0, false)
	if s.Agent != "stopped" || s.ServerPID != p || s.MonitorPID != m {
		t.Fatal("stop scope")
	}
	resp, err := http.Get(fmt.Sprintf("http://localhost:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	if msg, err := RestartInstance(dir); err != nil {
		t.Fatal(msg, err)
	}
	s = InspectAgent(dir)
	wait()
	if s.ServerPID == p {
		t.Fatal("server did not restart")
	}
	// 第二套服务使用独立站点端口，9088 仍在第一套服务上。
	l, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	second := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if e := os.MkdirAll(filepath.Join(other, "config", "conf.d"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(other, "config", "conf.d", "b.json"), []byte(fmt.Sprintf(`{"listen":[%d],"server_name":"localhost","location":[{"url":"/","type":"local","root":"./www","index":["index.html"]}]}`, second)), 0600); e != nil {
		t.Fatal(e)
	}
	_, e := StartServerWithMonitor(other)
	defer func() {
		if _, e := StopServerWithMonitor(other); e != nil {
			t.Error(e)
		}
	}()
	if e == nil {
		t.Fatal("expected warning for runtime conflict")
	}
	if x := InspectAgent(other); x.Ready || x.Monitor != "stopped" {
		t.Fatalf("other server claimed 9088: %+v", x)
	}
	checkOther := func() {
		t.Helper()
		resp, e := http.Get(fmt.Sprintf("http://localhost:%d/", second))
		if e != nil {
			t.Fatal(e)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal(resp.Status)
		}
	}
	checkOther()
	if _, err := StopServerWithMonitor(dir); err != nil {
		t.Fatal(err)
	}
	checkOther()
	s = InspectAgent(dir)
	if s.Agent != "stopped" || s.Monitor != "stopped" || s.Server == "managed" {
		t.Fatalf("shutdown %+v", s)
	}
	// 复用既有配置，不让桌面端偷偷退回 logs/monitor 或清空其他设置。
	const previous = `{"dir":"custom/samples","agent_state_dir":"custom/db","interval":"2s","timeout":"1s","desktop_agent_start":true,"port_probe":false}`
	write("config/monitor.json", previous)
	write("agent.json", `{"monitor_dir":"custom/samples","state_dir":"custom/db"}`)
	if _, e := StartServerWithMonitor(dir); e != nil {
		t.Fatal(e)
	}
	s = InspectAgent(dir)
	wait()
	if s.StateDir != filepath.Join(dir, "custom", "db") || MonitorOutput(dir) != filepath.Join(dir, "custom", "samples") {
		t.Fatalf("custom dirs: %+v", s)
	}
	manage("preview", 3, false)
	if raw, e := os.ReadFile(filepath.Join(dir, "config", "monitor.json")); e != nil || string(raw) != previous {
		t.Fatal("preview mutated existing config")
	}
	path := filepath.Join(dir, "config", "monitor.json")
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	_, denied := ManageAgent(dir, "save", 3, false, s.Revision)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if raw, e := os.ReadFile(path); denied == nil || e != nil || string(raw) != previous {
		t.Fatal("write protection did not preserve original settings")
	}
	write("config/monitor.json", previous+"\n")
	if _, e := ManageAgent(dir, "save", 3, false, s.Revision); e == nil || e.Error() != "changed" {
		t.Fatalf("stale preview: %v", e)
	}
	if current := InspectAgent(dir); current.AgentPID != s.AgentPID || current.ServerPID != s.ServerPID || current.MonitorPID != s.MonitorPID {
		t.Fatal("stale preview affected live processes")
	}
	write("agent.json", `{"monitor_dir":"other/samples","state_dir":"custom/db"}`)
	if x := InspectAgent(dir); x.Ready || x.Problem != "paths" {
		t.Fatalf("inconsistent paths: %+v", x)
	}
	write("agent.json", `{"monitor_dir":"custom/samples","state_dir":"custom/db"}`)
	if err := stopWorker(dir, "monitor"); err != nil {
		t.Fatal(err)
	}
	if _, e := ManageAgent(dir, "restart", 0, false, ""); e == nil || !processPresent(s.AgentPID) {
		t.Fatal("restart without sample stopped Agent")
	}
}
