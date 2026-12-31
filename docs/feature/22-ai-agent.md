# 22. 独立 AI Agent

支持只读诊断、人工批准的 `upstream drain` / `upstream undrain`，以及显式启用的[卡死自动重启](#卡死自动重启)。证书续期不能由 Agent 批准。

## 功能

`agent` 是独立于 Server 的进程。它尾读 Monitor 的 `events.jsonl`，用固定参数调用本机 `fast-https` 的只读命令，并直接 `GET /runtime`。然后按事件类型写诊断和计划。

模型可以改写说明，或在显式开启辅助分析后给出只读排查建议。规则独立决定分类、步骤与审批。任务计划禁止 `config apply`、`service reload`、证书续期和重启。卡死恢复由常驻采样循环单独控制，模型和任务审批均无权触发。有一条合法摘除或恢复步骤时任务进入 `WAITING_APPROVAL`，要用 `agent approve <plan-id> --yes` 才会执行。没有可执行步骤的任务不进审批队列。

停掉 Agent 不影响业务端口和 `/runtime`。Server 不 import `agent`。

| Monitor `type` | 结果 |
| --- | --- |
| `5xx_ratio` | 只在一个未摘除地址明确为 `unhealthy` 且每个受影响的代理组都有健康备用时生成摘除计划。快照包含无法关联的其他代理组、备用节点最近返回 5xx 或证据不充分时，转人工判断 |
| `port_probe` | 业务端口探测失败无法定位具体上游，转人工判断 |
| `stuck_suspected`、`certificate_expiring` | `WAITING_HUMAN`，没有可执行步骤 |
| `collect_error` | 新版 Monitor 提供故障编号和有效证据时，记录为 `collection_warning` 并完成，保留原始事件和审计 |
| `unreachable` | 仅确认后升级一次，明确声明维护或停止时按 `planned_stop` 记录并完成 |
| 缺少证据的旧版采集故障、无法识别的类型 | 保持保守处理，`ESCALATED` |
| `recovered` | 按 `incident_id` 关闭同一轮的不可达任务，冷启动时无需快照。旧日志按启动时间匹配。匹配不唯一时转人工复核 |
| `restarted` | 只记录，`COMPLETED` |

常驻进程每分钟补查一次证书，单次模式立即补查。`days_left` 低于 30 时，按证书文件名或域名、到期时间核对。若事件文件里还没有这张证书的 `certificate_expiring`，Agent 会用 `cert list --json` 补一条。`cert list` 失败只记审计。

## 使用

### Windows 桌面首次启用

1. 把同一版本的管理端、Server、Monitor 与 Agent 放到同一个实例目录，在监控中心启动网站。桌面会启动 Monitor，默认不启动 Agent。
2. 打开「智能运维」。确认三个程序、运行状态和数据目录，选择是否随服务启动。点击「检查环境并预览」核对变更。取消预览不会保存设置。
3. 确认启用后，等待本机采集、Agent 心跳和当前 Server 样本都通过校验。网站可用与监控就绪分别显示。首次没有心跳时，检查采样目录、状态目录和写权限。

本地采集、历史记录和规则诊断一起启用。桌面会话固定关闭通知、模型调用和卡死自动恢复，保留原有 `agent.json`。单独从命令行或 systemd 启动的 Agent 仍按原配置执行。管理端不会接管它。停服前请先在原托管工具中暂停恢复并停止相关进程。

| 操作 | 影响 |
| --- | --- |
| 停用或重启 Agent | 网站与 Monitor 保持运行，保留历史。勾选随服务启动后，下次启动或 Windows 重载会恢复 Agent |
| 修改采样间隔 | 重启本实例的 Monitor。只改随服务启动开关时保留当前进程 |
| 隐藏到托盘 | 保留窗口和所有进程。左键托盘图标可恢复窗口 |
| 仅退出管理界面 | 与托盘「退出管理端」作用相同。保留运行中的 Server、Monitor 和 Agent，下次打开管理端会重新核对归属 |
| 退出并停服 | 依次确认 Agent、Monitor 和 Server 停止。遇到外部实例或无法确认时保留管理界面 |

桌面只接受本机默认运行接口和实例内匹配的目录。多个站点进程共用一台机器时，只有占用 `127.0.0.1:9088` 且 PID 匹配的实例可以启用。另一个实例的网站仍可独立运行。核实方法见[桌面联调记录](../test/verification/agent-9a-desktop.md)。

### 命令行独立运行

```powershell
go run ./agent -once -monitor-dir .\logs\monitor -state-dir .\state\agent

go run ./agent -monitor-dir .\logs\monitor -state-dir .\state\agent
```

归档版默认使用 `./state/agent/agent.db`。Linux 安装包的 CLI 和服务统一使用 `/var/lib/fast-https/agent/agent.db`。配置文件是 Agent 自己的 `agent.json`，不读 `fast-https.json`。文件不存在时按环境变量和默认值运行。优先级：命令行 > `agent.json` > 环境变量 > 默认值。

```json
{
  "monitor_dir": "logs/monitor",
  "state_dir": "state/agent",
  "fast_https_bin": "fast-https",
  "runtime_url": "http://127.0.0.1:9088/runtime",
  "cert_warn_days": 30,
  "approval_ttl_seconds": 1800,
  "alert_channel": "off",
  "model_analysis": false,
  "model_url": "http://127.0.0.1:11434/v1",
  "model": "local"
}
```

两端地址都留空时只使用规则。本地模型使用 `model_url`、`model`、`model_key`。外部备用模型使用 `model_external_url`、`model_external`、`model_external_key`。两个密钥分别可用 `FASTHTTPS_AGENT_MODEL_KEY` 和 `FASTHTTPS_AGENT_MODEL_EXTERNAL_KEY` 提供。建议远程接口使用 HTTPS，密钥由运行环境提供。配置备用端意味着允许将同一份脱敏输入发给该端。

```powershell
go run ./agent -once -config .\agent.json
```

查询不启动 Agent：

```powershell
fast-https agent status --json --state-dir .\state\agent
fast-https agent metrics --json
fast-https agent tasks --json
fast-https agent task get t_<event_id> --json
fast-https agent approvals --json
```

库文件不存在或没有心跳时 `agent status` 为 `unknown`，退出码 0。心跳在 30 秒内是 `online`，更旧是 `offline`。在线时可返回心跳进程的 `data.pid`。进程刚退出时仍可能留有新鲜心跳，桌面会另行检查进程身份。

### AI 辅助分析

配置模型且 `model_analysis` 为默认值 `false` 时，保留旧的说明改写模式，只传内置类别说明。要启用结构化分析，将 `agent.json` 的 `model_analysis` 设为 `true` 并重启 Agent。接口需要支持 OpenAI 兼容的 `/chat/completions` 和 JSON 对象输出。

开启后保留规则原文。常驻进程先保存规则诊断、计划和审批，再由后台处理新任务。已识别的维护停机、短暂采集警告和恢复事件不调用模型。单次模式 `-once` 会等待待分析任务逐个结束，并继续更新心跳。单个任务的本地与备用调用合计最多 90 秒，各次生成上限为 256 个 token。对名称以 `qwen` 开头的模型，客户端还会请求关闭思考模式。告警投递独立运行。

同一任务只领取一次，调用失败不重复入队。进程意外退出后，超过 180 秒仍为 `running` 的记录会在后续事件处理时标记为 `interrupted`。关闭分析或移除所有端点并运行 Agent 后，未领取的任务会标记为 `skipped`。切换到其他服务提供方前，建议先执行这一步以清理积压任务。

模型收到规则分类、校验过的采集与探针状态、进程状态和维护意图。5xx 事件可附事发窗口的请求数与错误数，另列复查时的上游健康计数。不会发送事故编号、时间戳、地址、证书路径、日志或事件原文。模型只能从对应分类的词表中选择代码，每类 1 至 3 项。额外字段、任意文本、未知或重复代码都会使该次结果无效。

`fast-https agent task get <任务编号>` 显示辅助分析，`--json` 在 `data.analysis` 中提供状态。成功时包含 `possible_causes`、`missing_evidence` 和 `checks`，由本机词表生成中文说明。未入队的任务没有此字段。分析中断、超时或返回无效时可继续查看规则结论。任务已关闭时丢弃迟到的分析。审计只记调用元数据，分析结果不进入审批、阈值或重启决策。详见[标注案例回放](../test/verification/agent-analysis-lab.md)。

如需彻底关闭全部模型调用（同时禁止结构化分析与说明改写），在 `agent.json` 中设置 `"model_disabled": true` 或设置环境变量 `FASTHTTPS_AGENT_MODEL_DISABLED=1`。模型客户端支持四种协议：`openai`（OpenAI 兼容 `/chat/completions`，默认）、`openai_responses`（`/responses`）、`anthropic`（`/v1/messages`）与 `gemini`（`:generateContent`），通过 `model_protocol` / `model_external_protocol` 配置。执行 `fast-https agent model status --json` 可只读核对端点、协议、凭据来源与硬关闭状态（绝不输出密钥原文）；`agent model fetch` / `detect` / `test` / `save`（均支持 `--stdin` 传递含密钥 JSON，避免密钥进入进程命令行参数）供 CLI 与桌面端「模型与隐私 → 配置供应商」弹窗共用，保存时以 `0600` 权限原子写回 `agent.json` 并保留其他配置项。

### 可比较历史趋势报告

`fast-https agent reports create`（桌面端「智能运维 → 历史分析」）基于本地 `metrics.db` 独立计算选定时段（`1h` / `6h` / `today` / `7d` 或自定义 `--since`/`--until`）的流量、延迟 P95、5xx 比例与资源统计，对照上周同期（`last_week`）或相邻前一时段（`previous`），并在证据不足时显式标注不可比原因、仅返回单期事实。

- `--preview` 仅输出本地统计与实际将发往模型的脱敏 JSON 载荷（临时代号 `site_1` + 相对时间段，不含真实域名、IP、路径、凭据或事故 ID），不写库且不发起任何模型请求；
- 不加 `--use-model` 时纯本地运行并落盘至 `agent_report` 表；重复提交同一查询参数自动复用已有 `report_id`，避免重复调用模型；
- 报告只读供排查，绝不生成已批准的执行计划；模型结论与规则事实分歧时显式提示且不覆盖规则。可通过 `fast-https agent reports list` 与 `fast-https agent reports get <report-id>` 回查历史报告。

### 优化建议、受控人工调节与撤销（9E）

Agent 针对持续资源压力与业务质量同时恶化的场景提供分层建议与受控调节（CLI `fast-https agent adjustments ...` 与桌面端「智能运维 → 优化建议」），遵循以下边界：

- **先验证能力边界**：仅已通过运行中实例本机鉴权控制通道（`127.0.0.1:9089/control/rate-limit`，沿用 `renew.token` 环回 Bearer 鉴权）验证读取、预览、写入、复查与撤销（恢复磁盘配置继承）的**全局 per-IP 限流**（`global_rate_limit`，单位明确标注 `req/s per IP + burst`）开放人工批准；连接数上限（`max_connections`）、内存持续增长（`memory_growth`）与磁盘空间不足（`disk_low`）均保持只读建议模式，绝不自动删除文件。
- **负向守卫与作用域隔离**：健康高流量、短时突发、单纯上游故障不生成限流建议；缺少可信基线（完成响应 `< 20` 或无有效 QPS）不编造建议数值；默认处于只读模式（`allow_manual_adjustment=false`）。单站点检出的异常强制标记 `scope_mismatch=true` 并禁止直批，如需全局临时限流必须通过 `create-global` 单独生成列出全体受影响站点的待批计划后再确认。来源建议必须仍在有效期内，新计划最长有效 30 分钟，且不会晚于来源建议过期。过期后需重新评估。
- **前后对照、人工撤销与重启核对**：批准前先持久化操作编号并校验实例 PID/启动时间/配置代次/原值，写入后回读核验；观察期内按同实例前后同口径窗口对比总体及逐站点延迟、完成量、5xx 与拒绝量，出现 CPU 下降但其他站点拒绝激增时显式点名受损站点并提示撤销；撤销前校验当前值与所有者，若管理员已在外部改写则保留管理员新值并转人工复核；Agent 启动或 `reconcile` 时核对未终态记录，跨 Server 重启绝不重放旧计划。

### 维护模式、恢复检查清单与按能力授权（9F）

Agent 在受控自动化前提供按能力授权、计划维护、只读恢复检查清单与紧急停用四重护栏（CLI `fast-https agent permissions|recovery|maintenance|automation` 与桌面端「智能运维 → 维护与权限」）：

- **权限与演练**。默认只读。选用 `controlled_auto` 后可单独开启卡死恢复、临时限流演练和撤销演练。后两项始终仅演练，旧配置中的 `auto_adjustment_dry_run=false` 不会授权写入。常驻 Agent 每约 10 秒检查一次当前建议或生效策略，依据实时值、采样、维护状态和授权边界记录 `auto_adjustment_decision`。相同决策不重复记录。实际应用或撤销需要人工确认。
- **恢复检查清单与四通道隔离（9F.2 / 9F.4 / 9F.7）**：`fast-https agent recovery check` 只读核查独立静态健康页、本机 `/runtime`、托管身份、主配置校验、双通道健康基线与守卫条件（真实重启次数恒为 `0`），并明确区分崩溃拉起（Windows watchdog / systemd）与卡死重启（需警告断开连接、10 分钟冷却、5 分钟验证超时转人工且绝不重放）。后端主动探测与真实代理请求仅用于业务定位，绝不替代本机探针触发 Server 重启。
- **桌面托管**：权限页保留已保存的配置。当前心跳标记为 `desktop_session=true` 时，卡死重启、自动限流和撤销演练的能力状态为 `desktop_read_only`，在本会话中均不执行。显式选择只读或人工审批预设时，不能同时开启与之冲突的能力。
- **计划维护与紧急停用（9F.3 / 9F.6）**：`agent maintenance start|end` 在 `agent_maintenance`（schema v15）记录维护窗口，生效期拦截自动重启与调节并清空健康基线（退出后须重新获取有效样本）；退出维护时核对运行实例与未撤销策略，手动停服绝不会随维护到期自动启动，未通过复核时保持 `pending_recheck` 暂停状态。`agent automation pause --yes` 立即设置 `emergency_paused=true` 阻止后续自动操作，列出未撤销策略与手工恢复步骤且不清除审计。单独暂停不校验无关的限流参数，恢复时会重新校验。环境变量 `FASTHTTPS_AGENT_EMERGENCY_PAUSED=true` 或 `1` 同样会阻止人工调节审批，此时 `paused_by_environment=true`，解除暂停前须清除环境设置并重启受影响的进程。

维护期间，待发送和待重试的通知均按 `notify_scope` 筛选。默认只保留 error 与 critical 级别的投递；`suppress_all` 和 `record_only` 只记录本地状态。已静默的通知标为 `suppressed`，不在退出后补发。进入维护前已发出的请求无法撤回。

### 无事件时查看运行指标

启动 Server、Monitor 和 Agent，确保 Agent 的 `monitor_dir` 与 Monitor 的输出目录一致。执行 `fast-https agent metrics` 查看简报，或执行 `fast-https agent metrics --json` 查看完整指标。默认采样周期为 5 秒，至少需要两轮连续成功采样才能显示速率。

Monitor 将每轮结果原子写入 `latest.json`。Agent 独立读取，在 SQLite 的 `agent_observation` 中仅保存最新一条，正常采样不创建任务、不调用模型。事件发生时的记录与诊断复查的 `monitor_observation` 采集时间可能不同。命令只读 Agent 状态库，支持 `--state-dir`。

| 字段 | 口径 |
|---|---|
| `agent_status`、`monitor_status`、`service_state` | 分别反映 Agent 心跳、最新样本是否新鲜、Server 报告的状态。旧库或没有样本时监控状态为 `unknown`。样本达到 3 个采样周期或时间在未来时为 `stale`，隐藏旧读数 |
| `sampled_at`、`last_success_at`、`collection` | 本轮采集时间、Monitor 本次运行最近成功时间和结果。采集失败后仍可能有可信的系统进程读数。不可达不能证明进程已停止 |
| `requests`、`connections`、`rates.qps` | 累计与活跃请求、连接以及相邻快照请求增量除以实际时间差。重启、计数回退和采集失败都会中断窗口 |
| `traffic`、`rates.in_bytes_per_second`、`rates.out_bytes_per_second` | 业务 TCP 连接累计字节及每秒增量。包含 TLS 握手和加密开销，排除上游拨号、管理接口及 TCP/IP 头。旧版 Server 缺少计数时不展示字节速率 |
| `rates.completed_responses`、`rates.http_5xx_ratio` | 窗口内完成的 2xx 至 5xx 响应数及其中 5xx 的比例。分母为 0 时省略比例。请求开始与完成可能跨窗口 |
| `request_duration`、`rates.latency` | 前者是实例启动以来的累计耗时直方图。后者是相邻快照之间的耗时样本数和 P50、P95、P99 所在桶上界，单位为毫秒 |
| `process.memory_bytes`、`process.source` | Windows 工作集或 Linux VmRSS，以字节计。仅在本机 PID 文件、进程身份和服务实例匹配时提供，未取得读数时省略。容器中需确保进程命名空间一致 |
| `listeners`、`upstream` | 监听端口配置及上游被动健康统计。没有近期样本时为未知。最近返回 5xx 的节点单独计数，不暴露上游地址 |
| `process.cpu_cores` | 同一进程的 CPU 时间增量除以实际秒数。可大于 1，首次或身份不确定时省略 |
| `system.cpu_busy_ratio`、`system.memory`、`system.disks` | 操作系统 CPU 忙碌比例、内存与卷容量。内存和磁盘包含总量、可用字节及使用比例。详见 [Monitor 口径](21-monitor.md#本机资源) |
| `go_runtime`、`go_last_success_at`、`gc_window` | goroutine、堆在用量、GC 累计次数和暂停纳秒，最近成功的 Server 快照时间，以及同实例相邻快照间每秒 GC 次数和暂停时间占比。接口失联时仅保留本次 Monitor 运行中最近的成功时间 |
| `sites` | 多站点实时表现摘要，按本机稳定站点键（`<primary_server_name>:<port>`）归属请求、活跃请求、QPS、P95 耗时桶、5xx 数量/占比、窗口拒绝、缓存命中率与关联上游。最多追踪 256 个配置站点，超出时 `truncated=true`；未知 `Host` 或路由前拒绝记入 `unattributed`，不动态增加统计项。`--site <site_key>` 严格筛选目标站点，不存在时返回空列表而不回退为实例总览 |

进程、系统和 Go 数据分别检查时间戳。顶层监控状态为 `stale` 时隐藏旧业务数据和恢复建议，仍可展示未过期的进程或系统读数。旧版 Server 缺少 Go 指标时省略对应字段，缺失值不能视作 0。

### 查询历史指标

桌面「监控中心」上方显示整套实例的当前采样。每秒请求、P95 耗时和 5xx 比例来自最近的连续采样窗口。P95 使用所在耗时桶的上界，落到无穷桶时显示大于最大有限值。没有完成响应时，5xx 比例显示为空。页面将进程启动以来的 4xx、5xx 和连接拒绝分开统计。Agent 未启用时仍可查看本机运行快照和 Monitor 事件。

「历史趋势」支持最近 15 分钟、1 小时、6 小时（原始采样 `raw`）、24 小时、7 天（分钟汇总 `1m`）及自定义区间（超过 7 天自动切换小时汇总 `1h`）。预设范围每分钟刷新，手动选择起止时间后点击查询。可以切换每秒请求、P95 耗时、5xx 比例、入站/出站吞吐、系统 CPU、系统内存、进程 CPU 和进程内存；曲线同时叠加 Monitor 事件、管理员操作与 Agent 审计标记，点选可保留来源并跳转核查。在「站点实时表现」中可按 QPS、P95、5xx 数量或 5xx 占比排行，点击站点行即可将趋势图切换为该站点视角（站点视角仅展示可归属的流量、耗时与错误率曲线，CPU/内存/磁盘保持实例与主机口径），或一键跳往该站点的访问日志。

历史曲线依据对应粒度记录绘制，跨实例、身份未知、采集失败及缺口处断线。运行接口失败时，仍能单独取得的资源样本会保留。

```sh
fast-https agent metrics --site api.example.com:443 --json
fast-https agent metrics history --limit 30
fast-https agent metrics history --granularity 1m --since 2026-12-24T06:00:00Z --until 2026-12-24T07:00:00Z --json
fast-https agent metrics history --granularity 1m --site api.example.com:443 --json
```

`--since` 和 `--until` 接受 RFC3339 时间，含两个端点。`--granularity` 支持 `raw`、`1m`、`1h`（默认 `raw`）；`--site` 按站点键严格筛选站点历史（不存在时返回空样本，不回退到实例总览）。返回区间内最近的 N 条，按时间升序输出，并附带 `earliest_at` / `latest_at` 覆盖边界。`--limit` 默认 100，范围 1–1000。`has_more` 表示区间内还有更早记录。`runtime_samples`、`process_samples`、`system_samples` 分别统计本页中管理接口成功、有进程资源、有系统资源的样本数。

相邻记录间隔超过两者较长采样周期的 1.5 倍时，`gap_before` 标明缺口，`gaps` 计数。缺口后的第一个点只展示瞬时值，不插值。缺口、实例变化、身份未知或接口可用性变化时另起一段。`segment` 在每次查询结果中从 1 开始。

Agent 自动在状态目录的 `metrics.db` 异步保存数值摘要，不归档完整快照，按三层存储独立清理：原始点 `points`（上限 16,384 条、最多 7 天）、分钟汇总 `rollups_1m`（上限 10,080 条、7 天）与小时汇总 `rollups_1h`（上限 720 条、30 天），以及对应的站点表 `site_points`、`site_rollups_1m`、`site_rollups_1h`。分钟与小时汇总按有效窗口时长重算速率、用累计 5xx 与完成响应重算错误率、按桶累加耗时直方图后重算 P95，绝不对百分位取平均。新建数据库主文件限 32 MiB，另需预留 SQLite 日志空间。Windows 和 Linux 上检测到状态卷可用空间低于 64 MiB 时暂停归档。队列满、锁冲突或写入失败可能产生缺口，后续样本继续尝试。最新观测与事故仍由 `agent.db` 单独处理。同卷实际写满仍会影响两个库。

### 异常判断

`fast-https agent metrics --json` 的 `data.triage` 包含证据时间 `at`、分类 `classification`、依据 `reason`、建议 `action` 及禁止重启原因 `blocked_reason`。样本过期时隐藏旧判断。Monitor 的[配置和独立静态探针](21-monitor.md)决定可用证据。Agent 对事件发生时最多三条连续采样做规则判断，另存任务复查时的上下文。模型不参与这些故障的定性和执行。

| 主要分类 | 运维含义 |
|---|---|
| `planned_stop`、`observing`、`recovering` | 已声明维护或停机，或仍需等待连续异常、连续恢复样本 |
| `management_unavailable` | 管理接口持续失联，静态业务探针仍成功 |
| `hang_suspected` | 同一已确认进程仍存活，两个通道连续三次失败。需人工排除负载过高和探针配置错误 |
| `process_missing`、`unavailable_unknown` | 声明应运行却连续缺少 PID 文件，或退出原因、进程、业务证据不足。还需核对托管器状态 |
| `monitor_fault`、`probe_invalid`、`business_probe_failed` | 采集协议或状态异常、静态响应不符合预期、管理面恢复但静态探测仍失败 |
| `memory_rising`、`load_rising` | 同一实例三次内存递增，或 QPS 连续上升且三个窗口均有 5xx。仅提示观察趋势 |
| `upstream_failure`、`all_upstreams_unhealthy`、`upstream_http_error` | 连续观察到部分或全部未摘除上游网络失败、近期有效的 HTTP 5xx。无样本的节点保持未知 |

部署意图由 Monitor 配置明确声明。仅凭 PID 文件缺失无法区分管理员停服和崩溃。单条事件无法触发重启或授予审批权限。旧版事件没有本轮证据时保持原处理方式，不批量关闭历史人工任务。

### 卡死自动重启

默认关闭。开启后，Agent 可以在无需逐次审批的情况下请求托管器重启 Server。重启会断开正在处理的连接。持续严重过载也可能导致双通道超时，应先在同等负载的测试环境校验。只适用于运行在同一台机器的 Server、Monitor 和常驻 Agent。请同时更新三个程序，保留原有状态库，限制对监控目录、配置和程序的写权限。

1. 选择 Server 已监听的独立 HTTP 静态站点。以下示例使用 18989。将正文为 `fast-https-ok` 的 `fast-https-health.txt` 放在站点根目录，确认 `http://127.0.0.1:18989/fast-https-health.txt` 直接返回 200。不能使用上游代理、重定向或登录页。
2. 在 Monitor 配置中合并以下字段。保留正确的 PID 文件和监控目录。自动恢复支持 1 至 30 秒的采样间隔，默认 5 秒。

```json
{
  "snapshot_url": "http://127.0.0.1:9088/runtime",
  "service_intent": "running",
  "health_port": 18989
}
```

3. 在 Windows 的 `agent.json` 中合并以下字段。在同一工作目录用 `fast-https.exe start` 后台启动 Server，再启动 Monitor 和常驻 Agent。Windows 前台模式没有守护进程。Linux 使用实际二进制路径，例如 `/usr/bin/fast-https`，并确认 `manager_scope` 与服务一致。

```json
{
  "auto_restart_hang": true,
  "health_port": 18989,
  "fast_https_bin": "./fast-https.exe",
  "runtime_url": "http://127.0.0.1:9088/runtime"
}
```

4. 用 `fast-https agent metrics --json` 检查 `data.recovery`。应看到 `dry_run=false`、`baseline_verified=true` 和正确的主 PID。基线要求 Agent 在健康时核实本机监听端口、管理面实例和静态探针正文。Agent 重启后需重新建立基线，不能接手一个从未见过健康状态的进程。配置变更后重启对应组件。
5. 用 `fast-https agent audit --kind hang_restart --json` 查看记录。`claimed` 表示已登记，`requested` 表示已提交请求，`verified` 才表示新实例连续两次通过管理和静态探针检查。`cancelled`、`request_failed`、`unconfirmed` 需要人工核查。原有事故通知仍按告警配置独立投递。

同一实例连续三轮管理接口和业务探针都失败后，Agent 校验磁盘配置，独立并发复查两个固定的本机端点。只有两个请求均已发出且 1 秒内都未收到首字节，才继续核对当前事故、进程创建时间和托管状态。拒绝连接、主动维护、探针内容错误、HTTP 5xx、单通道失败、过期样本均不会触发自动重启。正常运行时，建立基线的探针会计入业务统计。

Windows 通过绑定 PID 和进程创建时间的事件通知守护进程，守护进程只终止自己的子进程，沿用 2 秒等待和崩溃重启上限。Linux 仅调用固定单元 `fast-https.service` 的 `systemctl try-restart`，不交互提权，不替换管理员排队中的作业。运行账号需要已有的对应权限，发行包不会自动授予。若无法读取配置或管理单元，先核查权限和审计记录。

SQLite 在请求前登记，同一状态库和托管范围内每个事故最多一次，冷却 10 分钟。无法证明恢复时，常驻 Agent 在 5 分钟后记录 `unconfirmed`，不会重放。维护前使用 `agent maintenance start`。常驻 Agent 在采样和重启前复核配置与维护状态。单次运行 `-once` 始终只模拟。参见[卡死恢复演练](../test/verification/agent-hang-lab.md)。

### 受控重启模拟

关闭自动恢复或使用 `-once` 时，运行 `fast-https agent metrics --json` 查看 `data.recovery`。此模式下 `dry_run` 为 `true`。Agent 只读查询固定单元 `fast-https.service`，不执行启停、发送信号或获取提权权限。`agent.json` 的 `manager_scope` 默认为 `system`，隔离的用户级 systemd 实验可明确设为 `user`。两者不自动切换。Windows、没有 systemd 或无法读取完整状态时，交给人工核实。

| 字段或判断 | 如何解读 |
|---|---|
| `manager` | 结合 `available` 查看主 PID、活动状态、子状态、待处理任务、`result`、`exec_main_code`、`exec_main_status` 和自动重启计数 `restarts`。后两项退出字段要结合解读，进程运行中不代表上次故障原因 |
| `deny` | 维护、未知意图、主动停止、缺少可靠证据或无需干预。正常运行时为 `no_fault` |
| `wait` | systemd 正在恢复、有排队任务、等待更多健康样本，或仍在冷却中 |
| `escalate` | 启动失败、无法确认配置有效、建议失效或事故已锁定，需人工排查 |
| `request_approval` | 仅表示模拟条件满足。没有可执行计划或真实审批单，不能通过 `agent approve` 执行 |

仅在 Monitor 显式设置 `service_intent=running`、启用独立静态探针、同一进程连续三次双通道失败时，才可能形成模拟建议。Agent 核对新鲜度、事故编号、systemd 主 PID 与内核启动时间，运行 `fast-https config validate --json` 并复查。仍需人工排除过载、探针配置错误及部署变更。配置校验通过不保证服务能启动。

每次事故只生成一次建议，首次生成起 5 分钟有效，同一托管范围内服务冷却 10 分钟。模拟状态单独保存在 Agent SQLite 库的 `agent_recovery_simulation`，不写入上游审批表。查询 `fast-https agent audit --kind recovery_simulation --json` 可查看状态变更。模拟恢复确认要求新实例连续两次通过管理和业务探测。详见[隔离实验与限制](../test/verification/agent-recovery-lab.md)。

### 高负载与资源分析

普通输出中的 `P95 <= 25 ms` 表示本窗口至少 95% 的处理耗时不超过 25 毫秒。JSON 中的 `rates.latency.samples` 是本窗口耗时样本数，可能与已完成响应数不同。`p50_le_ms`、`p95_le_ms`、`p99_le_ms` 为对应上界。若分位数落入最后的无穷桶，省略对应数值，CLI 显示大于 `max_finite_ms`。空闲、跨实例、计数回退或桶不一致时不提供该窗口的延迟判断。

这些观测覆盖整个 Server 进程。多站点共用进程时不能把合计值归到某个站点。[负载实验](../test/verification/agent-load-lab.md)使用隔离进程分别建立静态与代理站点基线。阈值建议只用于离线回放，不修改线上规则、发送通知或执行重启。

**当前限制**　Monitor 已联合资源压力（系统 CPU/内存、进程 CPU、GC 暂停占比、活跃连接/请求）与业务质量恶化（P95 超阈值/溢出、5xx 比例、零完成响应）判断持续高负载（1 秒采样连续 5 窗口、5 秒采样连续 3 窗口，连续 2 窗口低于回滞阈值恢复），短突发和健康高吞吐不告警；纯上游故障不归为本机过载；另支持跨多轮 GC 内存增长提示（`memory_growth`）与磁盘空间不足告警（`disk_low`，不自动删文件）。双通道持续无响应时，Agent 会核对失联前后的资源与进展证据：有过载证据时归为 `overload_suspected` 暂缓重启（`wait / overload_defer_restart`），证据矛盾或 OS 读数异常缺失时归为 `hang_uncertain` 转人工（`escalate / evidence_conflict`），均记录 `hang_restart` 审计便于复核，排除过载后才进入卡死自动重启流程。详见[过载保护与告警验证](../test/verification/agent-overload-lab.md)；受控调节、历史趋势分析与桌面展示见[阶段计划的任务 9](../develop/plans/agent-monitoring-recovery-plan.md#任务-9-资源调节趋势分析与桌面管理)。

### 事故告警

通知默认关闭。常驻 Agent 读取 `agent.json` 的 `alert_channel`，可设为 `off`、`local` 或 `feishu`。修改配置或轮换凭据后重启 Agent。单次模式 `-once` 只处理事件和入队，常驻进程负责投递。通知不会执行审批、修改配置或重启服务。

本机演练时，先在仓库根目录运行 `python -B tools/alertlab/receiver.py --port 19091`。在隔离的 Agent 配置中加入以下字段并启动常驻进程。接收器只监听回环地址，无需真实机器人。

```json
{
  "alert_channel": "local",
  "alert_local_port": 19091
}
```

仅在确认测试群和发送授权后使用以下飞书配置。Webhook 和可选的签名密钥保存在仓库外的独立 JSON 文件，字段名为 `webhook` 和 `secret`。请限制文件读取权限，例如文件由 root 持有，属组为 Agent 所在专用组，权限为 0640。签名校验启用时填写机器人提供的密钥。禁用通知只需将渠道改回 `off` 并重启 Agent。

```json
{
  "alert_channel": "feishu",
  "alert_credentials_file": "/etc/fast-https/agent-feishu.json"
}
```

通知端只接受飞书官方 HTTPS 机器人地址，禁用 HTTP 重定向与环境代理。机器人需设置关键词时可使用 `Fast-Https`。签名和文本格式参见[飞书自定义机器人使用指南](https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot?lang=zh-CN)。渠道或凭据不可用时会报告固定错误，继续运行采集和诊断。请勿把凭据放进站点配置、模型输入、命令参数或提交记录。

- 单次采集错误只在本地记录。确认不可达后发首次告警。满 60 秒且同一事故的最新三个采样仍连续失败时升级一次。明确维护和计划停止时抑制不可达告警。收到匹配的双样本恢复证据后取消未发出的异常通知。仅向此前收到或可能收到异常通知的目标发送恢复。
- 持续高负载（`high_load`）支持首次告警、持续 60 秒升级和配对恢复通知，消息附带窗口与受校验的关键数值读数并提示暂缓重启；磁盘空间不足（`disk_low`）支持首次告警与配对恢复，附带卷角色、占用率、可用空间与下降速率，不自动删除日志或数据库。
- 5xx 比例、端口探测、疑似卡死与证书异常只发首次通知。证书到期通知按文件名和到期时间去重，缺少这两项时退回事件编号。这些规则没有配对的恢复事件，不能把暂时缺少新事件视为已恢复。
- 消息只含阶段、事故编号、UTC 时间和固定的影响、证据与建议。按目标、事故和阶段在 SQLite 中去重。每个目标最多每两秒发起一次投递，单次超时 3 秒。投递失败不会暂停采集或业务请求。
- 运行 `fast-https agent audit --kind alert --json` 查询投递记录。已收到成功回执为 `sent`，明确拒绝或重试耗尽为 `failed`。连接未建立或明确限流时，按 5、30、120 秒间隔重试。发出后超时、网关返回 5xx 或进程意外退出时，无法确认送达的记录标记为 `unknown`，不自动重发，请核对群消息。详见[本地演练与验收边界](../test/verification/agent-alert-lab.md)。

### 事件审计与人工处理

`agent audit` 按记录 ID 从新到旧返回审计。可按 `--task-id`、`--event-id`、`--kind`、`--resource` 和 `--action` 组合过滤。时间区间按 RFC3339 传入，包含 `--since`，不包含 `--until`。默认取 100 条，`--limit` 允许 1 到 500。将上一页末条记录的 ID 传入 `--before-id` 即可翻页。

为故障任务补充排查说明时，可执行 `fast-https agent note <task-id> --text "<备注>" --yes`（最多 500 字，写入 `agent_audit` 中 `kind=note`，保留全部原始诊断证据，读取时自动脱敏）。执行 `fast-https agent alerts --json` 可只读查看 `agent_alert` 队列的投递与回执状态（`pending`/`sending`/`sent`/`retry`/`failed`/`unknown`/`superseded`/`expired`）。

### 后端主动健康检查与单次手测

反向代理 `location` 支持可选的 `health_check` 配置（默认关闭）：指定无副作用相对路径（`path`）、期望状态码（`expect_status`，默认 `[200]`）、间隔（`interval_seconds`，默认 5 秒）、超时（`timeout_ms`，默认 1000 毫秒）与连续确认阈值（`unhealthy_threshold` 默认 3，`healthy_threshold` 默认 2）。

后台探测随服务监听与重载对齐，不跟随重定向、禁用环境代理、不转发访客凭据、不保存响应正文，沿用该代理组的 Host 与 `proxy_ssl` 校验策略，并发上限为 8 且同一目标不重叠。主动探测摘要独立输出在 `/runtime` 的 `upstream.active_probes` 与 `agent metrics` 中，绝不污染业务流量、缓存或被动健康计数，也不直接修改选路或摘除名单。

单次只读手测可执行 `fast-https upstream probe <address> --path /health --expect 200 --timeout-ms 1000 --json`（桌面「智能运维」概览页亦提供入口），仅返回本次耗时、HTTP 状态码与失败阶段（`ok`/`dial`/`tls`/`http`/`status`/`timeout`），不保存配置、不修改定时计数、不触发告警。

```powershell
fast-https agent audit --kind verification --action drain --limit 20 --json
fast-https agent audit --resource 127.0.0.1:8080 --since 2026-12-01T00:00:00Z --json
fast-https agent escalations --json
```

事件、上下文摘要、模型调用、诊断、策略、计划、审批和验证记录可以通过任务 ID 关联。操作审计中的 `operation_id` 对应 `operation get` 的记录。审计查询只返回白名单元数据，旧版纯文本载荷不显示。旧库升级到版本 5 时会增加索引和到期列，历史任务不会补造审计记录。

`agent escalations` 按严重程度和时间列出需要处理的任务。先用 `agent task get <task-id> --json` 查看诊断，再按任务状态处理。对没有活动审批的 `ESCALATED` 和 `WAITING_HUMAN` 任务，可用 `agent resolve <task-id> --outcome resolved --yes` 记录人工结案，误报可改用 `--outcome false-positive`。这只更新任务和审计，不会执行修复操作。待审批或待复核计划仍需走审批流程。

### 处理审批

新计划在创建时记录 UTC 到期时间 `expires_at`。`approval_ttl_seconds` 是有效秒数，默认 1800，设为 0 时使用默认值。配置变化只影响后续计划。已过期的待批任务转入 `WAITING_HUMAN`，审批状态改为 `expired`。Agent 离线时，CLI 也会在执行前核对期限。升级前没有期限的计划仍按原有规则复核。执行中或待复核的操作不会因到期被重置。


`agent approvals --json` 列出待批、执行中和待复核计划，并展示步骤、风险及验证要求。审批时将 `FASTHTTPS_RUNTIME_URL` 指向与 Agent 相同的实例。新任务会核对采集端点、服务启动时间、PID 和配置代次。

- `agent approve <plan-id> --yes` 在名单锁内重新检查健康与备用节点。写入后会核对名单和运行时的 `drained`，验证通过才记成功。
- `agent reconcile <plan-id> --yes` 用于核对中断的审批。该命令不会重放操作。缺少匹配记录或无法验证时转为 `review` 和 `WAITING_HUMAN`，可在排查后再次核对。
- `agent reject <plan-id> --yes` 拒绝待批计划或人工关闭待复核计划。已有名单修改会保留，需单独处理。

### 安装包里的进程

systemd 以专用账号 `fast-https-agent` 运行，仅将自己的状态子目录映射为可写路径。父目录仍为 0700。受限账号无法读取的证书或配置会记录采集警告，不能据此判断证书健康。

deb / rpm / apk 和归档都带独立二进制 `fast-https-agent`。它和 Server、Monitor 是三个进程。Server 不启动它，它也不声明对 `fast-https.service` 的依赖。停掉 Agent 不影响业务端口和 `GET /runtime`。

安装脚本只 `daemon-reload`，不执行 `systemctl enable`。装完要自己启用：

```bash
sudo systemctl status fast-https-agent
sudo systemctl enable --now fast-https-agent
sudo systemctl stop fast-https-agent
sudo journalctl -u fast-https-agent -f
```

包内路径：

| 内容 | 路径 |
| --- | --- |
| 程序 | `/usr/bin/fast-https-agent` |
| 单元 | `fast-https-agent.service` |
| 配置 | `/etc/fast-https/agent.json` |
| 状态库 | `/var/lib/fast-https/agent` |
| Monitor 事件 | `/var/log/fast-https/monitor` |

Agent 读 Monitor 的事件文件，并用 `/usr/bin/fast-https` 的只读命令和 `GET /runtime` 采集上下文。`apt remove` 保留配置和状态库。`apt purge` 或 `rpm -e` 会删掉 `/etc/fast-https/agent.json`，状态库随 `/var/lib/fast-https` 一起清掉。升级不动这些文件。

## 实现方案

- `agent/` 只引用自己的子包、标准库和 `modernc.org/sqlite`。事件 ID 与 Monitor 的算法一致：新日志包含故障轮次或证书到期时间。已有 32 位十六进制就用，旧行按类型、级别、说明和快照里的 pid、`started_at` 补齐。
- 重启时补读上次游标后保留下来的轮转文件。同批任务共享一次采集，处理期间每 5 秒刷新心跳。上下文写入 `agent_task.context_json`。`/runtime` 的 `schema_version` 不是 `"1"` 时记为 `unavailable`。CLI 参数必须整表命中白名单，不经过 Shell。
- `management/agentview` 用 SQLite 只读模式打开库，供 `cmd/agent.go` 查询。

## 测试

`go test ./agent/`：收件幂等、断点续读、坏行跳过、上下文白名单、证书阈值、诊断映射、注入文本不成为步骤、`recovered` 关闭对应的 `unreachable`。

`cmd/cli_agent_test.go`：库不存在、审批脱敏、任务 JSON。`tests/arch` 的 `TestAgentDoesNotImportServer` 拒绝 Agent 引用 `runtime`、`cmd`、`core`、`management`。

## 已知限制

- 审批支持的写动作只有人工批准后的一条 `upstream drain` 或 `upstream undrain`（卡死自动重启另由常驻采样循环按独立开关控制）。`agent approve <plan-id> --yes` 会重算计划哈希并在同一 SQLite 事务中占用审批并更新任务，再写 operation 和摘除名单；哈希不匹配、或会摘掉最后一个可用地址时名单不变。重复批准执行中的计划只返回冲突，不接管或重放操作。验证通过后，审批 `approved` 与任务 `COMPLETED` 一起提交；若执行中断，使用 `agent reconcile` 核对；`undrain` 后快照不是 `healthy` 时停在 `WAITING_HUMAN`。不能批准证书续期或其他写命令。
- 模型可选。通过 `FASTHTTPS_AGENT_MODEL_URL` 和可选的 `FASTHTTPS_AGENT_MODEL_EXTERNAL_URL` 配置地址。默认仅改写说明，结构化辅助分析需单独开启。策略、阈值、告警与审批始终由规则决定。
