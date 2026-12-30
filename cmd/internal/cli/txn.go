package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"fast-https/cmd/internal/procctl"
	"fast-https/config"
	"fast-https/infra/jsonc"
	"fast-https/management/operation"
	"fast-https/management/pathguard"
	"fast-https/management/rtclient"
	"fast-https/management/siteops"
	"fast-https/management/svcctl"
	"fast-https/management/txn"
	"fast-https/management/view"

	"github.com/spf13/cobra"
)

// AddConfigFlag 给需要读配置树的命令加上 --config。
func AddConfigFlag(c *cobra.Command) {
	c.Flags().String("config", config.CONFIG_FILE_PATH, T("主配置文件", "main config file"))
}

// Confirmed 报告命令是否带了 --yes。
// 只有 add/update/delete 这类会改现有配置的命令需要它；disable/enable
// 只是改名，随时可逆，不再要求确认。
func Confirmed(cmd *cobra.Command) bool {
	yes, _ := cmd.Flags().GetBool("yes")
	return yes
}

// PrintWarnings 在文本模式下把告警写到 stderr，不污染 stdout。
func PrintWarnings(w io.Writer, warnings []string) {
	for _, msg := range warnings {
		fmt.Fprintf(w, "warning: %s\n", msg)
	}
}

// PrintIndentedJSON 以两空格缩进输出 JSON，用于 dry-run 的差异预览。
func PrintIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// BannedRoots 返回站点文档根目录不允许落进去的位置：
// 配置目录自身、证书目录、状态目录与日志根目录（含主配置自定义的 log_root）。
func BannedRoots(liveMain string) []string {
	roots := []string{
		filepath.Dir(liveMain),
		config.CERT_DIR,
		ResolveStateDir(),
		config.DEFAULT_LOG_ROOT,
	}
	if raw, err := os.ReadFile(liveMain); err == nil {
		var parsed struct {
			LogRoot string `json:"log_root"`
		}
		if jsonc.Unmarshal(raw, &parsed) == nil {
			if lr := strings.TrimSpace(parsed.LogRoot); lr != "" {
				roots = append(roots, lr)
			}
		}
	}
	return roots
}

// NewTxnEngine 构造配置事务引擎：状态目录来自 --state-dir，
// reload 与健康检查都按 pid 文件判断服务是否在跑。
func NewTxnEngine(liveMain string, timeout time.Duration) *txn.Engine {
	pidPath := config.PID_FILE
	var before *rtclient.Snapshot
	wasRunning := false
	return &txn.Engine{
		State:   StateDir(),
		CertDir: resolveCertDir(liveMain),
		ServiceRunning: func() bool {
			st, _, err := procctl.InspectProcess(pidPath)
			return err == nil && st == procctl.ProcessRunning
		},
		Reloader: txn.FuncReloader(func(ctx context.Context) error {
			st, pid, err := procctl.InspectProcess(pidPath)
			if err != nil {
				return err
			}
			if st != procctl.ProcessRunning {
				wasRunning = false
				// 服务没在跑也允许提交：配置已经写到候选并切换完成，
				// 下次启动会加载，没有 reload 可做。回滚反而是错的。
				fmt.Fprintln(os.Stderr, "提示：fast-https 服务未运行，配置已写入，启动后生效")
				return nil
			}
			wasRunning = true
			before = nil
			if snap, err := rtclient.Default().Get(ctx); err == nil {
				cp := snap
				before = &cp
			}
			// Windows 上 GenerateConsoleCtrlEvent 只能发给整个控制台进程组，
			// 无法定向投递 reload 信号：硬发会打断服务进程（甚至打断发起方），
			// 用户看到的现象是「点禁用站点，服务停了」。
			// 这里改为主动重启服务让新配置生效——配置已切换完成，重启是
			// 唯一可靠的应用方式，比回滚或让服务停着都正确。
			if err := svcctl.SignalReload(pid); err != nil {
				if runtime.GOOS == "windows" {
					fmt.Fprintln(os.Stderr,
						"提示：Windows 上无法热重载，正在重启服务以应用新配置")
					if restartErr := restartService(pidPath); restartErr != nil {
						return fmt.Errorf("windows restart failed: %w", restartErr)
					}
					// 重启后 pid 必然变化，健康检查不能再按「热重载」比对
					// pid/started_at——那会误判成 recovery_required 并回滚。
					// 清空 before 让它走 WaitBasic：只验证服务在跑、端口可连。
					before = nil
					return nil
				}
				return err
			}
			return nil
		}),
		Health: txn.FuncHealth(func(ctx context.Context) error {
			st, pid, err := procctl.InspectProcess(pidPath)
			if err != nil {
				return err
			}
			if st != procctl.ProcessRunning {
				if wasRunning {
					return fmt.Errorf("service exited after reload: %w", svcctl.ErrNotRunning)
				}
				// 服务本来就没在跑，不需要健康检查。
				return nil
			}
			opts := svcctl.Options{
				ConfigPath: liveMain,
				Timeout:    timeout,
				PID:        pid,
				Snapshot: func(ctx context.Context) (rtclient.Snapshot, error) {
					return rtclient.Default().Get(ctx)
				},
			}
			if before != nil {
				_, err = svcctl.WaitRuntime(ctx, opts, *before)
				return err
			}
			_, err = svcctl.WaitBasic(ctx, opts, pid)
			return err
		}),
	}
}

// resolveCertDir 让证书目录跟随实际使用的配置文件：
// 默认配置下就是编译期的 config/cert；用 --config 指向别处时，
// 优先用配置文件旁边的 cert/，避免把别的安装目录证书写进当前状态。
func resolveCertDir(liveMain string) string {
	if liveMain == "" {
		return config.CERT_DIR
	}
	dir := filepath.Join(filepath.Dir(liveMain), "cert")
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return config.CERT_DIR
}

// restartService 定义在平台文件里：Windows 用子进程调用自身 stop/start
// 让新配置生效（无法定向投递 reload 信号）；其余平台不会被调用。
// 这样 os/exec 只出现在明确标注为「重执行自身」的文件里，
// 不会混进通用的 CLI 工具代码（arch 守卫会检查）。

// RunTxn 是站点写命令的公共入口：读 --config、按 --timeout 建上下文、
// 跑事务并输出结果。
func RunTxn(cmd *cobra.Command, id, summary string, args map[string]string, dry bool, mut func(string, []string) error) error {
	live, _ := cmd.Flags().GetString("config")
	timeout := CmdTimeout(cmd, svcctl.DefaultTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	eng := NewTxnEngine(live, timeout)
	res, err := siteops.Run(ctx, eng, siteops.RunInput{
		LiveMain:  live,
		RequestID: EnsureRequestID(cmd),
		Command:   id,
		Summary:   summary,
		DryRun:    dry,
		Args:      args,
		Mutate:    mut,
	})
	if err != nil {
		return FromSiteopsError(id, err)
	}
	return EmitTxnResult(cmd, id, res)
}

// FromSiteopsError 把 siteops 的错误转成带错误码的 CLIError。
func FromSiteopsError(id string, err error) *CLIError {
	var inv *view.InvalidError
	switch {
	case errors.Is(err, siteops.ErrUsage), errors.Is(err, pathguard.ErrPath):
		return &CLIError{Code: CodeUsage, Command: id, Message: err.Error(), Cause: err}
	case errors.Is(err, siteops.ErrConflict):
		return &CLIError{Code: CodeConflict, Command: id, Message: err.Error(), Cause: err}
	case errors.Is(err, siteops.ErrNotFound):
		return &CLIError{Code: CodeNotFound, Command: id, Message: err.Error(), Cause: err}
	case errors.Is(err, siteops.ErrNotSupported):
		return &CLIError{Code: CodeNotSupported, Command: id, Message: err.Error(), Cause: err}
	case errors.As(err, &inv):
		return &CLIError{Code: CodeConfigInvalid, Command: id, Message: err.Error(), Cause: err}
	default:
		return FromTxnError(id, err)
	}
}

// EmitTxnResult 按 --json 与是否 dry-run 输出事务结果。
func EmitTxnResult(cmd *cobra.Command, id string, res txn.Result) error {
	data := map[string]any{
		"dry_run":      res.DryRun,
		"idempotent":   res.Idempotent,
		"identical":    res.Diff.Identical,
		"changes":      res.Diff.Changes,
		"version":      res.Version,
		"rolled_back":  res.RolledBack,
		"config_state": res.ConfigState,
	}
	if id == "site.add" {
		for _, change := range res.Diff.Changes {
			if change.Op == "added" && filepath.ToSlash(filepath.Dir(change.Path)) == "conf.d" && filepath.Ext(change.Path) == ".json" {
				data["site_name"] = strings.TrimSuffix(filepath.Base(change.Path), ".json")
				break
			}
		}
	}
	if res.Operation.ID != "" {
		data["operation_id"] = res.Operation.ID
		data["status"] = res.Operation.Status
		data["result"] = res.Operation.Result
	}
	if JSONMode(cmd) {
		return EmitOK(cmd, id, data, res.Warnings)
	}
	PrintWarnings(cmd.ErrOrStderr(), res.Warnings)
	if res.DryRun {
		if res.Diff.Identical {
			fmt.Fprintln(cmd.OutOrStdout(), "dry-run: identical")
			return nil
		}
		return PrintIndentedJSON(cmd.OutOrStdout(), res.Diff)
	}
	if name, ok := data["site_name"].(string); ok {
		fmt.Fprintf(cmd.OutOrStdout(), "site_name=%s ", name)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s %s version=%s\n",
		res.Operation.ID, res.Operation.Status, res.Version)
	return nil
}

// EmitReloadResult 输出 reload 的结果。
func EmitReloadResult(cmd *cobra.Command, rec operation.Record, res svcctl.Result, idem bool) error {
	data := map[string]any{
		"dry_run":      res.DryRun,
		"idempotent":   idem,
		"verification": res.Verification,
	}
	if rec.ID != "" {
		data["operation_id"] = rec.ID
		data["status"] = rec.Status
		data["result"] = rec.Result
	}
	if res.PID != 0 {
		data["pid"] = res.PID
	}
	if JSONMode(cmd) {
		return EmitOK(cmd, "service.reload", data, nil)
	}
	if rec.ID != "" {
		fmt.Fprintf(cmd.OutOrStdout(), "operation %s %s\n", rec.ID, rec.Status)
	} else if res.DryRun {
		fmt.Fprintln(cmd.OutOrStdout(), "reload dry-run: ok")
	} else {
		fmt.Fprintln(cmd.OutOrStdout(), "reload: ok")
	}
	return nil
}
