# 任务 9E（优化建议、人工调节与撤销）验证记录

## 1. 实现范围与改动摘要

- **控制面与安全能力核实（9E.2）**
  - `modules/safe/control_reset.go`（纯增量文件，未改写既有 `control.go` / `control_test.go` 协议）：新增 `SetGlobalRateLimitOwned`、`ClearGlobalRateLimit`（恢复继承 `config.Current().Limit`）与 `GetGlobalRateLimitControl` / `RuntimeControlSnapshot`。
  - `cmd/internal/servicecmd/handlers.go` 与 `management/rtclient/client.go`：将只读 `safe` 控制摘要挂入 `GET /runtime`。
  - `cmd/control_endpoint.go`（复用 `127.0.0.1:9089` 环回 Bearer 鉴权服务）：提供 `GET/POST /control/rate-limit`，强制校验环回地址、Bearer 令牌、实例 PID/启动时间、配置代次、当前原值与所有者；显式声明能力矩阵（`global_rate_limit` 五步可控，`max_connections`/`memory_growth`/`disk_low` 保持 `advisory_only`）。
- **Agent 规则引擎与持久化（9E.1 / 9E.6 / 9E.7）**
  - `agent/adjustment.go`（schema v14 `agent_adjustment`）：实现健康高流量/短时突发/上游故障负向守卫、无基线不编造数值、单站点异常 `scope_mismatch=true` 禁止直批、启动核对 `ReconcileAdjustmentsOnStartup`（跨 reload 核验覆盖，跨 Server 重启标记 `superseded` 绝不重放）。
  - `agent/config.go`：新增 `allow_manual_adjustment`（默认 `false`，保持只读）。
- **只读视图、效果对照与 CLI（9E.3 / 9E.4 / 9E.5 / 9E.7）**
  - `management/agentview/adjustments.go`：实现建议查询、策略读写、`EvaluateEffectComparison`（同实例前后等长窗口总体与逐站点对比、流量可比性判定、CPU 下降但拒绝激增警示及受损站点点名）。
  - `cmd/agent_adjustment.go`：新增 `fast-https agent adjustments list|get|preview|approve|revoke|ignore|create-global|reconcile|policy|evaluate`。
- **桌面端 UI（9E.1–9E.7）**
  - 新增 `desktop/frontend/src/views/agent/adjustments.ts`、`Recommendations.vue`、`AdjustmentDetail.vue`，接入 `views/agent/index.vue` 新页签「优化建议」及停用 Agent 前生效策略警告，补齐中英文各 110 个 i18n 键并保持零原生 `<select>`。

## 2. 自动化验证结果

| 验证项 | 命令 | 结果 |
| --- | --- | --- |
| 安全控制面覆盖与继承恢复 | `go test ./modules/safe` | 通过（含 reload 保留、管理员改值检测、清除覆盖恢复磁盘继承） |
| 控制通道鉴权、并发冲突与能力矩阵 | `go test ./cmd -run "TestControlRateLimitEndpoint\|TestAgentAdjustments"` | 通过（只读/过期/配置代次冲突/单站点作用域零写入、批准回读、管理员改值保留、撤销恢复继承） |
| Agent 建议规则、schema v14 与启动核对 | `go test ./agent/...` | 通过 |
| 同实例与逐站点效果对照（API P95 下降 + 管理后台拒绝上升） | `go test ./management/agentview` | 通过（判定 `site_regression` 并点名 `admin.example.com:8443`） |
| 架构分层与打包守卫 | `go test ./tests/arch ./tests/packaging` | 通过 |
| 双布局编译与 vet | `go build ./... && go vet ./... && go vet -tags=rpm ./...` | 通过 |
| 生成物一致性 | `go test ./tools/manpage ./tools/docgen` | 通过 |
| 桌面端 Go 模块 | `cd desktop && go build ./... && go test ./internal/...` | 通过 |
| 前端 i18n、单测、类型与构建 | `i18n-check`（1,322 键一致）、20/20 单测、`vue-tsc --noEmit`、`vite build` | 通过 |

## 3. 2026-12-28 真实进程多站点控制面与限流实机复核

使用真实运行中的 `fast-https.exe`（监听 `127.0.0.1:9088/runtime`、`127.0.0.1:9089/control/rate-limit` 及 18080/18081 业务端口）完成实机端到端演练并通过 `go test -race`（GCC 16.2.0）：

- **单站点作用域守卫**：开启 `manual_approval` 后对单站点异常建议 `adj_lab_single`（`scope_mismatch=true`）执行 `approve --yes` 被拒绝（0 写入）；经 `create-global` 生成独立全局待批计划 `adj_g_080209b2ac`。
- **数据面真实限流生效与回读**：`preview` 放行后执行 `approve --yes`（`rate=2, burst=2`），立即向 `www.lab.local:18080` 连发 8 个突发请求，真实数据面精确拦截 **6 / 8** 次；`/runtime` 的 `safe.overlay_active=true`、`global_rate=2` 验证一致。
- **人工撤销恢复继承**：执行 `agent adjustments revoke <id> --yes` 后，`/runtime` 恢复 `overlay_active=false`、`global_rate=0`（继承磁盘不限流配置），随后连发 6 次请求 **6 / 6** 返回 HTTP 200。
- **Windows 前台热重载备注**：Windows 平台不支持 POSIX 定向信号热重载（`service reload` 如实返回不支持提示），需重启实例；控制面 overlay 跨进程内 reload 的保留已由 `modules/safe/control_reset_test.go` 在 `-race` 下验证通过。
- **剩余人工项**：原生 Wails 桌面窗口肉眼点选复核。
