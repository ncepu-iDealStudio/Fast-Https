package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// settings 只输出管理端需要的字段，避免拷贝整个配置。
type settings struct {
	Protocol                    int
	Dir, AgentStateDir, PidFile string
	Local                       bool
	IntervalMS, NextMS          int64
	Auto, NextAuto              bool
	Revision                    string
	Exists                      bool
}

func editSettings(path string, seconds int, auto string, save bool, expected string) (settings, error) {
	var s settings
	if seconds < 0 || seconds > 30 {
		return s, fmt.Errorf("interval must be 1–30 seconds")
	}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return s, err
	}
	s.Exists = err == nil
	s.Revision = fmt.Sprintf("%x", sha256.Sum256(raw))
	if expected != "" && expected != s.Revision {
		return s, fmt.Errorf("monitor settings changed, refresh preview")
	}
	fields := map[string]json.RawMessage{}
	if s.Exists {
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return s, fmt.Errorf("invalid monitor.json")
		}
		if val, ok := fields["desktop_agent_start"]; ok {
			if err := json.Unmarshal(val, &s.Auto); err != nil {
				return s, fmt.Errorf("invalid desktop_agent_start")
			}
		}
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return s, err
	}
	s.Protocol = 1
	s.Dir, s.AgentStateDir, s.PidFile = cfg.Dir, cfg.AgentStateDir, cfg.PidFile
	s.Local = cfg.SnapshotURL == DefaultSnapshotURL
	s.IntervalMS = cfg.Interval.D().Milliseconds()
	s.NextAuto = s.Auto
	if seconds != 0 {
		cfg.Interval = Duration(time.Duration(seconds) * time.Second)
		fields["interval"], _ = json.Marshal(cfg.Interval.D().String())
	}
	if err := cfg.Validate(); err != nil {
		return s, err
	}
	s.NextMS = cfg.Interval.D().Milliseconds()
	if auto != "" {
		s.NextAuto, err = strconv.ParseBool(auto)
		if err != nil {
			return s, fmt.Errorf("invalid desktop_agent_start")
		}
		fields["desktop_agent_start"], _ = json.Marshal(s.NextAuto)
	}
	if !save || s.NextMS == s.IntervalMS && s.NextAuto == s.Auto {
		return s, nil
	}
	if expected == "" {
		return s, fmt.Errorf("preview required before saving")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return s, err
	}
	f, err := os.CreateTemp(dir, ".monitor-*.tmp")
	if err != nil {
		return s, err
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	err = enc.Encode(fields)
	closeErr := f.Close()
	if err != nil {
		return s, err
	}
	if closeErr != nil {
		return s, closeErr
	}
	if _, err := LoadConfig(f.Name()); err != nil {
		return s, err
	}
	now, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) || fmt.Sprintf("%x", sha256.Sum256(now)) != s.Revision {
		return s, fmt.Errorf("monitor settings changed")
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return s, err
	}
	return editSettings(path, 0, "", false, "")
}

// 桌面请求协作退出。随机会话名只对应本次启动，PID 被复用时不向其他进程发信号。
func watchDesktopStop(ctx context.Context, cancel context.CancelFunc, session string) {
	if session == "" {
		return
	}
	if len(session) != 32 || strings.Trim(session, "0123456789abcdef") != "" {
		cancel()
		return
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := os.Stat(filepath.Join("state", "desktop", session+".stop")); err == nil {
				cancel()
				return
			}
		}
	}
}
