# 任务 9D 验证记录（模型配置、故障解释与历史趋势分析）

本轮对应[开发计划 9D.1 至 9D.7](../../develop/plans/agent-task-9-desktop-plan.md#9d)，在任务 9C 基线 `b21bf92` 上分两批提交落地：

- `bb27418`：`agent` 新增 `model_disabled` 硬关闭开关、`migrateV13`（`agent_report` 表）、离线趋势评测与分歧检测（`agent/trend.go`、`agent/trend_test.go`）；`management/agentview/reports.go` 实现本地可比较趋势计算、幂等报告持久化、外发脱敏预览（临时代号 + 相对时间窗）、模型状态只读读取与无业务连通测试；`cmd/agent_reports.go` 提供 `agent reports create|list|get` 与 `agent model status|test` CLI 并重生成手册页。
- `6950526`：桌面端新增 `Analysis.vue`、`ModelSettings.vue`、`analysis.ts` 与前端单测 `agent-analysis.test.mjs`，接入事故详情跳转与返回原站点趋势曲线，中英文双语字典同步至各 1,185 键。

## 自动化验证

在 Windows（`CGO_ENABLED=0`，无 GCC；Node v24.14.0）下执行以下检查，全部通过：

| 位置 | 命令 | 验证结果 |
| --- | --- | --- |
| 仓库根目录 | `go build ./...`、`go build -tags=rpm ./...` | 默认与 RPM 布局编译通过 |
| 仓库根目录 | `go vet ./...`、`go vet -tags=rpm ./...` | 静态检查无告警 |
| 仓库根目录 | `go test -tags=rpm -run TestPackageLayoutPaths ./config/` | RPM 路径布局通过 |
| 仓库根目录 | `go test -p 1 ./...` | 全仓库 Go 单测通过（含 `agent/trend_test.go`、`cmd/agent_reports_test.go`、`tests/arch`、`tests/packaging`、`tools/docgen`、`tools/manpage`） |
| `desktop` | `go build ./...`、`go vet ./...`、`go test -count=1 ./...` | 桌面 Go 服务编译与测试通过 |
| `desktop/frontend` | `node scripts/i18n-check.mjs` | 中英文两份字典各 1,185 键，代码引用 615 键，100% 对齐 |
| `desktop/frontend` | `node --experimental-strip-types --test scripts/monitor-metrics.test.mjs scripts/agent-incidents.test.mjs scripts/agent-analysis.test.mjs` | 17/17 用例通过 |
| `desktop/frontend` | `vue-tsc --noEmit -p tsconfig.json`、`vite build` | TypeScript 严格检查零错误，前端生产包构建通过 |

## 关键行为核实

- **彻底禁用模型**：`TestModelDisabledBlocksAllCalls` 与 `TestAgentReportsComparablePreviewIdempotentAndModelPrivacy` 验证 `model_disabled=true` 时 `Config.models()` 返回 `nil` 且 `agent model test` 零网络请求。
- **外发脱敏与幂等复用**：`--preview` 不建库、不发包，输出载荷使用 `site_1` 临时代号且不含真实域名与事故 ID；相同参数二次执行 `agent reports create --use-model` 直接复用 `report_id`（`reused=true`），模型调用次数保持 1 次。
- **纯规则优先与分歧提示**：`TestEvaluateTrendScenariosAndDivergence` 覆盖健康高吞吐、持续过载、健康页正常但 API 5xx、共享后端故障、整机繁忙但站点健康、维护与覆盖缺口；模型输出与规则相反时输出分歧警告而不覆盖规则，含写操作建议直接判为 `invalid`。

## 2026-12-28 真实进程限流（429）/ 断网 / 防泄露实机复核

使用真实 `fast-https.exe` 搭配可控本机 HTTP 模拟模型服务端点（`127.0.0.1:19105`）完成以下实机演练并通过 `go test -race`：

- **脱敏预览与外发防泄露**：`agent reports create --site api.lab.local:18080 --preview` 发出模型请求数为 **0**，预览与真实外发请求体均使用 `site_1` 临时代号且 **0 处泄露真实域名**。
- **HTTP 429 限流与断网降级**：端点返回 `429` 或直接断开 TCP 连接时，`agent model test` 均如实返回 `ok=false`，`agent reports create --use-model` 降级记录 `model_result.status="error"` 并完整保留本地规则结论。
- **非法写命令拦截与硬关闭**：模型返回含 `upstream drain` 文本时被判为 `invalid`；开启 `model_disabled=true` 后再次提交 `--use-model` 发出请求数为 **0**（`status="disabled"`）。

## 2026-12-28 真实外部 OpenAI 兼容模型实机留档（已脱敏）

在关闭 TUN 代理后，使用独立测试用 OpenAI 兼容模型端点（`http://<redacted-host>:11434/v1`，模型 `qwen4-35b-a3b`，密钥经 `--stdin` 透传且测完即删）完成全链路实机验证：

- **协议检测与拉取**：`agent model detect --stdin` 在 **5 ms** 内自动识别协议为 `openai` 并检出 `qwen4-35b-a3b`；`agent model fetch --stdin` 耗时 **4 ms**。
- **保存与连通测试**：`agent model save --stdin --yes` 写入 `0600` 配置后，`agent model status` 显示 `local_key_source="file"` 且零泄露密钥原文；`agent model test` 固定无业务样例通过，耗时 **168 ms**。
- **单站点脱敏报告与真实模型响应**：针对 `api.example.com:443`（5xx 10%、P95 500ms 对照前 1 小时健康基线），`--preview` 自动剔除 `resources` 并以 `site_1` + 相对时段脱敏；调用 `--use-model` 生成 `rep_7a70cf176d8f41d5`（`rule_class="upstream_5xx_spike"`、`model_result.status="success"`），模型仅基于脱敏相对时段（`T+0m`）输出结构化排查建议且不含任何写命令；二次提交同参数命中幂等复用（`reused=true`）：
  - `possible_causes`：`上游服务返回5xx错误激增` / `上游服务部分实例异常或过载` / `上游依赖（数据库/中间件）故障导致级联错误`
  - `missing_evidence`：`上游服务自身的健康状态与错误日志` / `5xx错误的具体HTTP状态码分布（502/503/504）` / `上游服务的部署变更记录或发布事件`
  - `checks`：`确认上游服务在T+0m前后是否有发布或配置变更` / `检查上游服务的实例存活数与资源（CPU/内存/连接池）使用情况` / `排查5xx响应体中是否包含上游网关或代理层的错误标识`
