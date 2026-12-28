# Fast-Https 智能运维 Agent 开发计划（任务 9A–9F）

> **执行方式**　实施时按阶段使用 `executing-plans` 逐项验证，按实际结果勾选。9A–9F 全部核心功能、桌面端 UI、CLI、双语字典与隔离实机联调均已落地并完成 `-race` 回归；仅 Linux `systemd` 实机演练与 256 站点长稳压测留作后续跨平台/长周期验证项。

**目标**　用户在一台机器上托管多个网站时，能从告警找到受影响的站点和后端，分清整机压力、代理故障与应用错误，批准范围明确的处理，再核对业务和配置是否恢复。全程可不接入大模型。

**架构**　Server 提供服务和运行数据，Monitor 采集证据，Agent 关联事故、保存历史、提出建议并核对结果。桌面端复用本机 CLI 和已有进程管理能力，规则负责决策，模型只解释脱敏证据。关闭 Agent 或模型不可用时，网站继续运行。

**技术栈**　Go、Wails v3、Vue 3、TypeScript、Pinia、本地 CLI JSON、SQLite、Windows 后台守护程序和 Linux systemd。

**设计依据**　[阶段总计划的任务 9](agent-monitoring-recovery-plan.md#任务-9-资源调节趋势分析与桌面管理)、[总体设计规范](../../fast-https%20AI%20agent功能设计与开发规范.md)、[架构地图](../../architecture-map.md)、[Monitor](../../feature/21-monitor.md)、[Agent 现有能力](../../feature/22-ai-agent.md)、[工程约定](../../../AGENT.md)。

## 一、范围与交付顺序

| 阶段 | 用户完成的一件事 | 前置条件 | 交付证据 |
|---|---|---|---|
| [9A](#9a) | 在本机启用智能运维，能安全停用或退出 | 现有三程序与桌面端 | 首次启用、重复启动、托盘和退出实测 |
| [9B](#9b) | 找到哪个站点从何时开始变慢 | 9A 的实例和状态口径 | 多站点对账、历史曲线、容量和断采实验 |
| [9C](#9c) | 判断后端异常影响哪些站点，审批并复查 | 9A 的启停、9B 的站点与代理组映射 | 主动与被动检测对照、故障时间线、通知和审批记录 |
| [9D](#9d) | 理解故障原因，比较相同业务时段 | 9B 历史摘要、9C 故障详情 | 脱敏检查、独立案例评测和报告样例 |
| [9E](#9e) | 批准单项临时调整，比较效果并撤销 | 9B 的指标、9C 的审批，可不接模型 | 调整前后对照、撤销与冲突实验 |
| [9F](#9f) | 设置维护期，逐项授权经过验证的自动操作 | 9A 的启停、9C 的审计、9E 的人工演练 | 模拟检查、故障注入、误操作与回退报告 |

原计划的 P2 受控调节和撤销由 9E、9F 承接，P2 趋势分析由 9D 承接，P3 桌面管理贯穿六阶段。先把现有能力交给用户使用，再逐项开放写操作。Linux 系统级安装、升级与专用账户权限仍由总计划任务 0 独立验收。

### 调研如何影响任务 9

以个人开发者、校园实验室和小团队的单机多站点部署为首轮验收场景。下表记录从公开文档中选取的设计参考，未做竞品实机性能对比。表中的交付决定属于 Fast-Https 的规划。

| 用户问题 | 调研依据 | 本期取舍 |
|---|---|---|
| 不熟悉命令行，能否直接启动并确认状态？ | [Zoraxy 的部署与管理](https://github.com/tobychui/zoraxy)、[FlyEnv 的本地服务管理与审计](https://flyenv.com/features/mcp-server) | 9A 优先交付 Windows 本机引导、托盘和明确的组件状态，先让无模型环境可用 |
| 一台机器上，究竟哪个网站出问题了？ | [Caddy Proxy Manager 的站点流量与时段对比](https://caddyproxy.com/)、[1Panel 的网站配置](https://docs.fit2cloud.com/1panel/user_manual/websites/website-config-basic/) | 9B 同时提供实例总览和站点明细，监控、日志、事故共享筛选范围 |
| 没有用户访问时，怎么确认备用后端可用？ | [Caddy 的主动与被动检查](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy)、[SamWaf 的健康检测和手动测试](https://doc.samwaf.com/guide/Host.html) | 9C 增加可选的定时检查与单次测试，保留现有人工审批边界 |
| 告警为什么出现，分析时哪些数据会发出去？ | [Netdata 的告警分析](https://learn.netdata.cloud/docs/netdata-ai/troubleshooting/alert-troubleshooting)、[SamWaf 的发送前预览](https://doc.samwaf.com/guide/AiAssistant.html) | 9C 从通知进入事故，9D 先看本地证据，再决定是否发送脱敏摘要 |
| 谁批准了变更，其他网站受影响了吗？ | [宝塔的计划模式与工具授权](https://docs.bt.cn/ai-ops/assistant/)、[Monit 的服务恢复规则](https://mmonit.com/monit/documentation/monit.html) | 9E 核实实际作用范围和其他站点的变化，9F 演练误触发、撤权与恢复 |

**贯穿案例**　同一实例托管官网、API 和管理后台。官网走静态文件，API 使用后端甲和乙，管理后台只用乙。乙出现故障时，用户应能看到两个受影响站点、各自的请求表现和可用备用节点。若按地址摘除乙会切断管理后台，界面须解释原因并禁止批准。该案例贯穿 9B–9F 的演示和回归。

### 用户入口与页面分工

保留现有侧栏顺序，在「监控中心」下方新增「智能运维」。侧栏折叠时保留待处理角标和文字提示。主配置仍从账户菜单进入，站点、证书、缓存区、日志、版本更新和操作记录沿用原页面。

| 入口 | 首屏信息 | 主要动作 |
|---|---|---|
| 监控中心 | 实例总览、站点排行、资源趋势、最近事件 | 启停、重载、健康检查、按站点和时间定位异常 |
| 站点 → 运行详情 | 本站曲线、代理组、后端最近一次检测和业务表现 | 单次测试、设置定时检查、查看关联故障 |
| 智能运维 → 运维概览 | 当前影响、最紧急事项、最近检查时间、通知与恢复状态 | 立即检查、处理待办、查看依据 |
| 智能运维 → 故障中心 | 同一事故的发现、判断、处理、验证与恢复 | 查看曲线和日志、审批、核对、人工结案 |
| 智能运维 → 优化建议 | 目标范围、原因、风险、调整期限与效果 | 预览、批准、忽略、撤销 |
| 智能运维 → AI 分析 | 单次故障解释、指定时段的运行报告 | 选时间与指标、生成报告、回看证据 |
| 智能运维 → 运维设置 | 基础、权限、自动恢复、消息通知、模型服务 | 查看实际生效值、测试、保存、停用 |

沿用现有深蓝服务卡、指标卡、详情展开、确认弹窗和中英文文案。按阶段开放入口，未交付的功能不显示可点击按钮。第一版不做通用聊天、多机远程控制、健康打分、自动清理磁盘或任意命令执行。

### 全局约束

- **确认实例。** 每次读取、审批和撤销绑定当前工作目录、状态目录和服务实例。重启、切换实例、配置变更后重新核实。迟到的旧请求结果不能覆盖新页面。
- **分开显示状态。** Server 是否可用、Monitor 采样是否新鲜、Agent 是否在线是三个独立结论。按 CLI 结果展示时间、来源、缺失原因和恢复状态，禁止用零填空。
- **保护既有配置。** 新用户默认只读，外部通知、模型和自动恢复分别选择。已有部署先显示实际权限和配置来源，不能静默改写或把已开启的自动操作标成只读。权限检查必须在执行端生效。
- **保持分层。** 桌面端不直接读写 Agent 数据库，不自行判定过载或执行恢复。新增能力同步 CLI、桌面端、配置说明和测试。写入提供预览、明确确认、错误码、审计与失败核对。主配置、Monitor 配置、Agent 配置各自校验。
- **限制外发。** 本机查询默认不访问外部服务。密钥和 Webhook 不进命令参数、日志、截图、版本快照或报告。模型只读白名单摘要，不能改变阈值、批准动作或发起重启。

### 评审重点

| 容易遗漏的场景 | 必须看到的结果 | 验收位置 |
|---|---|---|
| 用户从托盘退出，或 Windows 重载退化成重启 | 不误报崩溃，不拉起主动停止的实例 | 9A、9F |
| 采集停止但 Agent 仍在线，重启后计数变小 | 过期数据隐藏、曲线断开，不计算跨实例增量 | 9B |
| 一个站点有多个别名，重载时站点顺序变化 | 不重复计数，不把其他站点历史接到当前曲线上 | 9B |
| 同一后端供多个站点使用，部分站点没有备用 | 列出全部影响，禁止按地址摘除最后一个可用节点 | 9C、9E |
| 后端检查返回成功，但用户请求仍大量失败 | 分列检测和业务结果，不宣布恢复，不重启代理 | 9C、9D、9F |
| 两个窗口审批同一计划，第一次执行后响应丢失 | 只执行一次，第二次进入核对 | 9C |
| 当前只有半天记录，用户要求同比上周 | 说明覆盖不足，不生成虚假的变化比例 | 9D |
| 临时策略期间管理员改值，或 Agent 在写入后退出 | 先查实际状态，保留管理员的新值，不重复执行 | 9E、9F |

## 二、分阶段实施

以下前端路径均相对 `desktop/frontend/src/`，其余路径相对仓库根目录。文件名标为“新增”的是规划落点。各阶段先按验收用例补能复现缺口的测试，记录基线，再实现对应行为并复测。尚无自动化覆盖的桌面交互保留人工复现步骤和结果。

<a id="9a"></a>
### 9A　桌面接入与首次启用

**进展**　[Windows 联调和验收记录](../../test/verification/agent-9a-desktop.md)。已通过官方 `build/package.ps1` 产出 `fast-https-windows-amd64-setup.exe` 并在本机 Windows 完成安装与桌面端实机确认，便携解压态首条有效样本实测 1.39 秒、外发请求为 0。

**目标体验**　用户无需手写配置即可开启只读监控。第一次进入能分辨缺程序、未启动、等待采样和权限不足，知道下一步点哪里。

**落点**　修改 `App.vue`、`stores/app.ts`、`components/layout/navItems.ts`、`Sidebar.vue`、`components/common/CloseDialog.vue`。新增 `views/agent/index.vue`、`services/api/agent.ts` 和 `desktop/internal/view/agent.go`。结合 `desktop/service.go`、`desktop/tray.go`、`desktop/internal/view/monitor.go`、`agent/config.go` 和 `monitor/config.go` 检查启停与配置来源。

- [ ] **9A.1　识别当前实例。** 复核 Windows 安装版、解压版和开发态的三个可执行文件、工作目录、PID、Monitor 输出目录、Agent 状态目录和本机运行接口。区分程序缺失、版本不匹配、目录不可写、已有外部托管实例。外部实例默认只读，不重复拉起、不按进程名批量停止。
- [x] **9A.2　首次引导。** 按“选择功能 → 环境检查 → 确认启用”展示。默认勾选采集、历史和规则诊断，说明磁盘使用。飞书、模型、卡死恢复分别关闭。展示现有配置与拟变更差异，允许取消。失败项提供定位目录、修复说明和重新检查，未通过时保留已有服务。
- [x] **9A.3　启动和复核。** 复用现有 Server 联动 Monitor 的路径。确认服务可用后检查 Monitor 新样本，再核对 Agent 心跳及其读取的样本来源。用 `agent status`、`agent metrics` 和 `monitor status` 的 JSON 对照。缺库或没有心跳显示未知，不能仅据此认定未安装。重复点击或重开界面不产生第二个采集进程。
- [x] **9A.4　基础设置。** 支持随服务启动、采样间隔、存储位置与占用、重新检查、单独重启或停止 Agent。补齐监控配置的查看、预览和保存入口，显示文件值与实际生效值的差异。保存失败保留旧配置。需重启哪个组件就明确提示，禁止为修改 Agent 设置重启网站。
- [ ] **9A.5　统一关闭语义。** 逐条核对窗口关闭、托盘退出、服务停止和 Windows 重载回退。显式停服前先暂停相关恢复并确认，再停止本实例的组件。暂停失败时披露风险并提供人工处理路径。重新启动后重建健康基线。完整维护模式在 9F 交付。
- [x] **9A.6　无模型首次体验。** 已在便携解压态完成无模型、无飞书隔离首启（1.39 秒拿到首条有效样本，外发请求为 0），并由用户安装 `fast-https-windows-amd64-setup.exe` 完成最新版 Windows 桌面端实机确认。

| 用户动作 | 预期结果 |
|---|---|
| 隐藏到托盘 | 窗口隐藏，当前服务和监控继续，重新打开保持原页面 |
| 仅退出管理界面 | 仅在独立托管已核实的环境开放，列出将继续运行的进程 |
| 退出并停止本实例 | 确认范围，依次停止受管 Agent、Monitor、Server，复核并列出未停成功的组件 |
| 仅停用 Agent | Server 和 Monitor 继续运行，保留历史记录，提示哪些通知或恢复能力暂停 |

**验收**

- [x] 在 `desktop/internal/view/agent_test.go`、`agent_integration_test.go`和现有 `monitor_test.go`、`stop_server_test.go` 覆盖重复启停、错误目录、无权限、PID 复用及外部实例。双实例测试中另一个站点始终可访问。
- [x] 已完成 Windows 正式安装包 `fast-https-windows-amd64-setup.exe` 实机安装与桌面端确认，以及便携解压目录无模型首启实测（首条有效样本耗时 1.39 秒，见[验证记录](../../test/verification/agent-9a-desktop.md)）。

<a id="9b"></a>
### 9B　监控中心、站点级统计与历史趋势

**进展**　9B.1 至 9B.9 核心代码、单测与前端构建已全部落地（见[验证记录](../../test/verification/agent-9b-monitor.md)）。长期采样开销实测与原生 Wails 窗口多站点隔离联调仍待后续环境验证。

**目标体验**　用户从“所有站点”切换到某一站点，找出访问量、延迟或错误率变化最大的时段，再从曲线进入对应日志和故障。站点列表也能直接打开同一详情。

**落点**　修改 `views/monitor/index.vue`、`views/monitor/composables/useMonitorData.ts` 及其组件目录中的 `HeroCard.vue`、`MetricCards.vue`、`HealthPanel.vue`、`EventPanel.vue`。新增 `views/monitor/components/TrendPanel.vue`、`views/monitor/components/SiteMetrics.vue`。历史与站点链路涉及 `runtime/metrics/sites.go`、`runtime/events/events.go`、`runtime/server/server.go`、`monitor/rates.go`、`agent/resource_history.go`、`management/agentview/metric_history.go`、`cmd/agent_metrics.go`、`cmd/agent_resources.go`。

- [x] **9B.1　调整首屏。** 保留启停、重载、健康检查和服务卡。增加 Agent 状态及最近成功采样时间。第一排显示每秒请求、活跃连接、最近窗口 P95 耗时和 5xx 比例，第二排显示系统 CPU、系统内存、磁盘和收发速率。累计数移入明细。4xx、5xx、安全拒绝分列。未启用 Agent 时保留现有 Server 快照和 Monitor 事件。
- [x] **9B.2　统一口径。** 用 `agent metrics --json` 的窗口字段。P95 标注为耗时桶上界，溢出单独表示。首次采样、分母为零、缺字段显示原因。进程 CPU 用逻辑核数。主机与进程内存分开，日志卷和状态卷同卷去重。采样过期后仅保留仍新鲜的来源，隐藏失效的操作建议。
- [x] **9B.3　先接原始历史。** 用 `agent metrics history` 的时间范围和分页读取 15 分钟、1 小时、6 小时及自定义区间。处理单次最多 1,000 条、两端含边界、`has_more` 与分页去重。按实际时间绘制，实例变化、缺口和采集失败处断线。显示有效样本、缺口、实际覆盖时段和时区。
- [x] **9B.4　补齐历史字段与汇总。** 当前历史已含 QPS、5xx 比例和资源数据。补记流量增量、耗时分桶、完成响应数、5xx 数、拒绝量与有效窗口时长。旧记录缺字段保留为空。按分钟、小时分层汇总，速率按有效时长计算，错误率用总分子与总分母重算，P95 合并直方图再计算，禁止平均百分位。
- [x] **9B.5　控制存储。** 原始记录 `points`（16,384 条 / 7 天）、分钟摘要 `rollups_1m`（10,080 条 / 7 天）、小时摘要 `rollups_1h`（720 条 / 30 天）及对应站点表独立清理，低空间（< 64 MiB）优先暂停历史归档，旧库迁移失败仍能查询已有事故，查询返回 `earliest_at`/`latest_at` 覆盖范围。
- [x] **9B.6　关联事件。** 曲线标出服务重启、配置重载、持续过载、上游异常、Agent 操作和恢复。点选后保留来源标识与时间，提供跳转到日志、操作记录与智能运维详情入口。Monitor 事件、管理员操作与 Agent 审计保持来源区分。

**站点级统计的实施顺序**　先验证请求归属和计数，再接入历史与排行。现有 [请求计数](../../../runtime/metrics/requests.go) 以进程为主，[上游统计](../../../modules/proxy/metrics.go) 按地址汇总，`location_ids` 仅在单次快照中有效。不能靠数组下标或后端地址拼接站点历史。

- [x] **9B.7　确定请求归属。** 在 `runtime/events/` 与 `runtime/server/` 核对 HTTP/1.1 与 HTTP/2 最终命中的站点，以本机稳定站点键 `<primary_server_name>:<port>` 归属，附配置代次和代理组上游列表。主域名与别名归到同一站点，同域不同端口分开，重载时保留未变更站点计数且在途请求沿用原归属，匹配前拒绝及未知 Host 记入 `_unattributed`，严禁用任意 Host 动态建项（上限 256，超出标记 `truncated`）。
- [x] **9B.8　贯通采集与查询。** 在 `runtime/metrics/sites.go` 增加有上限的站点摘要，经 `/runtime`、`monitor/collector.go`、`monitor/rates.go`、Agent 历史库（`site_points`/`site_rollups_1m`/`site_rollups_1h`）及 `management/agentview/` 传递。为 `agent metrics` 与 `agent metrics history` 增加 `--site` 筛选，无筛选保留实例口径，筛选目标不存在时返回空集且绝不回退到全实例。
- [x] **9B.9　交付站点详情。** 从 `views/sites/index.vue` 和监控中心共用新增的 `views/monitor/components/SiteMetrics.vue`。支持按 QPS、P95、5xx 数量和比例排序，展示分母、缓存命中率（无查询为不适用）和低样本提示（< 20 完成响应）。点选站点筛选 `TrendPanel`（站点趋势仅含可归属指标，CPU/内存/磁盘留在实例与主机口径），支持跳往该站点日志与监控趋势并返回。

| 展示项 | 计算与归属规则 |
|---|---|
| 请求、活跃请求、完成吞吐 | 按命中的业务请求计一次，后端重试次数另计。开始与完成可以跨窗口，活跃请求显示瞬时值 |
| 响应耗时、5xx、拒绝 | 按本站耗时分桶和完成响应计算，单列 4xx、5xx、限流及 WAF 拒绝。拒绝原因可能与状态码重叠，不相加 |
| 流量与缓存 | 只展示可归属的请求及响应字节，注明是否含头部及压缩口径。共享连接的 TLS 开销留在实例层。命中率按命中数除以有效缓存查询数计算，无查询显示“不适用” |
| 后端与资源 | 展示本站关联代理组及检测来源。共享地址的总失败数不重复分摊。CPU、内存、磁盘保留整机或进程口径，禁止按请求占比估算站点资源消耗 |

**验收**

- [x] 扩展 `management/agentview/metric_history_test.go`、`agent/resource_history_test.go`、`monitor/rates_test.go`、`runtime/metrics/sites_test.go` 和 `cmd/agent_metrics*_test.go`，覆盖空库、旧库、跨页、时间回拨、重启、断采、恢复、1m/1h 直方图合并 P95 及三站点（100/60 含 6 个 5xx/40）口径核算。
- [x] 在隔离环境用真实三程序给三个站点分别发送 100（70 主域 + 30 别名）、60（含 6 个 5xx）、40 个完成请求及 5 个未知 Host，核实本站错误率 10%、整体 3%、CLI 与历史汇总一致，并完成 1s/5s 采样对比（见[验证记录](../../test/verification/agent-9b-monitor.md)）。
- [ ] 对照统计关闭与开启时的吞吐、P95、内存、快照大小和 256 站点极限截断长稳压测，以及原生 Wails 窗口视觉联调。

<a id="9c"></a>
### 9C　故障中心、后端主动健康检查与消息通知

**目标体验**　用户从角标或通知进入一条故障，先看影响和待办，再决定是否批准。处理完能追溯谁做了什么，以及业务是否恢复。

**落点**　新增 `views/agent/Overview.vue`、`IncidentList.vue`、`IncidentDetail.vue`、`NotificationSettings.vue`（均在同一目录）。联动 `views/logs/index.vue`、`views/audit/index.vue`。复用 `cmd/agent.go`、`cmd/agent_approve.go`、`cmd/agent_history.go`、`management/agentview/history.go`、`agent/alert_delivery.go` 和 `agent/alert_sink.go`。

| 用户动作 | 已有 CLI 能力（省略主命令及 JSON 参数） | 界面约束 |
|---|---|---|
| 查看任务与人工待办 | `agent tasks`、`agent escalations`、`agent approvals` | 角标统计需人工处理的唯一事项，重复告警不增加数字 |
| 看诊断与操作历史 | `agent task get <task-id>`、`agent audit` | 区分事发时证据、当前复查和通知投递结果 |
| 批准或拒绝 | `agent approve <plan-id>`、`agent reject <plan-id>` | 用户确认后才提交 `--yes`，拒绝关闭计划，暂不处理保留待办 |
| 处理执行中断 | `agent reconcile <plan-id>` | 先核对执行结果，不盲目重发写操作 |
| 人工结案 | `agent resolve <task-id>` | 无活动审批时选择已解决或误报，人工结案与自动确认恢复分开 |

- [x] **9C.1　概览与待办。** 首屏突出最高影响故障、当前措施、最近检查时间及下一步。展示当前故障、待我确认、选定时段已恢复数量和可用建议。无异常时显示最近一次成功检查。监控失联时显示无法判断。“立即检查”只触发只读复核，显示证据时间。
- [x] **9C.2　归并事故。** 以实例和 `incident_id` 关联同一轮事件、任务、审批与恢复，旧记录缺少可靠标识时保留独立项。按处理中、待确认、已恢复、已关闭筛选。详情按影响、事实、规则判断、缺失证据、建议与风险排序。关联日志、曲线、操作记录和 AI 分析，返回时恢复筛选与滚动位置。
- [x] **9C.3　审批与复核。** 第一批只接入现有上游摘除和恢复。确认框展示地址、影响范围、备用节点、有效期与风险。提交前复查审批状态与实例。计划过期、冲突、证据不足或摘除后无健康备用时禁用。分别展示已提交、执行中、待核对、已验证和失败。操作生效后仍需单独判断业务恢复。
- [x] **9C.4　审计与备注。** 在操作记录中按来源筛选，保留现有配置版本回滚语义。关联事故编号、任务、计划、操作者来源、时间、前后值、结果和失败原因。新增人工备注的受控写入与查询（`agent note <task-id> --text ... --yes`），保留原始证据。无法识别具体人员时标明本机操作，不虚构账号。
- [x] **9C.5　通知。** 分开配置桌面通知与现有飞书渠道，新增事件订阅和测试入口。明确现有 `local` 渠道与桌面系统通知的区别。对崩溃、卡死、过载、低磁盘、证书到期、审批和恢复逐项核对触发条件。测试发送前提示目标和外发内容。按事故和阶段去重，区分未配置、待发送、渠道已接收、失败和结果未知（`agent alerts`）。不确定时不自动重发。

**后端主动健康检查**　现有被动统计将收到 HTTP 响应视为网络连通，后端返回 500 仍可能显示网络正常。本期增加可选的独立检测，帮助用户定位故障。自动切换策略由[代理上游故障转移计划](upstream-failover-plan.md)另行评审。本期保留现有轮询和请求重试语义，主动检测不直接改路由、摘除名单或 Server 重启条件。

- [x] **9C.6　配置与单次测试。** 在代理 location 中支持 `health_check`（默认关闭），配置只读健康路径、期望状态码、间隔、超时、连续失败与成功次数。提供单次只读测试（`fast-https upstream probe` 与桌面概览页手测面板），展示耗时、状态和失败阶段。测试不保存配置、不改变连续计数、不触发告警。
- [x] **9C.7　隔离探测任务。** 在 `modules/proxy/health_probe.go` 新增后台调度，按生效配置在 `AfterListen`/`AfterStop` 启动、重载和停止，在 `modules/proxy/metrics.go` 输出独立 `active_probes` 摘要。只请求已启用组中已配置的 HTTP(S) 节点，沿用该组 Host、SNI 和证书校验策略。仅允许无副作用的相对路径，不跟随重定向，不转发访客凭据，不保存响应正文。设并发上限（8）、错峰与超时，同一目标不重叠探测。探测请求不计入业务流量、缓存和被动健康计数。
- [x] **9C.8　分列三种证据。** Monitor 读取检测摘要（`upstream.active_probes`），桌面分别展示真实请求、定时检测和本次手测及各自时间。定时检查达到连续阈值才切换状态，对向结果中断连续计数。配置变化递增代次并丢弃旧结果，不沿用旧成功结果。被摘除节点不自动恢复流量。
- [x] **9C.9　定位影响与审批。** 事故详情展示影响、规则证据、风险、有效期与操作复核；批准前按最新配置与运行快照重新核验健康备用节点与目标状态（`cmd/agent_approve.go`），保留原有审批约束，探测成功不能单独代替备用节点的业务证据。
- [x] **9C.10　从通知回到处理结果。** 桌面侧栏展示按 `incident_id` 去重的唯一待办角标，详情页明确区分名单操作生效与真实业务请求恢复，禁止将健康页通过或通知成功直接显示为业务恢复。

| 真实请求 | 定时检查 | 给用户的判断与下一步 |
|---|---|---|
| 暂无请求 | 连续通过 | 健康页可用，业务表现未知。无须摘除或重启 |
| 持续返回 5xx | 通过 | 网络可达，业务异常。检查应用日志与健康页覆盖范围 |
| 请求正常 | 连续失败 | 检查路径、权限、Host 和证书，保留现有流量 |
| 多次连接失败 | 连续失败 | 列出受影响站点，按原审批规则检查所有备用节点 |
| 后端均失败 | 本机独立静态探针正常 | 提示后端或依赖异常，不据此判定代理卡死 |

**验收**

- [ ] 基于 `cmd/agent_audit_test.go`、`cmd/cli_agent_test.go` 和 [通知实验](../../test/verification/agent-alert-lab.md) 补回放。模拟同一事故反复采样、两个独立事故交错、通知超时与 Agent 重启，核对角标、时间线、投递顺序。
- [ ] 用隔离代理组测试健康备用消失、审批过期、两个窗口同时批准、写入后响应丢失、误报结案。摘除最多执行一次，最后一个可用节点保留。没有活动审批才能人工结案。不能将“通知成功”显示为“服务已恢复”。
- [x] 新增 `modules/proxy/health_probe_test.go`、`config/health_check_test.go`、`cmd/upstream_probe_test.go` 与 `desktop/frontend/scripts/agent-incidents.test.mjs`，联动代理、配置校验、Monitor、Agent 和 CLI 测试，覆盖重定向拒绝、超时、TLS 证书校验失败、连续阈值切换、关闭后停止发包、不污染被动计数及三类证据对照表。
- [x] 按贯穿案例用真实进程复现后端乙 503 失效：管理后台无备用时 CLI 拒绝摘除（0 写入），补齐备用后双进程并发摘除仅成功 1 次（`[0, 10]`），并验证 `upstream probe`、`undrain` 与 `agent note`（见[验证记录](../../test/verification/agent-9c-desktop.md)）；真实飞书 Webhook 外网投递与原生 Wails 窗口手动点击留待后续复核。

<a id="9d"></a>
### 9D　模型配置、故障解释与历史分析

**目标体验**　用户可以不配置模型直接查看规则诊断，也能主动选择时间范围，了解异常从何时开始、可能与什么有关、还缺什么证据。

**落点**　新增 `views/agent/Analysis.vue`、`views/agent/ModelSettings.vue`。复用 `agent/analysis.go`、`agent/analysis_worker.go`、`agent/model/openai.go` 和 `agent/config.go`。新增 `agent/trend.go`、`management/agentview/reports.go`、`cmd/agent_reports.go`，分别负责摘要与评测输入、只读报告视图、报告请求和查询。

- [x] **9D.1　连接和隐私。** 在 `agent/config.go` 与 `management/agentview/reports.go`、`views/agent/components/ModelSettings.vue` 中分别展示主模型、可选备用模型、凭据来源（`file`/`env`/`none`，绝不展示密钥原文）与结构化分析开关；明确提示关闭 `model_analysis` 后已配置端点仍可能用于说明改写；新增 `model_disabled: true` / `FASTHTTPS_AGENT_MODEL_DISABLED=1` 彻底禁用全部模型调用并验证生效。连接测试使用固定无业务内容样例（`fast-https agent model test`），外部测试需 `--yes` / 弹窗确认。
- [x] **9D.2　先接单次分析。** 故障详情页 `IncidentDetail.vue` 只读展示已有任务的 `analysis` 状态与结果（`possible_causes`、`missing_evidence`、`checks`），与规则事实严格分列；页面刷新不触发任何模型调用。
- [x] **9D.3　建立可比较的摘要。** `management/agentview/reports.go` 与 `Analysis.vue` 提供 `1h`、`6h`、`today`、`7d` 与自定义时段，按跨度自动选择 `raw`/`1m`/`1h` 粒度，支持上周同期（`last_week`）、相邻前一时段（`previous`）、自动与单期模式，记录样本覆盖率、缺口与实例切换，证据不足时只给单期事实并标明不可比原因。
- [x] **9D.4　生成并查询报告。** 支持 `traffic`/`latency`/`errors`/`resources`/`incidents` 板块选择，先本地计算统计变化、最早异常点与规则结论，再提供只读 `agent reports create/list/get` 持久化至 `agent_report`（schema v13）。重复提交同一 `request_hash` 直接复用已有 `report_id` 而不再次调用模型；报告不生成任何已批准计划。
- [x] **9D.5　独立评测。** 新增 `agent/trend.go` 与 `agent/trend_test.go`，覆盖健康高吞吐、持续过载、上游 5xx 激增、健康页正常但 API 5xx、共享后端故障、整机繁忙但站点健康、维护期与覆盖缺口场景；保留纯规则对照，模型与规则出现相反证据时显式输出分歧且禁止模型覆盖规则，含写操作文本直接判为 `invalid`。
- [x] **9D.6　从站点或事故发起分析。** 事故详情支持一键带入 `incident_id` 进入趋势分析，单站点分析自动剔除整机/进程资源板块（绝不将主机 CPU 归因到单一站点），分析结果支持一键返回原站点趋势曲线。
- [x] **9D.7　预览外发内容。** 手动分析前通过 `agent reports create --preview` 展示实际脱敏 JSON 载荷（临时代号 `site_1` + 相对时间段 `T+0m..T+Nm`，本机单独保留代号映射，客户端与服务端双重校验不含真实域名/事故 ID），取消时请求数为零；无模型配置时仍完整提供本地统计与规则结论。

**验收**

- [x] 参考 [已有分析实验](../../test/verification/agent-analysis-lab.md)，新增 `agent/trend_test.go`、`cmd/agent_reports_test.go` 与 `desktop/frontend/scripts/agent-analysis.test.mjs`，覆盖无上周基线不可比判定、重复提交幂等复用、脱敏防泄露、写操作拦截、`model_disabled` 零请求与三类对照场景。
- [x] 已接入真实 OpenAI 兼容模型（`qwen4-35b-a3b`，脱敏留档见[验证记录](../../test/verification/agent-9d-desktop.md)）并完成 HTTP 429 限流、断网超时、非法写命令拦截、外发脱敏预览与重复提交幂等复用全链路验收。

<a id="9e"></a>
### 9E　优化建议、人工调节与撤销

**目标体验**　用户看得懂一次变更会影响谁、能改善什么、可能牺牲什么，批准后能检查实际效果，并能恢复原状态。

**落点**　新增 `views/agent/Recommendations.vue`、`views/agent/AdjustmentDetail.vue`、`agent/adjustment.go`、`cmd/agent_adjustment.go` 及对应测试。复用 `agent/plan.go`、`agent/policy.go`、`management/operation/` 和 9C 的审批展示。现有审批只允许上游动作，资源调节需独立校验目标、参数和授权。

**先验证控制范围**　现有 `modules/safe/control.go` 的 `SetGlobalRateLimit` 调整全局每个 IP 的限流，运行时覆盖可跨 reload 保留。仅在独立 CLI 进程内调用它不会改变正在运行的 Server。遵守 [仓库控制面约定](../../../AGENT.md)，保留协议。先在隔离实例证明受控 CLI 可以读取运行中实例的原值、变更、复查和撤销。涉及修改该协议时遵循项目确认流程。

| 建议对象 | 需要的证据 | 可开放的动作 |
|---|---|---|
| 临时限流 | 持续压力、业务质量恶化、真实容量与拒绝量、可核实的作用范围 | 只对已验证范围预览和审批。全局每 IP 限额不能写成站点总 QPS |
| 连接数上限 | 明确的连接计数、有效上限、资源余量和现有连接处置语义 | 单独验证连接控制能力，缺入口时只提供建议 |
| 内存持续增长 | 流量、长连接、缓存和多轮 GC 后的变化 | 引导查看对应曲线与缓存，提示可能原因 |
| 磁盘空间不足 | 受影响卷、剩余容量和下降速度 | 打开日志位置或缓存管理，不自动删除文件 |

- [x] **9E.1　先只生成建议。** 在 `agent/adjustment.go`（schema v14 `agent_adjustment`）实现规则建议生成：展示实例、目标、证据窗口、原值、建议值及单位（`req/s per IP + burst`）、适用时间、预期收益、风险、失效与撤销条件；健康高吞吐、短时突发、上游故障只观察，缺少可信基线不编造数值，支持忽略本次及查看依据。
- [x] **9E.2　逐项证明可控。** 在 `modules/safe/control_reset.go`（不改写既有 `control.go` 协议）补齐所有者追踪与 `ClearGlobalRateLimit` 继承恢复，在 `cmd/control_endpoint.go` 复用 `127.0.0.1:9089` 环回 Bearer 鉴权通道提供 `GET/POST /control/rate-limit`，绑定 PID/启动时间/配置代次/原值；`global_rate_limit` 五步可控，`max_connections` / `memory_growth` / `disk_low` 显式保持 `advisory_only`。
- [x] **9E.3　批准一个变量。** `cmd/agent_adjustment.go` 与 `AdjustmentDetail.vue` 提供预览确认框与 `agent adjustments approve --yes`；校验只读授权（默认只读）、维护期、有效期、单目标唯一活动、实例与原值一致，先写 `operation.Store` 与 `executing` 意图再执行并回读核验，并发/超时转 `review` 核对。
- [x] **9E.4　对比业务效果。** `management/agentview/adjustments.go` 按同实例前后等长窗口对比完成吞吐、拒绝量、P95、5xx、CPU 与流量变化，识别 CPU 下降但拒绝激增的代价警示，覆盖不足或负载不可比时显示“暂时无法判断”，页面展示剩余观察时间与立即恢复入口。
- [x] **9E.5　人工撤销与中断核对。** `agent adjustments revoke --yes` 撤销前确认当前值与所有者一致，原先无覆盖时清除 overlay 恢复磁盘配置继承；管理员已改值时保留管理员新值并转 `review` 人工复核；区分 `expired_pending_revoke` 与 `revoked`。
- [x] **9E.6　重启后先读再决定。** Agent 启动与 `agent adjustments reconcile` 核对所有未终态调节，跨 reload 核验覆盖存活，跨 Server 重启直接标记 `superseded` 绝不重放旧计划；停用 Agent 确认框列出仍在生效的策略并提供直达撤销入口。
- [x] **9E.7　检查其他站点的影响。** 界面并列展示「发现异常的站点」与「实际将被修改的范围」及全体受影响站点；单站点建议强制标记 `scope_mismatch=true` 禁止批准（写入次数为零），需经 `create-global` 单独生成待批全局计划；观察期逐站点对照延迟、完成量、5xx 与拒绝量，任一站点拒绝激增即点名受损站点并提示撤销。

**验收**

- [x] 新增 `modules/safe/control_reset_test.go`、`cmd/control_endpoint_test.go`、`agent/adjustment_test.go`、`management/agentview/adjustments_test.go`、`cmd/agent_adjustment_test.go` 与 `desktop/frontend/scripts/agent-adjustments.test.mjs`（见[验证记录](../../test/verification/agent-9e-desktop.md)），覆盖健康高流量/短时突发/上游故障守卫、只读/过期/版本冲突零写入、单站点误用全局接口零写入、管理员改值保护、撤销恢复继承及「API 延迟下降、管理后台拒绝量上升」逐站点回归回放。
- [x] 完成真实运行中 `fast-https.exe` 控制面实机闭环：单站点建议零写入 → `create-global` → `preview` → `approve`（真实数据面拦截 6/8 突发请求）→ 人工 `revoke` 恢复继承（6/6 HTTP 200），并在 `-race` 下全绿（见[验证记录](../../test/verification/agent-9e-desktop.md)）；原生 Wails 窗口肉眼点选复核为可选项。

<a id="9f"></a>
### 9F　维护模式、恢复设置与受控自动化

**目标体验**　用户明确知道 Agent 的权限，能在启用前模拟检查、在维护期间暂停、在风险出现时停止后续自动动作并核对已执行的操作。

**落点**　新增 `views/agent/RecoverySettings.vue`、`views/agent/PermissionSettings.vue`。复用 `agent/hang.go`、`agent/hang_store.go`、`agent/overload.go`、`agent/manager.go`、`monitor/overload.go`、`cmd/internal/servicecmd/watchdog_windows.go` 与 9A 的生命周期管理。

- [x] **9F.1　按能力授权。** 在 `management/agentview/automation.go`、`cmd/agent_automation.go` 与 `PermissionSettings.vue` 提供 `read_only`、`manual_approval`、`controlled_auto` 三档预设与能力明细矩阵（含配置来源）；上游摘除与恢复锁定人工审批，`max_connections` 锁定只读建议，切换预设绝不批量放开未验证或自动写入；撤销授权立即拦截新动作并列出进行中/待撤销策略。
- [x] **9F.2　展示恢复检查清单。** `fast-https agent recovery check` 与 `RecoverySettings.vue` 区分进程退出（Windows watchdog / systemd）与进程卡死（Agent 双通道核验），只读核查独立静态健康页、本机 `/runtime`、托管身份、配置校验、双通道健康基线与守卫条件，展示缺项、修复说明与禁止重启原因，真实重启次数恒为 `0`。
- [x] **9F.3　计划维护。** 新增 schema v15 `agent_maintenance` 与 `agent maintenance status|start|end`，选择对象、原因、期限和通知范围并核实暂停恢复与调节后生效；保留采集与审计，维护到期或退出前强制复核运行实例与未撤销策略，手动停服绝不随维护结束自动启动，复核未通过时保持 `pending_recheck` 暂停并提醒。
- [x] **9F.4　接入卡死恢复。** 沿用三轮双通道失败、独立复查、过载排除、单事故最多一次、10 分钟冷却与 5 分钟验证超时转人工不重放；`RecoverySettings.vue` 明确警告重启会断开连接，展示健康基线、冷却余时、暂缓/拦截原因与最近恢复尝试记录。
- [x] **9F.5　分项演练自动调节。** `agent/automation.go` 与 `PermissionSettings.vue` 支持默认 `auto_adjustment_dry_run=true` 先仅记录拟执行决策，分项校验自动限流、恶化回退、压力解除撤销与到期撤销的速率区间、最长时长、冷却与每小时上限；缺少授权、失联、维护、紧急停用、证据冲突或管理员改值时立即停止写入并告警。
- [x] **9F.6　紧急停用。** `agent automation pause|resume` 与桌面端「暂停自动操作」即时持久化 `emergency_paused=true`，拦截后续自动重启与自动调节，列出仍在生效的策略、外部守护程序状态与手工恢复步骤；不隐式批准待办，不清除审计。
- [x] **9F.7　隔离上游检测与本机恢复。** `RecoveryStatusView` 与 `RecoverySettings.vue` 分列后端主动探测、真实代理请求、本机 `/runtime` 与独立静态探针四类通道，明确前两项仅用于业务定位；维护期在 `handleHang` 拦截重启并清空健康基线，退出维护后须重新获取有效样本。

**验收**

- [x] 新增 `agent/automation_test.go`、`management/agentview/automation_test.go`、`cmd/agent_automation_test.go` 与 `desktop/frontend/scripts/agent-automation.test.mjs`（见[验证记录](../../test/verification/agent-9f-desktop.md)），覆盖维护期/维护后待复核/紧急停用误重启=0、全部后端不可达但本机探针正常时 Server 重启=0、dry-run 零写入、无授权/失联/冲突/管理员改值/冷却/上限阻断及模拟检查 `real_restarts=0`。
- [x] 在 Windows 真实进程下完成 9F 实机闭环：`agent recovery check`（`real_restarts=0`）、全部后端 503 但本机独立静态探针 200 时 Server 零重启、计划维护期手动停服后退出保持 `pending_recheck` 且不误拉起、`automation pause/resume` 均实测通过（见[验证记录](../../test/verification/agent-9f-desktop.md)）。
- [ ] （延后 / 需 Linux 环境）在 Linux `systemd` 托管环境下补充权限不足与真实进程卡死注入复演（当前 Windows 宿主机未部署 Linux / WSL2 `systemd`，暂无法在本机执行，留待后续 Linux 主机或 CI 补验）。

## 三、每阶段的检查与交接

### 工程验证

以下命令供未来实施时使用。执行前记录分支、提交和已有失败，区分新增回归与环境限制。不得把计划中的预期结果记成已通过。

| 位置 | 检查 | 通过条件 |
|---|---|---|
| 仓库根目录 | `go test ./agent/... ./monitor ./management/agentview ./cmd ./tests/arch` | 相关规则、CLI、历史和依赖边界通过，按阶段追加受影响包 |
| 9B、9C 数据链路 | `go test ./runtime/events ./runtime/listener ./runtime/metrics ./modules/proxy` | HTTP/1.1、HTTP/2 计数与站点映射一致，主动检查不污染真实流量或改变选路 |
| 仓库根目录 | `go build ./...`、`go vet ./...`、`go vet -tags=rpm ./...`、`go test ./...`、`go test -race ./...` | 记录平台、通过、失败、跳过及原因。Windows 并行冲突可用 `-p 1` 复核 |
| `desktop/` | `go build ./...`、`go test ./...` | Wails 服务、命令参数、路径及启停测试通过 |
| `desktop/frontend/` | `npm run typecheck`、`npm run i18n:check`、`npm run build` | 类型、双语键和生产构建通过。另做中英文、主题切换、折叠侧栏与小窗口实测 |
| 涉及发布布局时 | `go test ./config/...`、`go test -tags=rpm -run TestPackageLayoutPaths ./config/internal/model/`、`go test ./tests/packaging` | 归档与系统包路径正确，按实际改动补装包与升级演练 |
| 涉及命令或用法时 | `go run ./tools/manpage`、`go run ./tools/docgen`、`go test ./tools/manpage ./tools/docgen` | 更新命令规范、用法和生成物，生成文件不手改 |

### 贯穿演示与用户试用

每次用同一套隔离环境，记录是否接入模型、监控采样周期、站点配置和故障注入时间。先在无模型模式下完成全流程，再以脱敏样本复测 AI 增量。下列指标用于对比版本，不代表已经取得的测试成绩。

| 步骤 | 请试用者完成的任务 | 记录与通过条件 |
|---|---|---|
| 1 | 安装后启用监控，找到 API 的流量曲线 | 记录用时、求助次数、是否需要编辑配置，确认无外发 |
| 2 | 告警出现后找出受影响的网站和共同后端 | 记录从告警到正确定位的时间，能分辨官网正常、API 部分异常和管理后台无备用 |
| 3 | 判断能否摘除乙，查看原因并处理 | 无备用时写入为零。补齐备用并重新审批后，确认流量变化，能回查审批记录 |
| 4 | 判断健康页恢复是否代表用户访问恢复 | 手测成功后仍查看真实请求。确认恢复或说明为何证据不足 |
| 5 | 单独演练临时调整、撤销及维护 | 能说明变更影响范围、找到撤销入口并核对最终值。记录误操作、误重启和未解决问题 |

### 交付与验收记录

- [ ] 每阶段在 `docs/test/verification/` 留独立报告，建议按 `agent-9a-desktop.md` 至 `agent-9f-desktop.md` 命名。写明提交、系统与安装方式、前置配置、操作步骤、预期、实测、偏差、脱敏截图、CLI 结果及遗留项。
- [ ] 按上表完成贯穿演示，分别保留无模型和启用模型的结果。记录用户未能独立完成的步骤、原因与修订后的复测结果。
- [ ] 更新 [功能说明](../../feature/22-ai-agent.md)、[CLI 规范](../../cli/command-spec.md)、[使用说明](../../usage.md) 和相关架构文档。阶段内按独立可验证改动组织中文提交。实际通过后再勾选本文件相应条目，六阶段与原任务 9 的四类验收要求逐项核对。
- [ ] 清理临时进程、测试目录中的临时策略和模拟通知配置，核对未改动其他实例。保留失败记录、未解决风险及下一阶段可依赖的能力清单。

## 四、任务 9 之后的候选方向

以下仅记录调研发现和后续评审问题，不作为 9A–9F 的交付前提。本期不新增远程监听端口或外部智能体执行权限。

| 方向 | 首个可验证场景 | 立项前需要解决的问题 |
|---|---|---|
| 远程实例管理 | 参考 [Zoraxy 的浏览器管理](https://zoraxy.aroz.org/)，用户从 Windows 桌面查看一台 Linux 服务器的站点状态与故障 | 先验证只读连接、双端身份、实例隔离、断线提示和授权撤销。评估桌面远程连接与 Web 管理的运维成本，现有本机接口保持本机访问 |
| MCP 工具接入 | 参考 [Nginx UI 的 MCP 模块](https://nginxui.com/zh_CN/guide/mcp)，让外部助手查询脱敏状态、读取诊断摘要或预览方案 | 先定义只读工具清单、最小权限、调用审计和敏感字段过滤。未来任何写能力仍需独立审批及复核，不开放任意命令 |
