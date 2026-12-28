# 任务 9C 验证记录（故障中心、主动健康检查与消息通知）

本轮对应[开发计划 9C.1 至 9C.10](../../develop/plans/agent-task-9-desktop-plan.md#9c)，在任务 9B 基线 `3b3ec5e` 上分三批提交落地：

- `1302151`：`management/agentview` 任务/升级归并字段扩展（兼容旧库缺列）、`agent note <task-id> --text ... --yes` 人工备注与 `agent alerts` 告警投递队列只读查询。
- `06459d1`：反向代理 `health_check` 配置模型与校验、`modules/proxy/health_probe.go` 隔离主动健康探测调度器与 `ProbeOnce` 单次手测、`/runtime` → `monitor` → `management/agentview` 独立 `active_probes` 摘要与 `fast-https upstream probe` CLI。
- `4657d36`：桌面端故障中心（`Overview.vue`、`IncidentList.vue`、`IncidentDetail.vue`、`NotificationSettings.vue`）、侧栏唯一待办角标、操作记录页 Agent 审计来源筛选与中英文双语字典同步。

## 自动化验证

在 Windows（`CGO_ENABLED=0`，无 GCC；Node v24.14.0）下执行以下检查，全部通过：

| 位置 | 命令 | 验证结果 |
| --- | --- | --- |
| 仓库根目录 | `go build ./...`、`go build -tags=rpm ./...` | 默认与 RPM 布局编译通过 |
| 仓库根目录 | `go vet ./...`、`go vet -tags=rpm ./...` | 静态检查无告警 |
| 仓库根目录 | `go test -tags=rpm -run TestPackageLayoutPaths ./config/` | RPM 路径布局通过 |
| 仓库根目录 | `go test -p 1 ./...` | 全仓库 Go 单测通过（含 `config/health_check_test.go`、`modules/proxy/health_probe_test.go`、`cmd/upstream_probe_test.go`、`cmd/agent_audit_test.go`、`tests/arch`、`tests/packaging`、`tools/docgen`、`tools/manpage`） |
| `desktop` | `go build ./...`、`go vet ./...`、`go test -count=1 ./...` | 桌面 Go 服务编译与测试通过 |
| `desktop/frontend` | `node scripts/i18n-check.mjs` | 中英文两份字典各 1,125 键，代码引用 557 键，100% 对齐 |
| `desktop/frontend` | `node --experimental-strip-types --test scripts/monitor-metrics.test.mjs scripts/agent-incidents.test.mjs` | 15/15 用例通过（覆盖角标 `incident_id` 去重、事故归并排序、过期/活跃审批约束、人工结案守卫与三类健康证据对照表） |
| `desktop/frontend` | `vue-tsc --noEmit -p tsconfig.json`、`vite build` | TypeScript 严格检查零错误，前端生产包构建通过 |

## 关键行为核实

- **主动健康探测隔离性**：`TestProbeOnceDoesNotFollowRedirectOrPollutePassiveStats`、`TestProbeOnceTLSFailureClassifiedAsTLS` 与 `TestActiveProbeSchedulerThresholdsAndStop` 确认：重定向返回 302 不跟随、超时归类 `timeout`、自签证书严格校验归类 `tls`、关闭后不再发起探测请求、且被动健康计数与连接池零污染。
- **人工备注与脱敏**：`TestAgentManualNoteAndAlertsView` 确认缺少 `--yes` 拒绝写入，写入后读取 `agent task get` 自动脱敏 `token=` 等敏感字段，且原始诊断证据保持不变。
- **审批与结案守卫**：沿用 `cmd/agent_approve.go` 原有事务与复核约束，存在活动审批（`pending`/`executing`/`review`）时禁止人工结案，过期计划禁止执行。

## 2026-12-28 真实进程故障注入与双进程并发摘除实机复核

使用真实 `fast-https.exe` + `fast-https-monitor.exe` + `fast-https-agent.exe` 与独立后端甲（19101，200）、后端乙（19102，注入 503）完成实机复演并通过 `go test -race`（GCC 16.2.0）：

- **单次手测与无备用拦截**：`upstream probe` 实测甲返回 `ok=true (HTTP 200)`、乙返回 `ok=false (HTTP 503)`；管理后台仅配后端乙时执行 `upstream drain 127.0.0.1:19102 --yes` 被强制拒绝（`refusing to drain the last upstream`），摘除名单零写入。
- **补齐备用与双进程并发摘除**：为管理后台补齐健康备用节点甲后，两个独立子进程使用不同 `--request-id` 同时并发执行 `upstream drain 127.0.0.1:19102 --yes`，实测退出码为 **`[0, 10]`**（仅一个成功，第二个命中并发锁冲突），随后 `undrain` 成功恢复。
- **任务与备注留档**：Agent 捕获故障任务（`agent_tasks_observed=1`），`agent note <task-id> --yes` 写入人工备注成功。
- **剩余人工项**：真实飞书 Webhook 外网投递与原生 Wails 双窗口手动点击验收。
