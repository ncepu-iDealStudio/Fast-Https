# 任务 9B 首批验证记录

本轮对应[开发计划 9B.1 至 9B.3](../../develop/plans/agent-task-9-desktop-plan.md#9b)，以 `838f2e2` 为基线。桌面监控中心读取当前实例的窗口指标和原始历史。沿用既有 Agent 命令和数据库格式，没有修改运行时采集逻辑。

## 自动化验证

在 Windows 上执行以下检查，均通过。

| 位置 | 命令 | 验证内容 |
| --- | --- | --- |
| 仓库根目录 | `go test ./...`、`go vet ./...`、`go vet -tags=rpm ./...` | Go 回归和静态检查 |
| 仓库根目录 | `go test ./management/agentview ./cmd -run 'TestHistory\|TestReadMetricHistory\|TestAgentMetricsHistory' -count=1` | 原始历史及 CLI 分页 |
| `desktop` | `go test ./...`、`go vet ./...`、`go build -tags production -trimpath -ldflags="-w -s -H windowsgui" .` | 桌面服务和生产构建 |
| `desktop/frontend` | `node --experimental-strip-types --test scripts/monitor-metrics.test.mjs` | Node 24 下 8 项指标与历史测试 |
| `desktop/frontend` | `node scripts/i18n-check.mjs`、`node node_modules/vue-tsc/bin/vue-tsc.js --noEmit -p tsconfig.json`、`node node_modules/vite/bin/vite.js build` | 中英文各 950 个键、类型与前端构建 |

Go 用例在临时 SQLite 库写入 1,001 条记录，按原始纳秒时间戳查询相邻两页，确认两端均含边界。另覆盖旧记录缺字段、乱序写入、采集失败与恢复。前端用 2,002 条记录验证三页去重、翻页停滞保护和取消旧查询。窗口用例区分无流量、未采到数据、采样过期、实例不一致及耗时桶溢出。

## 中英文页面检查

用 Vite 和 Playwright 打开监控中心，模拟 Wails 桌面接口。历史数据取自隔离环境中 `agent metrics history --limit 1000 --json` 返回的 37 条记录，将时间平移到查询范围内，再加入 1,002 条模拟记录。当前窗口和累计数使用预设数据。两种语言均通过以下检查。

- 当前窗口每秒请求 33.89，活跃连接 5，P95 显示 ≤ 25 ms。60 个完成响应中有 6 个 5xx，错误率显示 10%。累计 4xx、5xx、连接拒绝分别为 7、6、3。
- 快速从 1 小时切到 6 小时，最终出现 1,039 条去重记录，其中 1,037 条有有效 QPS。曲线与页脚均识别到一次断采。已修复缺少显式断采标记时页脚漏计的问题。
- 检查键盘定位、切换到系统 CPU、自定义未来时间报错。模拟停用 Agent 后，窗口请求速率显示为空，运行快照仍显示 5 个活跃连接。

## 验证边界

本轮未在原生 Wails 窗口完成新流量的端到端联调。页面中的 10% 为受控输入，不能作为三站点请求归属验证。原始记录的实际覆盖时间取决于采样频率和保留量，选择 6 小时也可能只查到其中一段。

---

## 9B.4 至 9B.9 增量验证记录

在 `2c228ad`（9B.1–9B.3）基础上，依次完成：

- `387295c`：9B.4–9B.6（历史字段扩展、分钟 `rollups_1m` / 小时 `rollups_1h` 汇总、直方图合并重算 P95、分层保留清理、`--granularity raw|1m|1h`、前端 P95/吞吐曲线、24h/7d 预设与三类事件关联标记）
- `a61e932`：9B.7–9B.8（`runtime/metrics/sites.go` 稳定站点键计数、`core.Event` 缓存命中传递以保持架构分层、`runtime/events` 与 `runtime/server` 归属接入、`/runtime` → `monitor` → `agent`（`site_points`/`site_rollups_1m`/`site_rollups_1h`）→ `management/agentview` → `cmd` `--site` 全链路）
- `eb8dc9d`：9B.9（桌面共享组件 `SiteMetrics.vue`、多站点排序与低样本提示、`TrendPanel` 站点筛选与资源指标实例口径保护、站点页实时运行详情与跨页日志/监控上下文联动）

### 自动化验证

在 Windows（`CGO_ENABLED=0`，无 GCC；Node v24.14.0）下执行以下检查，全部通过：

| 位置 | 命令 | 验证结果 |
| --- | --- | --- |
| 仓库根目录 | `go build ./...`、`go build -tags=rpm ./...` | 默认与 RPM 布局编译通过 |
| 仓库根目录 | `go vet ./...`、`go vet -tags=rpm ./...` | 静态检查无告警 |
| 仓库根目录 | `go test -tags=rpm -run TestPackageLayoutPaths ./config/` | RPM 路径布局通过 |
| 仓库根目录 | `go test -p 1 ./...` | 全仓库 Go 单测通过（含 `tests/arch`、`tests/packaging`、`runtime/metrics`、`monitor`、`agent`、`management/agentview`、`cmd`、`tools/docgen`、`tools/manpage`） |
| `desktop` | `go build ./...`、`go vet ./...`、`go test -count=1 ./...` | 桌面 Go 服务编译与测试通过 |
| `desktop/frontend` | `node scripts/i18n-check.mjs` | 中英文两份字典各 995 键，代码引用 470 键，100% 对齐 |
| `desktop/frontend` | `node --experimental-strip-types --test scripts/monitor-metrics.test.mjs` | 11/11 用例通过（含粒度选择、事件关联、P95/吞吐断线、多站点排序、P95 溢出优先、低样本判定与站点指标边界） |
| `desktop/frontend` | `vue-tsc --noEmit -p tsconfig.json`、`vite build` | TypeScript 严格检查零错误，生产包构建通过 |

关键新增单测覆盖：

- `runtime/metrics/sites_test.go`：3 站点（100 / 60 含 6 个 5xx / 40）归属计数、未知 Host 落入 `_unattributed` 不动态建项、配置重载保留未变站点计数、超 256 站点标记 `truncated`。
- `monitor/rates_test.go`：`TestDeriveSiteRatesThreeSitesReconciliation` 核对 3 站点窗口增量之和与总览一致（API 5xx 占比 10%、整体 3%、静态缓存命中 75%、未归属拒绝 5）、实例重启清空窗口速率。
- `agent/resource_history_test.go`：`TestHistoryRollupsMergeHistogramAndRecomputeRates` 与 `TestHistorySitePersistenceAndRollups` 验证分钟/小时汇总按总分子分母重算 QPS/5xx 比例、按直方图桶累加精确重算 P95（绝不平均百分位）。
- `management/agentview/metric_history_test.go`、`cmd/agent_metrics_test.go`、`cmd/agent_metrics_history_test.go`：覆盖 `--granularity raw|1m|1h` 与 `--site <site_key>` 严格筛选，确认不存在的站点返回空集且不回退为实例总览。

### 2026-12-28 真实三站点隔离流量与 1s/5s 采样实机复核

使用真实编译出的 `fast-https.exe` + `fast-https-monitor.exe` + `fast-https-agent.exe` 在隔离目录与受控模拟后端（19101/19102）完成三站点实机对账与 `-race` 竞态回归（GCC 16.2.0）：

- **三站点与别名精准对账**：官网 `www.lab.local:18080`（70 主域 + 30 别名 `web.lab.local`）实测完成 **100**（合并为单一站点键）、API `api.lab.local:18080` 完成 **60** 含 **6** 个 503（本站 **10.0%**）、管理后台 `admin.lab.local:18081` 完成 **40**（0% 5xx）；整体完成增量 **200**、5xx 增量 **6**（整体 **3.0%**），CLI、`/runtime` 与 `agent metrics history --site` 口径完全一致。
- **未知 Host 隔离**：发送 5 个未知 Host（`unknown-0..4.invalid`），全部归入 `_unattributed`（`unattributed_requests=5`），未创建任何动态站点项；查询不存在站点返回 `0` 条且不回退全实例。
- **1s vs 5s 采样对比**：同实例下 1s 采样窗口写入 9 条记录，切为 5s 采样后 11 秒新增 3 条记录，`metrics.db` 体积平稳（4 KiB 初始页），且 `go test -race` 在 `runtime/events`、`runtime/metrics`、`monitor`、`agent`、`management/agentview` 全部 0 竞态通过。
- **剩余人工/长周期项**：原生 Wails 窗口视觉交互及 256 站点极限截断长稳压测。
