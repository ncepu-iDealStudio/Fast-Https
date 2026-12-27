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

9B.4 至 9B.9 仍需补齐历史字段和分层汇总、存储清理、事件关联及站点统计。后续按计划实测采样开销、低空间和锁冲突，并用三个隔离站点核对本站与整体错误率。
