package view

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fast-https-desktop/internal/cli"
)

// AgentPanel 只携带本机托管与采样信息。配置由各自的程序解析，绝不返回凭据。
type AgentPanel struct {
	Server, Monitor, Agent, Problem                string
	Base, MonitorDir, StateDir, Revision           string
	ServerPID, MonitorPID, AgentPID                int
	IntervalMS, EffectiveMS, NextMS, StorageBytes  int64
	Auto, NextAuto, Ready, Verified, Configured    bool
	Model, Alerts, Recovery                        bool
	LastSample, LastCollect, Heartbeat, Collection string
}
type monitorOptions struct {
	Protocol                              int
	Dir, AgentStateDir, PidFile, Revision string
	IntervalMS, NextMS                    int64
	Auto, NextAuto, Local, Exists         bool
}
type agentOptions struct {
	Protocol                       int
	MonitorDir, StateDir, PidFile  string
	Model, Alerts, Recovery, Local bool
}

func absolute(dir, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}
func localDir(dir, p string) bool {
	if p == "" {
		return false
	}
	rel, err := filepath.Rel(dir, absolute(dir, p))
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return false
	}
	current := dir
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return true
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	return true
}
func writableDir(path string) error {
	for {
		_, err := os.Stat(path)
		if !os.IsNotExist(err) {
			if err != nil {
				return err
			}
			break
		}
		parent := filepath.Dir(path)
		if parent == path {
			return err
		}
		path = parent
	}
	f, err := os.CreateTemp(path, ".desktop-check-*")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}
func recent(at, now time.Time, interval time.Duration) bool {
	return !at.IsZero() && !at.After(now) && now.Sub(at) < interval*3
}
func readPID(dir string) (int, bool) {
	raw, _ := os.ReadFile(filepath.Join(dir, "fast-https.pid"))
	var p struct{ PID, Desktop int }
	if json.Unmarshal(raw, &p) != nil {
		return 0, false
	}
	// 只忽略已确认被无关进程复用的桌面 PID。无法读取映像时仍须拒绝代停。
	if p.Desktop == 1 && p.PID > 0 {
		if image := processImagePath(uint32(p.PID)); image != "" && !sameWorkerPath(image, ServerBinary(dir)) {
			return 0, false
		}
	}
	return p.PID, p.Desktop == 1
}

func (s *AgentPanel) checkServer() {
	if _, err := os.Stat(ServerBinary(s.Base)); err != nil {
		s.Server = "missing"
		return
	}
	s.Server = "stopped"
	pid, owned := readPID(s.Base)
	snap, _, err := cli.RunJSON[struct {
		PID   int
		State string
	}](s.Base, "runtime", "status")
	if err != nil {
		if pid > 0 {
			if _, e := processStamp(pid, ServerBinary(s.Base)); e == nil {
				s.Server = "waiting"
				if !owned {
					s.Server = "external"
				}
			}
		}
		return
	}
	s.ServerPID = snap.PID
	if _, err := processStamp(pid, ServerBinary(s.Base)); pid <= 0 || err != nil || pid != snap.PID || !owned {
		s.Server = "external"
		return
	}
	if snap.State != "running" {
		s.Server = "waiting"
		return
	}
	s.Server = "managed"
}

func settingsFor(dir string, seconds int, auto bool, revision string) (monitorOptions, error) {
	var m monitorOptions
	args := []string{"-settings"}
	// 0 仅查询，-1 保留文件中的原始周期（包括非整秒周期）。
	if seconds != 0 {
		if seconds < -1 || seconds > 30 {
			return m, fmt.Errorf("interval")
		}
		if seconds > 0 {
			args = append(args, "-interval-seconds", strconv.Itoa(seconds))
		}
		args = append(args, "-agent-start", strconv.FormatBool(auto))
		if revision != "" {
			args = append(args, "-yes", "-revision", revision)
		}
	}
	err := workerJSON(dir, "monitor", &m, args...)
	return m, err
}

func InspectAgent(dir string) AgentPanel {
	s := AgentPanel{Base: dir, Heartbeat: "unknown"}
	var mo, ao workerOwner
	s.Monitor, mo = workerState(dir, "monitor")
	s.Agent, ao = workerState(dir, "agent")
	s.MonitorPID, s.AgentPID = mo.PID, ao.PID
	s.checkServer()
	if s.Server == "missing" || s.Monitor == "missing" || s.Agent == "missing" {
		s.Problem = "missing"
		return s
	}
	m, err := settingsFor(dir, 0, false, "")
	var a agentOptions
	if err == nil {
		err = workerJSON(dir, "agent", &a, "-desktop-info")
	}
	if err != nil {
		s.Problem = "config"
		if os.IsPermission(err) || err.Error() == "permission" {
			s.Problem = "permission"
		}
		if strings.Contains(err.Error(), "incompatible") {
			s.Problem = "version"
		}
		return s
	}
	if m.Protocol != 1 || a.Protocol != 1 {
		s.Problem = "version"
		return s
	}
	s.IntervalMS, s.NextMS, s.Auto, s.NextAuto, s.Revision, s.Configured = m.IntervalMS, m.IntervalMS, m.Auto, m.Auto, m.Revision, m.Exists
	s.Model, s.Alerts, s.Recovery = a.Model, a.Alerts, a.Recovery
	s.MonitorDir, s.StateDir = absolute(dir, m.Dir), absolute(dir, a.StateDir)
	pidFile := filepath.Join(dir, "fast-https.pid")
	if !m.Local || !a.Local || !localDir(dir, "config") || !localDir(dir, m.Dir) || !localDir(dir, a.StateDir) || !localDir(dir, controlDir(dir)) ||
		absolute(dir, a.MonitorDir) != s.MonitorDir || absolute(dir, m.AgentStateDir) != s.StateDir || absolute(dir, m.PidFile) != pidFile ||
		a.PidFile != "" && absolute(dir, a.PidFile) != pidFile || mo.Output != "" && mo.Output != s.MonitorDir || ao.Output != "" && ao.Output != s.StateDir {
		s.Problem = "paths"
		return s
	}
	for _, folder := range []string{s.StateDir, s.MonitorDir} {
		files, _ := os.ReadDir(folder)
		for _, entry := range files {
			if info, e := entry.Info(); e == nil && info.Mode().IsRegular() {
				s.StorageBytes += info.Size()
			}
		}
	}
	if s.Monitor == "external" || s.Agent == "external" || s.Server == "external" {
		s.Problem = "external"
		return s
	}
	beat, _, err := cli.RunJSON[struct {
		Status string
		PID    int
	}](dir, "agent", "status", "--state-dir", s.StateDir)
	if err != nil || beat.Status == "" {
		s.Problem = "version"
		return s
	}
	if beat.PID != ao.PID && processPresent(beat.PID) {
		s.Agent, s.Problem = "external", "external"
		return s
	}
	monStatus, monStatusErr := queryMonitorStatus(dir, s.MonitorDir)
	if monStatusErr == nil && monStatus.PID != mo.PID && processPresent(monStatus.PID) {
		s.Monitor, s.Problem = "external", "external"
		return s
	}
	if beat.PID == ao.PID {
		s.Heartbeat = beat.Status
	}
	if mo.PID > 0 {
		s.EffectiveMS = mo.IntervalMS
		if ok, at := monitorReadyFrom(monStatus, monStatusErr, mo); ok {
			s.LastCollect = at
		}
	}
	if s.Agent == "managed" && beat.PID == ao.PID && beat.Status == "online" {
		metrics, _, e := cli.RunJSON[struct {
			Sample     string `json:"sampled_at"`
			Fresh      string `json:"monitor_status"`
			Collection string
			Server     struct{ PID int }
		}](dir, "agent", "metrics", "--state-dir", s.StateDir)
		if e == nil {
			at, _ := time.Parse(time.RFC3339Nano, metrics.Sample)
			s.Collection = metrics.Collection
			s.Verified = s.LastCollect != "" && s.Server == "managed" && metrics.Fresh == "fresh" && metrics.Collection == "ok" &&
				metrics.Server.PID == s.ServerPID && !at.Before(mo.Started.Truncate(time.Second)) && !at.Before(ao.Started.Truncate(time.Second))
			if s.Verified {
				s.LastSample = metrics.Sample
			}
		}
	}
	if s.Server != "managed" {
		s.Problem = "server"
		return s
	}
	s.Ready = true
	return s
}

func MonitorOutput(dir string) string {
	if state, owner := workerState(dir, "monitor"); state == "managed" && localDir(dir, owner.Output) {
		return owner.Output
	}
	return ""
}

type monitorStatusSnapshot struct {
	PID     int
	Healthy bool
	At      string `json:"last_collect_at"`
}

func queryMonitorStatus(dir, output string) (monitorStatusSnapshot, error) {
	m, _, err := cli.RunJSONWithMonitorDir[monitorStatusSnapshot](dir, output, "monitor", "status")
	return m, err
}

func monitorReadyFrom(m monitorStatusSnapshot, err error, owner workerOwner) (bool, string) {
	if err != nil {
		return false, ""
	}
	at, e := time.Parse(time.RFC3339Nano, m.At)
	return e == nil && m.PID == owner.PID && m.Healthy && !at.Before(owner.Started.Truncate(time.Second)) && recent(at, time.Now(), time.Duration(owner.IntervalMS)*time.Millisecond), m.At
}

func monitorReady(dir string, owner workerOwner) (bool, string) {
	m, err := queryMonitorStatus(dir, owner.Output)
	return monitorReadyFrom(m, err, owner)
}

func ManageAgent(dir, action string, seconds int, auto bool, revision string) (AgentPanel, error) {
	if action == "inspect" {
		return InspectAgent(dir), nil
	}
	unlock, err := sessionLock(dir)
	if err != nil {
		if os.IsPermission(err) {
			return AgentPanel{}, fmt.Errorf("permission")
		}
		return AgentPanel{}, fmt.Errorf("busy")
	}
	defer unlock()
	if action == "stop" {
		if err := stopWorker(dir, "agent"); err != nil {
			return AgentPanel{}, fmt.Errorf("stopFailed")
		}
		return InspectAgent(dir), nil
	}
	s := InspectAgent(dir)
	if !s.Ready {
		return s, fmt.Errorf("%s", s.Problem)
	}
	switch action {
	case "preview", "enable", "save":
		if seconds != -1 && (seconds < 1 || seconds > 30) {
			return s, fmt.Errorf("interval")
		}
		for _, path := range []string{filepath.Join(dir, "config"), s.MonitorDir, s.StateDir} {
			if writableDir(path) != nil {
				return s, fmt.Errorf("permission")
			}
		}
		if st, e := os.Stat(filepath.Join(dir, "config", "monitor.json")); e == nil && st.Mode().Perm()&0200 == 0 && (auto != s.Auto || seconds > 0 && int64(seconds)*1000 != s.IntervalMS) {
			return s, fmt.Errorf("permission")
		}
		if action == "preview" {
			m, err := settingsFor(dir, seconds, auto, "")
			if err != nil {
				return s, fmt.Errorf("interval")
			}
			if m.Revision != s.Revision {
				return s, fmt.Errorf("changed")
			}
			s.NextMS, s.NextAuto, s.Revision = m.NextMS, m.NextAuto, m.Revision
			return s, nil
		}
		if revision == "" || revision != s.Revision || action == "enable" && s.Agent == "managed" || action == "save" && s.Agent != "managed" {
			return s, fmt.Errorf("changed")
		}
		m, err := settingsFor(dir, seconds, auto, revision)
		if err != nil {
			return s, fmt.Errorf("save")
		}
		if s.Monitor == "managed" && m.IntervalMS != s.EffectiveMS {
			if err := stopWorker(dir, "monitor"); err != nil {
				return s, err
			}
		}
		if err := ensureMonitor(dir, m); err != nil {
			return s, err
		}
		if action == "save" {
			return InspectAgent(dir), nil
		}
	case "restart":
		if s.Agent != "managed" {
			return s, fmt.Errorf("changed")
		}
		if s.LastCollect == "" {
			return s, fmt.Errorf("monitorFailed")
		}
		if err := stopWorker(dir, "agent"); err != nil {
			return s, err
		}
	case "start":
	default:
		return s, fmt.Errorf("invalid action")
	}
	if err := startAgent(dir); err != nil {
		return s, err
	}
	return InspectAgent(dir), nil
}

func ensureMonitor(dir string, m monitorOptions) error {
	if !m.Local || !localDir(dir, m.Dir) || absolute(dir, m.PidFile) != filepath.Join(dir, "fast-https.pid") {
		return fmt.Errorf("paths")
	}
	_, owner := workerState(dir, "monitor")
	if st, err := queryMonitorStatus(dir, absolute(dir, m.Dir)); err == nil && st.PID != owner.PID && processPresent(st.PID) {
		return fmt.Errorf("external")
	}
	if err := startWorker(dir, "monitor", absolute(dir, m.Dir), m.IntervalMS); err != nil {
		return err
	}
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		state, owner := workerState(dir, "monitor")
		if state != "managed" {
			return fmt.Errorf("monitorFailed")
		}
		if ok, _ := monitorReady(dir, owner); ok {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("monitorFailed")
}

func startAgent(dir string) error {
	s := InspectAgent(dir)
	if !s.Ready {
		return fmt.Errorf("%s", s.Problem)
	}
	if s.LastCollect == "" {
		return fmt.Errorf("monitorFailed")
	}
	if err := startWorker(dir, "agent", s.StateDir, 0); err != nil {
		return err
	}
	return nil
}
