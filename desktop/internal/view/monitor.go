// 桌面端协调三个独立进程的启停。Server 意外退出时 Monitor 仍能记录故障。

package view

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// MonitorBinary 返回与本实例同目录的 Monitor 可执行文件路径。
// 安装包里它和主程序、桌面端平级，取自 dir 而不是 exe 所在目录，
// 与 ServerBinary 保持同一套布局假设。
func MonitorBinary(dir string) string {
	name := "fast-https-monitor"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name)
}

// MonitorInstalled 报告 Monitor 可执行文件是否就位。
// 打包漏了、或用户手工删了，都靠它区分「没装」和「装了没启动」。
//
// 只认 monitorCandidates 里那几个明确位置：不用 exec.LookPath 兜底，否则
// PATH 里任何一个同名文件都会让「未安装」被误判成「已安装」，面板就会
// 一直转圈而不是给出明确结论。开发态布局也由这几个候选覆盖。
func MonitorInstalled(dir string) bool {
	for _, p := range monitorCandidates(dir) {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// monitorCandidates 给出 Monitor 可执行文件可能的位置，按优先级排序。
//
//   - dir：安装包里 exe 与主程序平级
//   - dir/desktop/bin：开发态桌面端从 desktop/bin 运行，Monitor 由
//     go build -o bin/ 产出到同一处
//   - 仓库根：仅在 desktop/bin 开发目录下回溯到仓库根
func monitorCandidates(dir string) []string {
	name := "fast-https-monitor"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	paths := []string{filepath.Join(abs, name), filepath.Join(abs, "desktop", "bin", name)}
	if strings.EqualFold(filepath.Base(abs), "bin") && strings.EqualFold(filepath.Base(filepath.Dir(abs)), "desktop") {
		paths = append(paths, filepath.Join(abs, "..", "..", name))
	}
	return paths
}

// monitorBinaryFor 返回实际存在的那个 Monitor 路径，找不到时退回 dir 下的默认位置。
func monitorBinaryFor(dir string) string {
	for _, p := range monitorCandidates(dir) {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return MonitorBinary(dir)
}

// StartMonitor 用于显式启动，服务联动时由同一把实例锁串行化。
func StartMonitor(dir string) error {
	if !MonitorInstalled(dir) {
		return fmt.Errorf("未找到 Monitor 程序")
	}
	unlock, err := sessionLock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := settingsFor(dir, 0, false, "")
	if err != nil {
		return err
	}
	return ensureMonitor(dir, m)
}

// 启动服务后再启动采集程序。监控失败不回滚已经就绪的网站。
func StartServerWithMonitor(dir string) (string, error) {
	unlock, err := sessionLock(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	if pid, _ := readPID(dir); processPresent(pid) {
		return "", fmt.Errorf("已有服务进程，请重新检查本机实例")
	}
	msg, err := StartServer(dir)
	if err != nil {
		return msg, err
	}
	if !WaitServerRunning(dir, 8*time.Second) {
		return "", fmt.Errorf("未确认服务启动，请检查监听端口及日志")
	}
	if err := resumeWorkers(dir, false); err != nil {
		return "", fmt.Errorf("网站已启动，智能运维未就绪，请在智能运维页重新检查：%w", err)
	}
	return msg, nil
}

func resumeWorkers(dir string, wasRunning bool) error {
	if !MonitorInstalled(dir) {
		return nil
	}
	m, err := settingsFor(dir, 0, false, "")
	if err != nil {
		return err
	}
	var s = AgentPanel{Base: dir}
	s.checkServer()
	if s.Server != "managed" {
		return fmt.Errorf("无法核实本实例的运行接口")
	}
	if err := ensureMonitor(dir, m); err != nil {
		return err
	}
	if m.Auto || wasRunning {
		return startAgent(dir)
	}
	return nil
}

// 在停止网站前先确认属于本实例的 Agent 与 Monitor 都已退出。
func stopInstance(dir string) (string, error) {
	pid, owned := readPID(dir)
	if !processPresent(pid) {
		pid = 0
		// 崩溃后的守护重试间隙没有 PID 文件，此时不能宣布服务已停。
		for _, p := range GetProcessesByName(filepath.Base(ServerBinary(dir))) {
			if strings.EqualFold(p.Path, ServerBinary(dir)) && processPresent(int(p.Pid)) {
				return "", fmt.Errorf("服务进程仍在但无法核实 PID，可能正在重启。请稍后重新检查")
			}
		}
	}
	if pid > 0 {
		if _, err := processStamp(pid, ServerBinary(dir)); err != nil || !owned {
			return "", fmt.Errorf("无法确认服务归属，请通过原托管程序停止服务")
		}
	}
	if s := InspectAgent(dir); s.Agent == "external" || s.Monitor == "external" {
		return "", fmt.Errorf("检测到外部托管的 Agent 或 Monitor，请先在原托管程序中暂停恢复并停止采集")
	}
	for _, kind := range []string{"agent", "monitor"} {
		if err := stopWorker(dir, kind); err != nil {
			return "", err
		}
	}
	if pid == 0 {
		if ServerRunning(dir) {
			return "", fmt.Errorf("服务仍在运行，无法核实 PID")
		}
		return "服务未运行", nil
	}
	return StopServer(dir)
}

func StopServerWithMonitor(dir string) (string, error) {
	unlock, err := sessionLock(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	return stopInstance(dir)
}

func RestartInstance(dir string) (string, error) {
	unlock, err := sessionLock(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	state, _ := workerState(dir, "agent")
	if _, err := stopInstance(dir); err != nil {
		return "", fmt.Errorf("重载失败：%w", err)
	}
	if _, err := StartServer(dir); err != nil {
		return "", fmt.Errorf("服务已停止，启动失败：%w", err)
	}
	if !WaitServerRunning(dir, 8*time.Second) {
		return "", fmt.Errorf("尚未确认服务恢复，请检查服务与采集状态")
	}
	if err := resumeWorkers(dir, state == "managed"); err != nil {
		return "", fmt.Errorf("网站已重启，监控未恢复，请在智能运维页重新检查：%w", err)
	}
	return "已重启服务，新配置已生效", nil
}
