package view

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type workerOwner struct {
	PID                int
	Path, Stamp, Token string
	Started            time.Time
	IntervalMS         int64
	Output             string
}

func (o workerOwner) matches(exe string) bool {
	if o.PID <= 0 || !sameWorkerPath(o.Path, exe) || len(o.Token) != 32 || strings.Trim(o.Token, "0123456789abcdef") != "" {
		return false
	}
	stamp, err := processStamp(o.PID, exe)
	return err == nil && stamp == o.Stamp
}

func controlDir(dir string) string { return filepath.Join(dir, "state", "desktop") }
func sessionLock(dir string) (func(), error) {
	base := controlDir(dir)
	if !localDir(dir, base) {
		return nil, fmt.Errorf("invalid control directory")
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	return lockSession(filepath.Join(base, "operation.lock"))
}
func workerPath(dir, kind string) string {
	for _, m := range monitorCandidates(dir) {
		path := filepath.Join(filepath.Dir(m), strings.Replace(filepath.Base(m), "-monitor", "-"+kind, 1))
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

// 短暂运行的配置查询也使用同名程序，避免把本管理端的查询识别成外部进程。
var probeMu sync.Mutex

func sameWorkerPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func workerState(dir, kind string) (string, workerOwner) {
	probeMu.Lock()
	defer probeMu.Unlock()
	return workerStateLocked(dir, kind)
}

func workerStateLocked(dir, kind string) (string, workerOwner) {
	exe := workerPath(dir, kind)
	var o workerOwner
	data, _ := os.ReadFile(filepath.Join(controlDir(dir), kind+".json"))
	owned := json.Unmarshal(data, &o) == nil && o.matches(o.Path)
	if owned {
		if !sameWorkerPath(o.Path, exe) {
			return "external", o
		}
	}
	if exe == "" {
		return "missing", workerOwner{}
	}
	for _, p := range GetProcessesByName(filepath.Base(exe)) {
		if owned && int(p.Pid) == o.PID {
			continue
		}
		if p.Path == "" || strings.EqualFold(p.Path, exe) {
			return "external", workerOwner{}
		}
	}
	if owned {
		return "managed", o
	}
	return "stopped", workerOwner{}
}

// workerJSON 仅调用安装目录里的固定子程序，配置错误可能含密钥，因此不转发 stderr。
func workerJSON(dir, kind string, v any, args ...string) error {
	probeMu.Lock()
	defer probeMu.Unlock()
	exe := workerPath(dir, kind)
	if exe == "" {
		return fmt.Errorf("%s: missing", kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	setDetached(cmd)
	raw, err := cmd.Output()
	if err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("permission")
		}
		if e, ok := err.(*exec.ExitError); ok && e.ExitCode() == 2 {
			return fmt.Errorf("%s: incompatible", kind)
		}
		return fmt.Errorf("%s: invalid configuration or permission denied", kind)
	}
	return json.Unmarshal(raw, v)
}

// 调用者持有实例锁，只有本次创建的进程句柄可用于启动失败清理。
// 持 probeMu 保护从 cmd.Start 到登记文件落盘的整个区间，防止并发轮询把刚拉起的子进程误判为外部进程。
func startWorker(dir, kind, output string, intervalMS int64) error {
	probeMu.Lock()
	defer probeMu.Unlock()
	state, _ := workerStateLocked(dir, kind)
	if state == "managed" {
		return nil
	}
	if state != "stopped" {
		return fmt.Errorf("%s: %s", kind, state)
	}
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return err
	}
	o := workerOwner{Token: fmt.Sprintf("%x", token), Path: workerPath(dir, kind), Started: time.Now(), IntervalMS: intervalMS, Output: output}
	cmd := exec.Command(o.Path, "-desktop-session", o.Token)
	cmd.Dir = dir
	setDetached(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { go func() { _ = cmd.Wait() }() }()
	o.PID = cmd.Process.Pid
	var err error
	o.Stamp, err = processStamp(o.PID, o.Path)
	if err == nil {
		b, _ := json.Marshal(o)
		file := filepath.Join(controlDir(dir), kind+".json")
		tmp := file + "." + o.Token
		if err = os.WriteFile(tmp, b, 0600); err == nil {
			err = os.Rename(tmp, file)
		}
		if err != nil {
			_ = os.Remove(tmp)
		}
	}
	if err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("%s: %w", kind, err)
	}
	return nil
}

func stopWorker(dir, kind string) error {
	state, o := workerState(dir, kind)
	if state == "external" {
		return fmt.Errorf("%s: external or unidentified process", kind)
	}
	if state != "managed" {
		return nil
	}
	stop := filepath.Join(controlDir(dir), o.Token+".stop")
	if err := os.WriteFile(stop, nil, 0600); err != nil {
		return err
	}
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		state, _ = workerState(dir, kind)
		if state == "stopped" || state == "missing" {
			_ = os.Remove(stop)
			_ = os.Remove(filepath.Join(controlDir(dir), kind+".json"))
			return nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	return fmt.Errorf("%s: stop unconfirmed", kind)
}
