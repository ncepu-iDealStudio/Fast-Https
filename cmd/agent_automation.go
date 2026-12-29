package cmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"fast-https/cmd/internal/cli"
	"fast-https/config"
	"fast-https/management/agentview"
	"fast-https/management/rtclient"

	"github.com/spf13/cobra"
)

func newAgentPermissionsCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "permissions",
		Short:        cli.T("按能力查看或设置 Agent 授权预设与分项开关", "inspect or configure per-capability Agent permissions and presets"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.PersistentFlags().String("agent-config", "", cli.T("Agent 配置文件路径（默认 agent.json）", "path to agent.json"))
	root.AddCommand(newAgentPermissionsShowCmd(), newAgentPermissionsSetCmd())
	return root
}

func newAgentPermissionsShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "show",
		Short:        cli.T("查看当前按能力授权状态、配置来源与进行中的临时策略", "show effective per-capability permissions, sources, and active temporary adjustments"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.permissions.show"
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			dir := resolvedAgentDir(cmd)
			perm, err := agentview.ReadPermissions(cfgPath)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			status, _ := agentview.ReadStatus(dir)
			perm.ApplySession(status.DesktopSession)
			activeAdj, err := agentview.ActiveAdjustments(dir)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: "cannot verify active adjustments: " + err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{
					"permissions":        perm,
					"active_adjustments": activeAdj,
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "preset=%s emergency_paused=%t paused_by_environment=%t desktop_session=%t source=%s active_adjustments=%d\n",
				perm.Preset, perm.EmergencyPaused, perm.PausedByEnvironment, perm.DesktopSession, perm.ConfigSource, len(activeAdj))
			return nil
		},
	}
}

func newAgentPermissionsSetCmd() *cobra.Command {
	var preset, allowManual, autoHang, autoRate, autoRevoke, autoDryRun string
	var healthPort, minRate, maxRate, maxDuration, cooldown, maxPerHour int
	c := &cobra.Command{
		Use:          "set",
		Short:        cli.T("更新能力授权预设或单项开关（模式切换不批量放开未验证操作）", "update permission preset or individual toggles (never bulk-enables unverified actions)"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.permissions.set"
			yes, _ := cmd.Flags().GetBool("yes")
			if !yes {
				return cli.UsageError(errors.New("--yes is required"))
			}
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			dir := resolvedAgentDir(cmd)
			var patch agentview.PermissionsPatch
			if cmd.Flags().Changed("preset") {
				v := strings.TrimSpace(preset)
				patch.Preset = &v
			}
			if cmd.Flags().Changed("allow-manual-adjustment") {
				b, err := parseBoolFlag(allowManual, "--allow-manual-adjustment")
				if err != nil {
					return cli.UsageError(err)
				}
				patch.AllowManualAdjustment = &b
			}
			if cmd.Flags().Changed("auto-restart-hang") {
				b, err := parseBoolFlag(autoHang, "--auto-restart-hang")
				if err != nil {
					return cli.UsageError(err)
				}
				patch.AutoRestartHang = &b
			}
			if cmd.Flags().Changed("health-port") {
				v := healthPort
				patch.HealthPort = &v
			}
			if cmd.Flags().Changed("auto-rate-limit") {
				b, err := parseBoolFlag(autoRate, "--auto-rate-limit")
				if err != nil {
					return cli.UsageError(err)
				}
				patch.AutoRateLimit = &b
			}
			if cmd.Flags().Changed("auto-revoke-rate-limit") {
				b, err := parseBoolFlag(autoRevoke, "--auto-revoke-rate-limit")
				if err != nil {
					return cli.UsageError(err)
				}
				patch.AutoRevokeRateLimit = &b
			}
			if cmd.Flags().Changed("auto-dry-run") {
				b, err := parseBoolFlag(autoDryRun, "--auto-dry-run")
				if err != nil {
					return cli.UsageError(err)
				}
				patch.AutoAdjustmentDryRun = &b
			}
			if cmd.Flags().Changed("min-rate") {
				v := minRate
				patch.MinRate = &v
			}
			if cmd.Flags().Changed("max-rate") {
				v := maxRate
				patch.MaxRate = &v
			}
			if cmd.Flags().Changed("max-duration") {
				v := maxDuration
				patch.MaxDurationSecs = &v
			}
			if cmd.Flags().Changed("cooldown") {
				v := cooldown
				patch.CooldownSecs = &v
			}
			if cmd.Flags().Changed("max-per-hour") {
				v := maxPerHour
				patch.MaxExecPerHour = &v
			}

			perm, err := agentview.SavePermissions(cfgPath, patch)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			recordAutomationAudit(dir, "permissions_updated", map[string]any{
				"preset":                  perm.Preset,
				"allow_manual_adjustment": perm.AllowManualAdjustment,
				"auto_restart_hang":       perm.AutoRestartHang,
				"health_port":             perm.HealthPort,
				"auto_rate_limit":         perm.AutoRateLimit,
				"auto_revoke_rate_limit":  perm.AutoRevokeRateLimit,
				"auto_adjustment_dry_run": perm.AutoAdjustmentDryRun,
				"actor":                   "cli",
			})
			status, _ := agentview.ReadStatus(dir)
			perm.ApplySession(status.DesktopSession)
			activeAdj, err := agentview.ActiveAdjustments(dir)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: "cannot verify active adjustments: " + err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{
					"permissions":        perm,
					"active_adjustments": activeAdj,
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "permissions saved: preset=%s active_adjustments=%d\n", perm.Preset, len(activeAdj))
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&preset, "preset", "", cli.T("授权预设：read_only | manual_approval | controlled_auto", "preset: read_only | manual_approval | controlled_auto"))
	f.StringVar(&allowManual, "allow-manual-adjustment", "", cli.T("是否允许人工批准临时限流（true|false）", "allow manual rate-limit approval (true|false)"))
	f.StringVar(&autoHang, "auto-restart-hang", "", cli.T("是否启用卡死自动重启（true|false）", "enable hang auto-restart (true|false)"))
	f.IntVar(&healthPort, "health-port", 0, cli.T("独立静态健康检查端口（1..65535，不可为 9088/9089）", "independent static health port (1..65535, not 9088/9089)"))
	f.StringVar(&autoRate, "auto-rate-limit", "", cli.T("是否演练临时限流（true|false，仅审计）", "simulate temporary rate limits (true|false, audit only)"))
	f.StringVar(&autoRevoke, "auto-revoke-rate-limit", "", cli.T("是否演练限流撤销（true|false，仅审计）", "simulate rate-limit revocation (true|false, audit only)"))
	f.StringVar(&autoDryRun, "auto-dry-run", "", cli.T("只支持 true，实际应用与撤销需人工确认", "only true is supported; apply and revoke require manual confirmation"))
	f.IntVar(&minRate, "min-rate", 5, cli.T("自动限流下限（req/s per IP）", "auto rate-limit minimum (req/s per IP)"))
	f.IntVar(&maxRate, "max-rate", 5000, cli.T("自动限流上限（req/s per IP）", "auto rate-limit maximum (req/s per IP)"))
	f.IntVar(&maxDuration, "max-duration", 900, cli.T("自动限流最长持续秒数（60..3600）", "auto rate-limit max duration seconds (60..3600)"))
	f.IntVar(&cooldown, "cooldown", 600, cli.T("自动限流冷却秒数（60..86400）", "auto rate-limit cooldown seconds (60..86400)"))
	f.IntVar(&maxPerHour, "max-per-hour", 2, cli.T("每小时最多自动调节次数（1..12）", "max auto adjustments per hour (1..12)"))
	f.Bool("yes", false, cli.T("确认保存授权配置", "confirm saving permission settings"))
	return c
}

// RecoveryCheckItem 是 9F.2 模拟恢复检查清单中的单项结果。
type RecoveryCheckItem struct {
	ID          string `json:"id"`
	Passed      bool   `json:"passed"`
	Detail      string `json:"detail"`
	Remediation string `json:"remediation,omitempty"`
}

func newAgentRecoveryCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "recovery",
		Short:        cli.T("查看卡死恢复状态或运行只读恢复检查清单（零真实重启）", "inspect hang recovery state or run read-only recovery checklist (zero real restarts)"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.PersistentFlags().String("agent-config", "", cli.T("Agent 配置文件路径（默认 agent.json）", "path to agent.json"))
	root.AddCommand(newAgentRecoveryStatusCmd(), newAgentRecoveryCheckCmd())
	return root
}

func newAgentRecoveryStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "status",
		Short:        cli.T("查看卡死恢复状态、冷却倒计时与四类隔离检测通道", "show hang recovery status, cooldown timer, and 4 isolated evidence channels"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.recovery.status"
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			dir := resolvedAgentDir(cmd)
			st, err := agentview.ReadRecoveryStatus(dir, cfgPath, time.Now().UTC())
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, st, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "auto_restart_hang=%t desktop_session=%t health_port=%d baseline=%t cooldown=%ds attempts=%d\n",
				st.AutoRestartHang, st.DesktopSession, st.HealthPort, st.BaselineVerified, st.CooldownRemainingSeconds, len(st.RecentAttempts))
			return nil
		},
	}
}

func newAgentRecoveryCheckCmd() *cobra.Command {
	c := &cobra.Command{
		Use:          "check",
		Short:        cli.T("执行只读卡死恢复模拟检查清单（真实重启次数恒为 0）", "run read-only recovery checklist simulation (real restarts always 0)"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.recovery.check"
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			serverCfg, _ := cmd.Flags().GetString("config")
			if serverCfg == "" {
				serverCfg = config.CONFIG_FILE_PATH
			}
			dir := resolvedAgentDir(cmd)
			now := time.Now().UTC()
			perm, err := agentview.ReadPermissions(cfgPath)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			recStatus, err := agentview.ReadRecoveryStatus(dir, cfgPath, now)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}

			checks := []RecoveryCheckItem{}
			prohibited := []string{}

			// 1. 独立静态健康页
			portValid := perm.HealthPort >= 1 && perm.HealthPort <= 65535 && perm.HealthPort != 9088 && perm.HealthPort != 9089
			probeOK := false
			probeDetail := "未配置合法独立 health_port"
			if portValid {
				probeOK, probeDetail = checkStaticHealthPageReadOnly(perm.HealthPort)
			}
			checks = append(checks, RecoveryCheckItem{
				ID:          "independent_static_health",
				Passed:      portValid && probeOK,
				Detail:      probeDetail,
				Remediation: "配置一个独立非 9088/9089 的 HTTP 端口提供 /fast-https-health.txt（返回 200 及正文 fast-https-ok）",
			})
			if !portValid || !probeOK {
				prohibited = append(prohibited, "独立静态健康页未就绪")
			}

			// 2. 本机管理接口 /runtime
			snap, rtErr := rtclient.Default().Get(context.Background())
			rtOK := rtErr == nil && snap.Server.State == "running" && snap.Server.PID > 0
			rtDetail := "本机 GET /runtime 不可达或未处于 running 状态"
			if rtOK {
				rtDetail = fmt.Sprintf("GET /runtime 正常（PID %d · gen %d）", snap.Server.PID, snap.Server.ConfigGeneration)
			}
			checks = append(checks, RecoveryCheckItem{
				ID:          "local_runtime_endpoint",
				Passed:      rtOK,
				Detail:      rtDetail,
				Remediation: "确认 fast-https 服务正在运行且本机 127.0.0.1:9088/runtime 可访问",
			})
			if !rtOK {
				prohibited = append(prohibited, "本机 /runtime 接口不可用")
			}

			// 3. 托管权限与进程身份
			pidOK := false
			pidDetail := "未找到有效 PID 文件或与当前进程不匹配"
			if raw, perr := os.ReadFile(config.PID_FILE); perr == nil {
				var pidDoc struct{ PID int }
				if json.Unmarshal(raw, &pidDoc) == nil && pidDoc.PID > 0 {
					if !rtOK || pidDoc.PID == snap.Server.PID {
						pidOK = true
						pidDetail = fmt.Sprintf("PID 文件核验通过（PID %d，托管模式：%s）", pidDoc.PID, supervisorLabel())
					} else {
						pidDetail = fmt.Sprintf("PID 文件（%d）与运行中实例（%d）不一致", pidDoc.PID, snap.Server.PID)
					}
				}
			}
			checks = append(checks, RecoveryCheckItem{
				ID:          "supervisor_and_identity",
				Passed:      pidOK,
				Detail:      pidDetail,
				Remediation: "使用受管守护模式（Windows watchdog 或 Linux systemd）启动 fast-https，确保 PID 文件与进程身份一致",
			})
			if !pidOK {
				prohibited = append(prohibited, "托管进程身份未核验通过")
			}

			// 4. 配置只读校验
			cfgErr := config.ValidateConfigFile(serverCfg)
			cfgOK := cfgErr == nil
			cfgDetail := "当前主配置校验通过"
			if !cfgOK {
				cfgDetail = "主配置校验未通过：" + cfgErr.Error()
				prohibited = append(prohibited, "当前主配置校验未通过，禁止自动重启")
			}
			checks = append(checks, RecoveryCheckItem{
				ID:          "config_validation",
				Passed:      cfgOK,
				Detail:      cfgDetail,
				Remediation: "先执行 fast-https config validate 修复配置错误",
			})

			// 5. 健康基线与采样周期
			checks = append(checks, RecoveryCheckItem{
				ID:          "health_baseline",
				Passed:      recStatus.BaselineVerified,
				Detail:      fmt.Sprintf("双通道健康基线=%t，冷却余时=%ds", recStatus.BaselineVerified, recStatus.CooldownRemainingSeconds),
				Remediation: "保持 Monitor（采样间隔 1s..30s）与 Agent 常驻运行以建立有效基线",
			})
			if !recStatus.BaselineVerified {
				prohibited = append(prohibited, "尚未建立双通道健康基线")
			}

			// 6. 授权、维护期与紧急停用守卫
			guardOK := recStatus.AutoRestartHang && !perm.EmergencyPaused && !recStatus.MaintenanceBlocked
			guardDetail := "已开启卡死恢复授权，且未处于维护期或紧急停用状态"
			if recStatus.DesktopSession {
				guardDetail = "桌面托管会话只读，已保存的卡死恢复授权在本会话中不生效"
				prohibited = append(prohibited, guardDetail)
			} else if !perm.AutoRestartHang {
				guardDetail = "auto_restart_hang 当前为关闭状态（默认安全关闭）"
				prohibited = append(prohibited, "尚未显式开启卡死恢复授权")
			} else if perm.EmergencyPaused {
				guardDetail = "紧急停用已激活，所有自动重启均被拦截"
				prohibited = append(prohibited, "紧急停用已开启")
			} else if recStatus.MaintenanceBlocked {
				guardDetail = "计划维护生效中或退出后待复核，禁止重启"
				prohibited = append(prohibited, "计划维护拦截中")
			}
			checks = append(checks, RecoveryCheckItem{
				ID:          "authorization_and_guards",
				Passed:      guardOK,
				Detail:      guardDetail,
				Remediation: "在「权限与自动化」中显式开启卡死恢复，并确认维护期与紧急停用已解除",
			})

			ready := len(prohibited) == 0
			res := map[string]any{
				"real_restarts":           0, // 9F.2 模拟检查真实重启次数必须恒为 0
				"ready_for_hang_recovery": ready,
				"checks":                  checks,
				"prohibited_reasons":      prohibited,
				"crash_supervisor_note":   recStatus.CrashSupervisorNote,
				"hang_recovery_note":      recStatus.HangRecoveryNote,
				"disconnect_warning":      recStatus.DisconnectWarning,
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, res, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "recovery check (real_restarts=0): ready=%t prohibited=%d\n", ready, len(prohibited))
			return nil
		},
	}
	cli.AddConfigFlag(c)
	return c
}

func checkStaticHealthPageReadOnly(port int) (bool, string) {
	url := fmt.Sprintf("http://127.0.0.1:%d/fast-https-health.txt", port)
	client := &http.Client{
		Timeout: time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(url)
	if err != nil {
		return false, fmt.Sprintf("端口 %d 静态探针不可达：%v", port, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 65))
	if resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == "fast-https-ok" {
		return true, fmt.Sprintf("端口 %d 静态健康页返回 200 fast-https-ok", port)
	}
	return false, fmt.Sprintf("端口 %d 响应不符合约定（HTTP %d）", port, resp.StatusCode)
}

func supervisorLabel() string {
	if runtime.GOOS == "windows" {
		return "Windows watchdog"
	}
	return "Linux systemd"
}

func newAgentMaintenanceCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "maintenance",
		Short:        cli.T("管理计划维护窗口（自动暂停恢复与调节，退出前强制复核）", "manage planned maintenance windows (pauses recovery/adjustments with post-check on exit)"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.PersistentFlags().String("agent-config", "", cli.T("Agent 配置文件路径（默认 agent.json）", "path to agent.json"))
	root.AddCommand(newAgentMaintenanceStatusCmd(), newAgentMaintenanceStartCmd(), newAgentMaintenanceEndCmd())
	return root
}

func newAgentMaintenanceStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "status",
		Short:        cli.T("查询当前计划维护状态与历史记录", "show current planned maintenance window and history"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.maintenance.status"
			dir := resolvedAgentDir(cmd)
			st, err := agentview.ReadMaintenanceStatus(dir, time.Now().UTC())
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, st, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "active=%t pending_recheck=%t automation_paused=%t\n", st.Active, st.PendingRecheck, st.AutomationPaused)
			return nil
		},
	}
}

func newAgentMaintenanceStartCmd() *cobra.Command {
	var target, reason, notifyScope string
	var durationMinutes int
	c := &cobra.Command{
		Use:          "start",
		Short:        cli.T("进入计划维护窗口（核实暂停恢复与调节后生效）", "start a planned maintenance window after verifying recovery/adjustment pause"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.maintenance.start"
			yes, _ := cmd.Flags().GetBool("yes")
			if !yes {
				return cli.UsageError(errors.New("--yes is required"))
			}
			target = strings.TrimSpace(target)
			reason = strings.TrimSpace(reason)
			notifyScope = strings.TrimSpace(notifyScope)
			if target == "" || reason == "" {
				return cli.UsageError(errors.New("--target and --reason are required"))
			}
			if durationMinutes < 1 || durationMinutes > 1440 {
				return cli.UsageError(errors.New("--duration-minutes must be 1..1440"))
			}
			switch notifyScope {
			case "suppress_non_critical", "suppress_all", "record_only":
			default:
				return cli.UsageError(errors.New("--notify-scope must be suppress_non_critical, suppress_all, or record_only"))
			}

			dir := resolvedAgentDir(cmd)
			db, err := openAgentWritableDB(dir, command)
			if err != nil {
				return err
			}
			defer db.Close()
			if err := agentview.EnsureMaintenanceTable(db); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}

			now := time.Now().UTC()
			id := "mnt_" + randomHex(6)
			at := now.Format(time.RFC3339)
			endsAt := now.Add(time.Duration(durationMinutes) * time.Minute).Format(time.RFC3339)

			tx, err := db.Begin()
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			defer tx.Rollback()
			res, err := tx.Exec(`
INSERT INTO agent_maintenance (
  maintenance_id, status, target, reason, notify_scope, started_at, ends_at, actor, pause_verified, post_check_json, created_at, updated_at
)
SELECT ?, 'active', ?, ?, ?, ?, ?, 'cli', 1, '{}', ?, ?
WHERE NOT EXISTS (SELECT 1 FROM agent_maintenance WHERE status IN ('active','pending_recheck'))`,
				id, target, reason, notifyScope, at, endsAt, at, at)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if n, err := res.RowsAffected(); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			} else if n == 0 {
				return &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "an active maintenance window is already running"}
			}
			if err := insertAdjustmentAudit(tx, at, "", "maintenance_started", map[string]any{
				"maintenance_id": id,
				"target":         target,
				"reason":         reason,
				"notify_scope":   notifyScope,
				"ends_at":        endsAt,
				"pause_verified": true,
				"actor":          "cli",
			}); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if err := tx.Commit(); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			st, _ := agentview.ReadMaintenanceStatus(dir, now)
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, st, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "maintenance %s active until %s\n", id, endsAt)
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&target, "target", "instance", cli.T("维护对象：instance | site:<key> | upstream:<addr>", "maintenance target: instance | site:<key> | upstream:<addr>"))
	f.StringVar(&reason, "reason", "", cli.T("维护原因说明", "maintenance reason"))
	f.IntVar(&durationMinutes, "duration-minutes", 30, cli.T("计划维护时长（分钟，1..1440）", "planned duration in minutes (1..1440)"))
	f.StringVar(&notifyScope, "notify-scope", "suppress_non_critical", cli.T("通知范围：suppress_non_critical | suppress_all | record_only", "notification scope"))
	f.Bool("yes", false, cli.T("确认进入维护模式", "confirm starting maintenance mode"))
	return c
}

func newAgentMaintenanceEndCmd() *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:          "end",
		Short:        cli.T("退出计划维护并核对服务意图、实例、基线与未撤销策略", "end maintenance after checking service intent, instance, baseline, and unrevoked adjustments"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.maintenance.end"
			yes, _ := cmd.Flags().GetBool("yes")
			if !yes {
				return cli.UsageError(errors.New("--yes is required"))
			}
			dir := resolvedAgentDir(cmd)
			now := time.Now().UTC()
			cur, err := agentview.ReadMaintenanceStatus(dir, now)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if cur.Current == nil {
				return &cli.CLIError{Command: command, Code: cli.CodeNotFound, Message: "no active or pending-recheck maintenance window"}
			}

			// 9F.3: 退出维护前核对服务意图/运行实例、未撤销策略与基线；绝不自动拉起已手动停止的服务！
			snap, rtErr := rtclient.Default().Get(context.Background())
			serverRunning := rtErr == nil && snap.Server.State == "running" && snap.Server.PID > 0
			activeAdj, err := agentview.ActiveAdjustments(dir)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: "cannot verify active adjustments: " + err.Error(), Cause: err}
			}
			unmet := []string{}
			if !serverRunning {
				unmet = append(unmet, "server_not_running: 服务当前未运行（手动停服不会随维护结束自动启动）")
			}
			if len(activeAdj) > 0 {
				unmet = append(unmet, fmt.Sprintf("unrevoked_adjustments: 存在 %d 项未撤销的临时调节策略", len(activeAdj)))
			}
			postCheck := map[string]any{
				"checked_at":         now.Format(time.RFC3339),
				"server_running":     serverRunning,
				"server_pid":         snap.Server.PID,
				"server_started_at":  snap.Server.StartedAt,
				"active_adjustments": len(activeAdj),
				"unmet_conditions":   unmet,
				"passed":             len(unmet) == 0,
				"forced":             force,
			}
			pcRaw, _ := json.Marshal(postCheck)

			db, err := openAgentWritableDB(dir, command)
			if err != nil {
				return err
			}
			defer db.Close()
			if err := agentview.EnsureMaintenanceTable(db); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}

			nextStatus := "ended"
			endedAt := now.Format(time.RFC3339)
			auditKind := "maintenance_ended"
			if len(unmet) > 0 && !force {
				nextStatus = "pending_recheck"
				endedAt = ""
				auditKind = "maintenance_recheck_pending"
			}
			tx, err := db.Begin()
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			defer tx.Rollback()
			if _, err := tx.Exec(`
UPDATE agent_maintenance
SET status=?, ended_at=?, post_check_json=?, updated_at=?
WHERE maintenance_id=?`,
				nextStatus, endedAt, string(pcRaw), now.Format(time.RFC3339), cur.Current.MaintenanceID); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if err := insertAdjustmentAudit(tx, now.Format(time.RFC3339), "", auditKind, map[string]any{
				"maintenance_id": cur.Current.MaintenanceID,
				"status":         nextStatus,
				"post_check":     postCheck,
				"actor":          "cli",
			}); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			if err := tx.Commit(); err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}

			updated, _ := agentview.ReadMaintenanceStatus(dir, now)
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{
					"maintenance": updated,
					"post_check":  postCheck,
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "maintenance %s -> %s (unmet=%d)\n", cur.Current.MaintenanceID, nextStatus, len(unmet))
			return nil
		},
	}
	c.Flags().BoolVar(&force, "force", false, cli.T("确认已知晓未满足复核项并强制结束维护", "acknowledge unmet checks and force end maintenance"))
	c.Flags().Bool("yes", false, cli.T("确认退出维护模式", "confirm ending maintenance mode"))
	return c
}

func newAgentAutomationCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "automation",
		Short:        cli.T("查看受控自动化总览或执行紧急暂停/恢复", "inspect automation overview or trigger emergency pause/resume"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.PersistentFlags().String("agent-config", "", cli.T("Agent 配置文件路径（默认 agent.json）", "path to agent.json"))
	root.AddCommand(newAgentAutomationStatusCmd(), newAgentAutomationPauseCmd(true), newAgentAutomationPauseCmd(false))
	return root
}

func newAgentAutomationStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "status",
		Short:        cli.T("统一查看权限、计划维护、卡死恢复与进行中策略", "show unified permissions, maintenance, recovery, and active policies"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			const command = "agent.automation.status"
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			dir := resolvedAgentDir(cmd)
			now := time.Now().UTC()
			perm, err := agentview.ReadPermissions(cfgPath)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
			}
			mnt, err := agentview.ReadMaintenanceStatus(dir, now)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			rec, err := agentview.ReadRecoveryStatus(dir, cfgPath, now)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: err.Error(), Cause: err}
			}
			perm.ApplySession(rec.DesktopSession)
			activeAdj, err := agentview.ActiveAdjustments(dir)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: "cannot verify active adjustments: " + err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{
					"permissions":        perm,
					"maintenance":        mnt,
					"recovery":           rec,
					"active_adjustments": activeAdj,
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "preset=%s emergency_paused=%t paused_by_environment=%t desktop_session=%t maintenance=%t active_adjustments=%d\n",
				perm.Preset, perm.EmergencyPaused, perm.PausedByEnvironment, perm.DesktopSession, mnt.AutomationPaused, len(activeAdj))
			return nil
		},
	}
}

func newAgentAutomationPauseCmd(pause bool) *cobra.Command {
	use, short, command := "resume", cli.T("解除紧急暂停并恢复已授权的自动操作", "lift emergency pause and resume authorized automation"), "agent.automation.resume"
	if pause {
		use, short, command = "pause", cli.T("紧急暂停全部自动恢复与自动调节（保留审计与未撤销策略清单）", "emergency pause all automatic recovery and adjustments (preserves audit and lists active policies)"), "agent.automation.pause"
	}
	c := &cobra.Command{
		Use:          use,
		Short:        short,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			yes, _ := cmd.Flags().GetBool("yes")
			if !yes {
				return cli.UsageError(errors.New("--yes is required"))
			}
			cfgPath, _ := cmd.Flags().GetString("agent-config")
			dir := resolvedAgentDir(cmd)
			p := pause
			perm, err := agentview.SavePermissions(cfgPath, agentview.PermissionsPatch{EmergencyPaused: &p})
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeOperationFailed, Message: err.Error(), Cause: err}
			}
			kind := "emergency_resumed"
			if pause {
				kind = "emergency_paused"
			}
			recordAutomationAudit(dir, kind, map[string]any{
				"emergency_paused": pause,
				"actor":            "cli",
			})
			status, _ := agentview.ReadStatus(dir)
			perm.ApplySession(status.DesktopSession)
			activeAdj, err := agentview.ActiveAdjustments(dir)
			if err != nil {
				return &cli.CLIError{Command: command, Code: cli.CodeInternal, Message: "cannot verify active adjustments: " + err.Error(), Cause: err}
			}
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, command, map[string]any{
					"permissions":              perm,
					"active_adjustments":       activeAdj,
					"external_supervisor_note": "外部守护程序（Windows watchdog / Linux systemd）的进程崩溃重启独立于 Agent，请按需在系统服务中检查",
					"manual_recovery_steps": []string{
						"1. 在「优化建议」或运行 fast-https agent adjustments revoke <id> --yes 手工撤销仍在生效的临时限流",
						"2. 运行 fast-https agent adjustments reconcile --yes 核对执行中或中断项",
						"3. 确认服务稳定后再决定是否解除紧急暂停",
					},
				}, nil)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "emergency_paused=%t active_adjustments=%d\n", perm.EmergencyPaused, len(activeAdj))
			return nil
		},
	}
	c.Flags().Bool("yes", false, cli.T("确认执行该操作", "confirm this action"))
	return c
}

func recordAutomationAudit(dir, kind string, payload map[string]any) {
	db, err := openAgentWritableDB(dir, kind)
	if err != nil {
		return
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return
	}
	if insertAdjustmentAudit(tx, time.Now().UTC().Format(time.RFC3339), "", kind, payload) == nil {
		_ = tx.Commit()
	} else {
		_ = tx.Rollback()
	}
}

func parseBoolFlag(raw, name string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "on":
		return true, nil
	case "false", "0", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be true or false", name)
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
