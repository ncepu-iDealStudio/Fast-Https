# Fast-Https Agent 阶段实施计划｜运行指标、异常判断与受控恢复

> 实施时按任务勾选，使用 `executing-plans` 执行。若负责人选择并行评审，可改用 `subagent-driven-development`。每项独立测试、评审和提交。

**阶段目标**　先证明服务状态和指标可信，再用受控实验回答“哪些异常值得重启、谁来执行、怎样确认已恢复”。本阶段以可复现实验和只读判断为主。

**架构**　Server 提供运行数据，Monitor 独立定时观测并保留证据，Agent 负责关联事件、判断、审计和提交建议。服务进程的启停仍由部署环境中唯一的进程管理器负责。

**技术栈**　Go（遵循根目录 `go.mod`）、本机只读 HTTP、JSONL、SQLite、现有 CLI。以 Windows 归档版验证采集，在一次性 Linux 虚机验证 systemd 行为。

**依据**　[Agent 设计规范](../../fast-https%20AI%20agent功能设计与开发规范.md) §3、§6、§9、§12、§15，[当前功能](../../feature/22-ai-agent.md)，[原执行计划](../../develop/plans/ai-agent-execution-plan.md)，[工程约束](../../../AGENT.md)。本阶段按会议要求优先验证指标与重启条件。

## 一、现状与实测证据

| 项目 | 当前证据 | 结论 |
|---|---|---|
| 主分支同步 | 2026-12-20 拉取 Gitee，`origin/master` 为 `c1aa60b`，Agent 为 `e4ad9bd`。`git rev-list --left-right --count origin/master...HEAD` 返回 `0 32` | 无遗漏提交。与 master 相比唯一删除的是旧重构计划文档。代码存在差异，仍需回归验证 |
| 可运行性 | 上轮普通测试和竞态测试各 65 包通过。此次重新编译三个程序，在临时目录分别以默认和加速采样验证。所有测试进程已停止 | Windows 联调已通过。Linux 安装、升级、权限与托管重启尚需实机验证 |
| 请求流量 | 第二轮 Monitor 设为 1 秒，关闭端口和卡死探测以隔离变量。向静态站点发 25 次 GET，Server 的请求总数从 0 到 25，2xx 增加 25，Monitor 连续快照为 0、0、25、25 | 已有累计请求、活跃连接、响应分桶和延迟直方图。可以计算请求速率，缺少收发字节速率。25 次请求不能直接写成 25 QPS |
| 内存 | Windows 在服务 PID 上读到一次工作集 21,512,192 字节。同一轮 `/runtime` 没有进程内存字段 | 只能证明系统侧可采样，不能作为内存基线或告警阈值。Agent 目前没有持续的内存数据 |
| 进程状态 | 第二轮手工停止临时服务后，`service status --json` 为 `stopped`。14:07:23.999 首次采集失败，14:07:25.999 产生 `unreachable`。手工启动后 PID 从 34992 变为 23832 | Agent 将不可达、恢复和重启任务记为 `COMPLETED`，独立 `collect_error` 仍是 `ESCALATED`。这是人工恢复实验，未验证自动重启 |
| 上游 | 代码已有按地址的健康、失败计数、最近 HTTP 状态及摘除标记。Monitor 的类型化快照未消费上游明细 | 当前主要依赖被动流量样本。无样本是未知，收到 HTTP 500 也可能表示网络连通。尚需做单节点异常和全组异常实验 |

### 数据怎么到达 Agent

```text
Server ── GET /runtime ──▶ Monitor ── snapshots.jsonl / status.json
                              └──── events.jsonl ──▶ Agent ──▶ agent.db ──▶ CLI
Server ◀── 事件发生后复查 /runtime、service status 等 ── Agent
```

- Server 的字段见 [snapshot.go](../../../runtime/metrics/snapshot.go) 和 [requests.go](../../../runtime/metrics/requests.go)。请求总数在请求进入处理时递增，响应计数在结束时递增，长请求下两个窗口不完全重合。
- Monitor [默认每 5 秒采集，单次超时 1 秒](../../../monitor/config.go)。[规则引擎](../../../monitor/rules.go) 连续 3 次失败可产生不可达事件。默认实验中首条失败到不可达相隔约 10 秒。错误状态码、坏 JSON、协议不兼容也会累计失败，不能单凭事件名判定崩溃。
- Agent [约每 2 秒检查事件](../../../agent/main.go)，[只为缺少上下文的任务补采证据](../../../agent/collect.go)。正常请求期间任务数为 0。采集耗时与队列积压都会增加延迟。当前没有持续刷新、带新鲜度的 Agent 指标视图。
- 现有 [Linux 服务单元](../../../build/packaging/systemd/fast-https.service) 已设 `Restart=on-failure` 和 `RestartSec=2s`。进程可能在两次采样之间恢复。应记录实例变化，结合管理器结果解释原因。[Agent 策略](../../../agent/policy.go) 当前禁止自行重启。

## 二、实施边界与评审重点

所有任务遵守现有模块隔离。Monitor 和 Agent 不导入数据面，不从模型或日志拼装命令。保持现有只读端点、归档和 RPM 路径兼容。旧字段含义不变，新增观测字段可缺省。默认不启用重启执行、不调整真实站点、不向群聊发送消息。

| 最容易误判的输入 | 必须满足的行为 | 验证任务 |
|---|---|---|
| 进程重启、计数回退、时钟倒退或采集中断 | 清空窗口，禁止算出虚假尖峰 | 1 |
| 内存读取被拒、PID 复用、样本过期 | 标为未知，禁止把缺失填成 0 | 2、3 |
| 只有管理接口失联，业务仍正常 | 标记监控异常，禁止重启 | 4 |
| 人工停机、维护、托管器正在恢复 | 禁止自动拉起或重复操作 | 4、5 |
| 突发流量、持续高内存、上游故障 | 逐类给出证据和建议，单个信号不得触发整机或服务重启 | 4、6 |

## 三、分批实施与验收

以下为单人投入的初步估算，实验环境准备时间另计。任务 1 至 4 构成本阶段的首个可演示版本。任务 5 在隔离环境单独评审，任务 6 作为下一阶段选题。

### 任务 0　分支基线与可运行性

- [x] 获取 master 和 Agent 远端引用，检查祖先关系、缺失提交、删除项、关键 CLI 入口和上一轮回归结果。
- [x] 使用临时目录启动 Server、Monitor、Agent，发请求，人工停止和恢复测试服务，查看事件、任务和进程状态。
- [ ] 在一次性 Linux 虚机安装实际包，验证专用用户可读事件和 PID、可写 Agent 状态目录、无权修改站点。验证停 Agent 不影响 Server。将结果写入 `docs/develop/plans/agent-linux-smoke.md`，独立提交验收记录。
- [ ] 后续每轮开始执行 `git fetch origin master fast-https-ai-agent` 和 `git log HEAD..origin/master --oneline`。有新增提交时按功能核对、迁入并回归，不重复合并本轮基线。

### 任务 1　流量口径与连续采样（约 2 天）

**文件**　新增 `monitor/rates.go`、`monitor/rates_test.go`，修改 `monitor/collector.go`、`monitor/runner.go`。字节计数单独修改 `runtime/metrics/counters.go`、`runtime/metrics/snapshot.go`、`runtime/server/server.go`，测试放在 `runtime/metrics/counters_test.go` 和 `runtime/server/traffic_test.go`。

- [ ] 先写 `TestRateWindow`、`TestRateResetOnGap`、`TestBusinessByteCounters`。运行 `go test ./monitor ./runtime/metrics ./runtime/server`，确认缺少计算或计数时失败。
- [ ] 定义 `deriveRates(prev, cur Sample) (Rates, bool)`。同一实例取两次实际观测时间差，QPS = 请求增量 / 秒数，入站和出站 B/s 各自计算。45 个请求跨 3 秒应为 15 QPS。首次、间隔异常、实例更换和计数回退时速率不可用。该窗口没有已完成的请求时错误率无样本。
- [ ] 在业务连接单一边界累计实际成功读写的字节，固定并记录 TLS 前后口径。排除管理端点和上游连接，避免多层重复计数。测试部分读写、长连接、HTTPS、HTTP/2，不破坏连接类型断言和协议协商。若底层覆盖不完整，先交付 QPS，字节字段保持缺省。
- [ ] 重跑上述测试和 `go test -race ./runtime/... ./monitor`。用固定请求数对比客户端、快照和计算结果，记录采样延迟及开销。通过后单独提交流量指标。

### 任务 2　服务进程内存与进程身份（约 2 天）

**文件**　新增 `monitor/process_linux.go`、`monitor/process_windows.go`、`monitor/process_other.go`、`monitor/process_test.go`，修改 `monitor/pid.go`、`monitor/collector.go`。复用现有 PID 文件和服务状态，不放宽进程权限。

- [ ] 先写 `TestProcessIdentityMismatch`、`TestMemoryUnavailable`、`TestProcessAliveRuntimeDown`，运行 `go test ./monitor` 验证失败。
- [ ] 实现 `observeProcess(pid int) (ProcessSample, error)`，输出 PID、操作系统进程创建标识、采样时间、内存字节、来源和可用性。首次关联时核对目标实例，采样前后复核身份。管理接口失联时仍可从系统侧检查已确认实例。
- [ ] Linux 记录 [VmRSS](https://man7.org/linux/man-pages/man5/proc_pid_status.5.html)，Windows 记录 [WorkingSetSize](https://learn.microsoft.com/en-us/windows/win32/api/psapi/ns-psapi-process_memory_counters)。二者分开标注。Go 堆和进程内存分开。若使用容器，另采 [cgroup v2](https://www.kernel.org/doc/html/latest/admin-guide/cgroup-v2.html) 的使用量与限制，分子分母必须同口径。
- [ ] 在两端分别与同 PID 的系统读数对照，记录采样时间差、误差、权限失败和进程退出。单测通过后提交采集器，未实测平台保留待验标记。

### 任务 3　让 Agent 在没有故障时也能读取指标（约 1 至 2 天）

**文件**　修改 `monitor/runner.go`、`monitor/events.go`、`agent/main.go`、`agent/collect.go`、`cmd/agent.go`。新增 `agent/observation.go`、`management/agentview/metrics.go` 及各自测试。

- [ ] 先写 `TestLatestMetricsWithoutEvent`、`TestStaleMonitor`、`TestBadSampleDoesNotLookHealthy`。运行 `go test ./monitor ./agent ./management/agentview ./cmd`，确认无事件时当前看不到连续指标。
- [ ] Monitor 每次采样原子更新 `latest.json`，包含采样时间、最近成功时间、实例、请求速率、字节速率、进程内存、端口与上游摘要以及失败类别。历史快照沿用轮转文件。失败轮也刷新失败状态，保留最近成功时间。
- [ ] Agent 用独立轻量路径读取最新观测，提供 `fast-https agent metrics --json`。不因每次采样创建任务或调用模型。超过 3 个采样周期标记过期，明确区分 Agent 在线、Monitor 在线和服务健康。保留事件触发时的证据和诊断复查时的证据。
- [ ] 以正常、突发、空闲、停 Monitor 四组实验复测。正常无事件时仍应看到变化。停止 Monitor 后旧值必须标记过期。重跑测试并提交查询与文档。

### 任务 4　异常分类与只读演练（约 2 天）

**文件**　新增 `agent/triage.go`、`agent/triage_test.go`，修改 `agent/diagnose.go`、`agent/incident_test.go`、`agent/policy.go`、`monitor/rules.go`、`monitor/rules_test.go`。上游语义对照 [代理指标](../../../modules/proxy/metrics.go)。

- [ ] 把下表写成表驱动测试 `TestIncidentClassification` 和 `TestIncidentCorrelation`。使用可控时钟重放样本，运行 `go test ./monitor ./agent` 先确认缺失行为。
- [ ] 实现 `evaluateIncident(history []Observation, intent ServiceIntent) Decision`。返回故障类型、证据时间、置信依据、建议动作和阻止执行的原因。部署意图取期望运行、维护或停止、未知三类。先查意图和观测新鲜度，再查进程及业务探测，最后分析负载和上游。
- [ ] 在隔离站点配置无副作用、限时的本地静态健康检查，独立于管理接口和外部上游。初始实验用连续 3 次异常转为确认，连续 2 次正常转为恢复。管理面连续失败只触发复查。无有效业务探针时降低判断可信度。
- [ ] 按服务、实例和故障时间段关联采集错误与不可达，保留原始事件。恢复时只结束同一故障的相关判断，保留需人工处理的审计记录。复测上次出现的孤立 `collect_error`，同一事故只发出一次初始告警建议。
- [ ] 重跑单测并在隔离环境逐行演练。记录首个异常样本、判断时间、证据和恢复时间。所有场景真实执行次数为 0，误报重启建议数为 0。提交分类器和实验记录。

| 注入条件 | 关键证据 | 预期处理 |
|---|---|---|
| 正常、空闲或短时流量突增 | 实例不变，业务健康，流量可复算 | 正常或观察，零流量不等于卡死 |
| 停止 Monitor、读权限不足、坏 JSON | 数据过期或采集错误，业务可用或未知 | 提示监控故障，禁止重启 |
| 人工停服或维护 | 期望停止，或意图无法确认 | 记录状态，禁止拉起 |
| 进程异常退出 | 已确认期望运行，原实例消失，托管器报告失败 | 观察托管器恢复，失败后升级人工处理 |
| 管理面失联，业务可用 | PID 身份匹配，本地业务探针成功 | 只排查管理面 |
| 疑似卡死 | 身份匹配，管理面与独立业务探针持续失败 | 排除探针配置错误和过载后，生成待审批建议 |
| 内存持续增长或高负载 | 多窗口资源、延迟和错误率共同变化 | 保存趋势，定位原因，禁止单指标重启 |
| 单个或全部上游不可用 | 区分无样本、网络失败和 HTTP 5xx，静态探针正常 | 定位到节点或组，保护最后一个可用节点，不重启代理 |
| 采样间服务已重启 | 新实例出现，托管器有记录，业务正常 | 记录重启和恢复，废弃旧动作 |

### 任务 5　验证重启责任与安全条件（约 2 至 4 天）

**文件**　只读核对 [服务状态](../../../cmd/internal/servicecmd/service_status.go)、[PID 操作](../../../cmd/internal/procctl/pid.go)、[允许的命令](../../../agent/cli.go)、[动作计划](../../../agent/plan.go) 和 [审批入口](../../../cmd/agent_approve.go)。新增 `agent/recovery_test.go`、`agent/recovery.go`、`docs/develop/plans/agent-recovery-lab.md`。本期仅做模拟执行与隔离实验。

- [x] 先用假托管器编写 `TestNoRestartOnManualStop`、`TestManagerAlreadyRecovering`、`TestStaleApproval`、`TestRecoveryCooldownAcrossAgentRestart`。运行 `go test ./agent` 验证缺失的保护条件。
- [x] 在一次性 Linux 虚机分别验证正常停止、异常退出、服务卡死、启动失败。记录 systemd 状态、退出原因、重启次数、进程身份、业务响应与 Monitor 事件。特别检查 2 秒重启间隔短于 5 秒采样周期的情况。Windows 归档模式若无托管器，仅给人工处理建议。
- [x] 实现纯函数 `planRecovery(decision Decision, state RecoveryState) RecoveryPlan`，输出等待、拒绝、升级或待审批。要求可信的运行意图、无维护、证据仍新鲜、配置检查通过、托管器空闲。审批绑定目标服务、实例、事件和有效期，执行前重查。当前审批仅覆盖有限上游动作，不复用其权限直接重启。
- [x] 模拟持久化去重、并发竞争和 Agent 重启。实验暂定同一事故最多 1 次，服务冷却 10 分钟。超限、启动失败或复查失败立即锁定并转人工。要求新实例身份、管理面和业务探针连续正常才记为恢复，不能只看 PID 改变。若变更导致异常，保留上一份可用配置供人工回退。
- [x] 重跑 `go test -race ./agent ./monitor`。提交实验记录、拒绝原因和模拟结果。在独立评审通过前保持重启禁用。后续若授权执行，限定唯一服务单元和固定操作，禁止 Agent 取得通用提权、任意 Shell、直接杀进程或模型执行权限。

2026-12-21 完成用户级 systemd 隔离演练和模拟保护。详见[任务 5 实验记录](../../develop/plans/agent-recovery-lab.md)。尚未授权真实重启，系统级安装包验收另行进行。

### 任务 6　指标验收后的优化方向（另行排期）

2026-12-21，6A 已完成[隔离负载实验与候选阈值回放](../../develop/plans/agent-load-lab.md)。两站各取得 64 个健康稳态窗口。连续 5 个窗口的方案进入后续验证，生产规则保持原状。长期运行和共享进程下的分站点归因仍需独立验证。

2026-12-22，6B 已通过[本地模拟和授权飞书测试群验收](../../develop/plans/agent-alert-lab.md)。首次、升级、恢复均收到成功回执，群内确认顺序正确、无重复。生产通知仍默认关闭。

2026-12-23，6C 已完成[辅助分析与标注案例回放](../../develop/plans/agent-analysis-lab.md)。12 个规则分类符合预期，10 个模型结果结构有效，其中 8 个首选原因与标注一致。意图未知和上游网络异常两例保留分歧。辅助分析默认关闭，阈值、告警和审批继续由规则控制。

| 顺序 | 研究与交付 | 进入下一步的条件 |
|---|---|---|
| 6A 高负载与资源 | 用空闲、阶梯加压、突发、长稳四组数据建立分站点基线。联合 QPS、吞吐、延迟分位数、5xx 率、内存趋势和可用资源。先输出阈值建议，定义最小样本数、持续窗口、恢复阈值与冷却时间 | 对比误报、漏报、检测延迟和采集开销。单变量试调并验证回退，未确认资源上限时不计算占用百分比 |
| 6B 异常告警 | 先做本地模拟接收器，再选一个学校常用渠道。按事故编号发送首次、升级和恢复，附时间、影响、证据和建议。异步重试、去重、限流、凭据脱敏 | 断网、超时和 Agent 重启后不重复刷屏，通知失败不影响业务。以测试群验收，真实发送另行授权 |
| 6C AI 辅助分析 | 复用 `agent/model`，仅输入脱敏的结构化证据，输出可能原因、缺失证据和排查建议 | 用已标注实验案例对比规则结果。模型不可用时保留规则判断与告警，模型不能改阈值或批准动作 |

渠道调研先确认学校使用哪种群、管理员权限及机器人可用性。[钉钉机器人说明](https://opensource.dingtalk.com/developerpedia/docs/learn/bot/overview/)可用于区分单向群通知与交互式应用机器人。[飞书自定义机器人指南](https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot?lang=zh-CN)提供群 Webhook 和签名校验方式。首版只做单向通知，密钥独立保存，禁止写入日志和模型输入。Telegram 留待有海外需求时评估。

## 四、交付节奏与演示脚本

| 里程碑 | 建议投入 | 交付物 |
|---|---|---|
| M0 分支可运行 | Windows 已验证，Linux 环境另计 | 分支差异、测试结果、三进程运行记录，补 Linux 安装升级与权限检查 |
| M1 指标可用 | 任务 1–3，约 5–6 人日 | 无故障时也能查询的指标视图、字段口径、跨平台对照、采集延迟与开销 |
| M2 判断可解释 | 任务 4–5，约 4–6 人日 | 故障矩阵、演示录像或日志、重启责任与审批方案、模拟执行报告 |
| M3 优化与通知 | M1、M2 验收后估算 | 负载实验、单渠道告警和 AI 离线评测 |

**第一次演示**　启动隔离站点，查看计划新增的 `fast-https agent metrics --json`。依次发送固定请求、停止请求、停止 Monitor，展示计数、速率、进程内存和数据过期。恢复 Monitor，分别模拟管理面失联、手动停服和上游故障。逐项展示证据和禁止重启的原因。最后在 Linux 虚机演示异常退出由 systemd 接管，核对业务恢复和 Agent 未重复干预。

**每轮验收**　记录 Git 提交、系统、配置、采样周期、请求数、时间线和原始输出。运行 `go test ./...` 与 `go test -race ./...`，按平台标明通过、失败、跳过及原因。重新构建三程序并在临时目录复测，清理测试进程。当前文档中的时间窗口、天数和冷却值均为实验建议，须据实际数据校准。
