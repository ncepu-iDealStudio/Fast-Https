package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const serviceUnit = "fast-https.service"

// 不唤醒已停止单元，不替换排队中的管理员操作，不交互提权。
func tryRestartSystemd(ctx context.Context, m ManagerStatus, run cmdRunner) error {
	if ctx.Err() != nil || !m.Available || m.Busy || m.Active != "active" || m.Sub != "running" ||
		m.Result != "success" || m.PID <= 0 || m.Instance == "" || (m.Scope != "user" && m.Scope != "system") {
		return fmt.Errorf("systemd restart unavailable")
	}
	_, err := run(ctx, "/usr/bin/systemctl", "--"+m.Scope, "--no-ask-password", "--no-block", "--job-mode=fail", "try-restart", serviceUnit)
	return err
}

// 只校验当前配置。校验输出可能含路径，不进入观测、模型上下文或审计。
func validateRecoveryConfig(ctx context.Context, binary string, run cmdRunner) bool {
	ctx, cancel := context.WithTimeout(ctx, cliTimeout)
	defer cancel()
	if run == nil {
		run = execRunner
	}
	raw, err := run(ctx, binary, "config", "validate", "--json")
	var reply struct {
		OK      bool   `json:"ok"`
		Command string `json:"command"`
		Data    struct {
			Valid     bool  `json:"valid"`
			Candidate *bool `json:"candidate"`
		} `json:"data"`
	}
	return err == nil && ctx.Err() == nil && json.Unmarshal(raw, &reply) == nil &&
		reply.OK && reply.Command == "config.validate" && reply.Data.Valid &&
		reply.Data.Candidate != nil && !*reply.Data.Candidate
}

// ManagerStatus 仅包含托管器返回的状态值，不读取命令行、环境变量或日志正文。
type ManagerStatus struct {
	Available  bool   `json:"available"`
	Scope      string `json:"scope"`
	Active     string `json:"active_state,omitempty"`
	Sub        string `json:"sub_state,omitempty"`
	Result     string `json:"result,omitempty"`
	Busy       bool   `json:"job_pending"`
	PID        int    `json:"main_pid"`
	Restarts   int    `json:"restarts"`
	ExitCode   int    `json:"exec_main_code"`
	ExitStatus int    `json:"exec_main_status"`
	Instance   string `json:"-"`
}

func readManager(ctx context.Context, scope string, run cmdRunner) ManagerStatus {
	unavailable := ManagerStatus{Scope: scope}
	if scope != "system" && scope != "user" {
		return unavailable
	}
	if run == nil {
		if runtime.GOOS != "linux" {
			return unavailable
		}
		run = execRunner
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	raw, err := run(ctx, "/usr/bin/systemctl", "--"+scope, "show", "--no-pager", "--all", "--property=Id,LoadState,ActiveState,SubState,Result,MainPID,NRestarts,ExecMainCode,ExecMainStatus,Job", serviceUnit)
	if err != nil || ctx.Err() != nil {
		return unavailable
	}
	fields := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			fields[key] = strings.TrimSpace(value)
		}
	}
	job, hasJob := fields["Job"]
	if fields["Id"] != serviceUnit || fields["LoadState"] != "loaded" || fields["ActiveState"] == "" || fields["SubState"] == "" || fields["Result"] == "" || !hasJob {
		return unavailable
	}
	m := ManagerStatus{Available: true, Scope: scope, Active: fields["ActiveState"], Sub: fields["SubState"], Result: fields["Result"], Busy: job != "" && job != "0"}
	for field, target := range map[string]*int{"MainPID": &m.PID, "NRestarts": &m.Restarts, "ExecMainCode": &m.ExitCode, "ExecMainStatus": &m.ExitStatus} {
		v, err := strconv.Atoi(fields[field])
		if err != nil || v < 0 {
			return unavailable
		}
		*target = v
	}
	if m.PID > 0 && runtime.GOOS == "linux" {
		m.Instance = linuxInstance(m.PID)
	}
	return m
}

// 用与 Monitor 相同的 PID 和内核启动时钟核对进程，防止 PID 被复用。
func linuxInstance(pid int) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	end := strings.LastIndexByte(string(raw), ')')
	f := strings.Fields(string(raw[end+1:]))
	if end < 0 || len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return ""
	}
	start, err := strconv.ParseUint(f[19], 10, 64)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", pid, start)
}
