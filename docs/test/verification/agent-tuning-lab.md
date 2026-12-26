# 任务 9 首轮验证 · 只读调节建议与窗口对照

2026-12-26，Windows，基线 `edb253f`。范围为从 Server 运行快照到 Monitor、Agent、SQLite、CLI 的指标传递及桌面展示逻辑。未向运行中的服务写入限流配置。试验步长是待验证的参考值，不作为生产阈值。

## 建议与数据边界

- 限流计数只取令牌不足，IP 记录表容量耗尽单独处理。测试在填满桶表后模拟新客户端，确认不会增加令牌拒绝量。
- 每 IP 限额不能从全站 QPS 反推。只在已开启限流且有令牌拒绝时提出单变量压测试验。连接数只作为压测客户端并发参考，磁盘目标必须严格高于两个恢复阈值。
- 旧 Server 的缺失字段或无法识别的配置代次不会让采集被判为失联。进程重启、参数变更、配置重载、计数回退或窗口间断后，重新累计可比窗口。
- 覆盖维护、瞬时波动、上游失联或状态未知、过期数据、配置代次缺失、PID 身份不匹配等情形。CLI 读取后核对缓存原文不变，输出没有透传额外字段。
- 桌面端读取与 CLI 相同的 `data.tuning`。状态映射和曲线断点通过 Node 测试，双语字典、类型检查、Vite 构建、桌面内部 Go 测试和构建通过。尚未进行 Wails 窗口人工交互验收。

## 隔离回放与恢复

在空临时目录构建 Agent 和 CLI，关闭模型分析、发送告警与卡死恢复。用 7 条合成 `latest.json` 依次运行 `agent -once`。每条间隔 5 秒，进程相同，中间一条将配置代次从 0 切换为 1，限额从 100 切换为 90，桶容量保持 20。

查询历史返回 7 条，`agent tuning compare --windows 3` 返回 `compared`。排除中间窗口后，每侧观察 15 秒。前后完成吞吐分别为每秒 20 和 16，令牌拒绝均为每秒 0.2，最大窗口 P95 桶上界均为 250 毫秒，5xx 占比均为 10%。这些数值用于验证统计公式，不代表调节效果。`agent tuning` 与 `agent metrics` 返回的建议一致。

另在 Windows 隔离服务上挂起真实 Server。健康时命令返回 `observe`，失联时返回 `unavailable`，没有生成调节建议。两轮 HTTP 恢复时间分别约 6.51 秒和 6.43 秒。冷却期再次挂起，没有重复请求重启。

## 回归结果

- `go vet ./...`、Windows 构建、Linux amd64 普通与 rpm 构建、Linux rpm 静态检查和系统包路径测试通过。
- `go test ./...` 和 `go test -race ./...` 均有 78 个测试包通过，失败集中在 `tests/unit_test/runtime/request`。两轮均未报告数据竞争。
- 在无本轮改动的独立 `edb253f` 工作树运行 `go test -count=1 ./tests/unit_test/runtime/request`，同样复现 `TestSmugglingCorpus`、`TestSmuggledPrefixNeverParsed`、`TestParseHeader`、`TestParseHeaderCanonicalizesKeys` 失败。未修改请求解析或相关断言。

## 复测命令

```powershell
go test ./agent ./monitor ./modules/safe ./management/agentview ./cmd
go test -tags=rpm -run TestPackageLayoutPaths ./config/internal/model
go -C desktop test ./internal/...
node --test desktop/frontend/scripts/agent-history.test.mjs
node desktop/frontend/scripts/i18n-check.mjs
```

Windows 卡死回归仅在隔离机器启用 `FASTHTTPS_E2E_RUNTIME=1` 后执行 `go test ./tests/client_test -run '^TestWindowsAgentHangE2E$' -count=1 -timeout 120s`。Ubuntu 本轮只做交叉构建，仍需在隔离实例核对。后续的人工批准、配置版本复核、撤销和 AI 跨周期分析见[任务 9](../../develop/plans/agent-monitoring-recovery-plan.md#任务-9-资源调节趋势分析与桌面管理)。
