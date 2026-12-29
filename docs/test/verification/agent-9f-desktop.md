# 任务 9F（维护模式、恢复设置与受控自动化）验证记录

## 1. 实现范围与改动摘要

- **Agent 维护窗口与受控自动化守卫（9F.3 / 9F.5 / 9F.6 / 9F.7）**
  - `agent/automation.go`（schema v15 `agent_maintenance`）与 `agent/config.go`：新增 `permission_preset`、`emergency_paused`、`auto_rate_limit`、`auto_revoke_rate_limit`、`auto_adjustment_dry_run`（默认 `true`）及受控参数边界；实现 `maintenanceBlockState`（到期自动转 `pending_recheck` 保持暂停）与 `EvaluateAutoAdjustment`（覆盖临时限流、恶化回退、压力解除撤销与到期撤销的严格边界、冷却、每小时上限与停止条件）。
  - `agent/hang.go`：在 `handleHang` 前置拦截维护期与紧急停用，维护期清空健康基线，确保退出维护后须重新获取有效样本，绝不把维护期间累计的失败直接转为重启。
- **管理视图与 CLI（9F.1–9F.7）**
  - `management/agentview/automation.go`：提供 `ReadPermissions`/`SavePermissions`（切换 `controlled_auto` 绝不批量放开未验证或自动开关）、`ReadMaintenanceStatus` 与 `ReadRecoveryStatus`（含四类隔离证据通道、冷却倒计时与最近尝试）。
  - `cmd/agent_automation.go`：新增 `fast-https agent permissions show|set`、`agent recovery status|check`（只读模拟检查，`real_restarts` 恒为 `0`）、`agent maintenance status|start|end`（退出强制复核运行实例与未撤销策略，绝不自动启动手动停服实例）及 `agent automation status|pause|resume`。
  - `cmd/agent_adjustment.go`：在预览与批准前联动核查 `agent_maintenance` 状态，维护期内调节写入次数恒为 `0`。
- **桌面端 UI（9F.1–9F.7）**
  - 新增 `desktop/frontend/src/views/agent/automation.ts`、`PermissionSettings.vue`、`RecoverySettings.vue` 与单测 `agent-automation.test.mjs`，接入 `views/agent/index.vue`「维护与权限」页签（含维护/紧急暂停状态角标），补齐中英文各 115 个 i18n 键且保持零原生 `<select>`。

## 2. 自动化验证结果

| 验证项 | 命令 | 结果 |
| --- | --- | --- |
| 维护期/待复核/紧急停用零重启、后端全挂本机探针正常零重启、9F.5 全部负向守卫 | `go test ./agent/...` | 通过 |
| 预设切换不批量放开未验证能力、独立健康端口校验、维护到期转 `pending_recheck` | `go test ./management/agentview` | 通过 |
| 维护期拦截调节零写入、手动停服退出保持 `pending_recheck`、`recovery check` 零重启与紧急暂停 | `go test ./cmd` | 通过 |
| 全量 Go 构建、双布局 vet、文档与打包/分层守卫 | `go build ./... && go vet ./... && go vet -tags=rpm ./... && go test ./tools/manpage ./tools/docgen ./tests/arch ./tests/packaging` | 通过 |
| 桌面端 Go 模块 | `cd desktop && go build ./... && go test ./internal/...` | 通过 |
| 前端 i18n、单测、类型与构建 | `i18n-check`（1,437 键一致）、22/22 单测、`vue-tsc --noEmit`、`vite build` | 通过 |

## 3. 2026-12-28 真实进程 Windows 恢复清单、隔离通道与维护退出实机复核

使用真实编译出的 `fast-https.exe` + `fast-https-monitor.exe` + `fast-https-agent.exe` 完成实机联调并通过 `go test -race`（GCC 16.2.0）：

- **只读恢复检查清单（零重启）**：针对独立静态健康端口 `18089`（`/fast-https-health.txt` 返回 `200 fast-https-ok`）运行 `agent recovery check --json`，实测 `real_restarts=0`，`independent_static_health`、`local_runtime_endpoint`、`supervisor_and_identity`、`config_validation` 均通过。
- **四通道隔离验证**：同时将后端甲（19101）与后端乙（19102）全部切为 503 故障，连续请求 `/api/outage` 期间本机静态健康页保持 `200 fast-https-ok`，运行中 `fast-https.exe` PID 全程未变（**0 次误重启**）。
- **计划维护与手动停服保护**：执行 `agent maintenance start --yes` 后手动停止 `fast-https.exe`，再执行 `agent maintenance end --yes`；退出复核检测到服务未运行，自动转入 `pending_recheck=true` 且保持 `automation_paused=true`，**绝未自动拉起已手动停服的实例**；`agent automation pause/resume --yes` 验证通过。
- **延后说明（Linux `systemd` 暂不具备条件）**：当前开发与验收环境为无 Linux / WSL2 `systemd` 的 Windows 宿主机，Linux `systemd` 权限不足与真实进程卡死注入复演目前暂无法实现，已明确列为跨平台延后验证项，待后续接入 Linux 主机或带 `systemd` 的 CI 环境补测。
