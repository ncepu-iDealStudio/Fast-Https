# 开发文档索引

面向本项目的开发者。产品功能说明在 [`docs/feature/`](../feature/README.md)。

## 开发指南

| 编号 | 文档 | 内容 |
| --- | --- | --- |
| 0 | [0-environment-and-build.md](0-environment-and-build.md) | 环境搭建、构建、运行、Docker |
| 1 | [1-testing.md](1-testing.md) | 测试体系：单元/E2E/-race/基准/架构守卫 |
| 2 | [2-code-standards.md](2-code-standards.md) | 分层约束、并发约定、提交与文档同步规范 |
| 3 | [3-config-development.md](3-config-development.md) | 如何新增一个配置项（schema 到验收） |
| 4 | [4-debugging.md](4-debugging.md) | 日志五路、性能剖析、常见问题排查 |
| 5 | [5-release.md](5-release.md) | 发布流程：GoReleaser/RPM/Docker 与发布前清单 |
| 6 | [6-hardening-impact.md](6-hardening-impact.md) | 边界加固与性能基线的修复清单、对既有部署的影响、升级检查清单 |

## 过程与规划文档

按实施状态分成两个目录：`plans/` 只放尚未实施或尚未完成的方案，`archive/` 放已经落地的方案留档。

### 未实施的计划（plans/）

| 文档 | 内容 |
| --- | --- |
<<<<<<< HEAD
| [remediation-backlog.md](plans/remediation-backlog.md) | 9 份计划的待办汇总，按难度分 4 层、共 47 条，只列要做什么不写做法 |
| [v1.5.0-plan.md](plans/v1.5.0-plan.md) | 1.5.0 数据面功能收口：ACME、site 命令组、安全加固、测试与性能（当前迭代） |
| [agent-refactor-plan.md](plans/agent-refactor-plan.md) | 原常驻智能体方案。对应的产品设计稿已删除，不再作为现行方案；已实现的控制面见 [product-design-latest.md](../product-design-latest.md) 第 8 节 |
| [performance-slimming-plan.md](plans/performance-slimming-plan.md) | 精简与性能优化计划（精简部分已落地，性能与稳定性分期未完成） |
| [fhs-layout-plan.md](plans/fhs-layout-plan.md) | 运行期目录改成 FHS 分离布局（阶段 0、1 已实施：常量拆分 + deb/rpm/apk 走 `/etc`、`/var/log`、`/run`；升级迁移待实测） |
| [upstream-failover-plan.md](plans/upstream-failover-plan.md) | 代理上游故障转移：多地址、健康检查、负载均衡（R8，未排期） |
| [config-autoreload-plan.md](plans/config-autoreload-plan.md) | 配置文件自动重载：watch + 防抖 + 复用 reload 链路（R7，暂缓） |
| [cli-monitor-followup.md](plans/cli-monitor-followup.md) | CLI 与 Monitor 改造计划落地后的遗留：未跑的验收、文档过时、可选的 `cert renew` |
| [desktop-console-wails3-plan.md](plans/desktop-console-wails3-plan.md) | 桌面管理端：Wails v3 单窗口应用，无托盘，含 NSIS 与 Linux desktop deb 打包（实施中） |
| [edge-case-hardening-plan.md](plans/edge-case-hardening-plan.md) | 边界加固的**功能需求**：符号链接策略、未知 SNI 兜底、XFF 与 hop-by-hop、压缩协商、Windows 保留名、reload 原子性、拒绝日志字段（代码完成待实测，影响说明见 [6-hardening-impact.md](6-hardening-impact.md)） |
=======
| [tech-debt-master-plan.md](plans/tech-debt-master-plan.md) | 全仓库技术债务总清单：基线失败测试、安全/并发/性能隐患、必须补齐的功能、CI/打包/依赖/文档债务，统一编号与分期里程碑，并复核既有安全计划状态 |
| [security-and-bugfix-followup.md](plans/security-and-bugfix-followup.md) | 安全漏洞与程序缺陷修复的遗留项：S-01 ~ S-30 复核后仍未闭环的 23 个子项（走私边界、缓存续期、限流放行、状态锁、权限、托盘退出、PID 校验等） |
| [performance-followup.md](plans/performance-followup.md) | 精简与性能优化的遗留项：M0 基线、日志降本、HTTP/1 热路径、代理 I/O、并发与结构收敛 |
| [upstream-failover-plan.md](plans/upstream-failover-plan.md) | 代理上游故障转移：多地址轮询与拨号故障转移已支持，后续范围见计划 |
| [config-autoreload-plan.md](plans/config-autoreload-plan.md) | 配置文件自动重载：watch + 防抖 + 复用 reload 链路（R7，暂缓） |
| [cli-monitor-followup.md](plans/cli-monitor-followup.md) | CLI 与 Monitor 改造计划落地后的遗留：未跑的验收、文档过时、可选的 `cert renew` |
| [agent-monitoring-recovery-plan.md](plans/agent-monitoring-recovery-plan.md) | AI Agent 实时监控、崩溃/卡死恢复、负载告警与资源管理阶段计划（任务 1–8 已完成；剩余任务 0 Linux 系统级装包验收与任务 9） |
| [智能运维 Agent 开发计划（9A–9F）](plans/agent-task-9-desktop-plan.md) | 桌面启用、站点级监控、后端主动健康检查、故障审批、AI 分析、调节与撤销、维护和受控自动化，含多站点验收与用户试用流程 |
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8

### 已实施的方案（archive/）

已完成的工作移到这里留档，正文保持原样不改写，只作为历史记录。

| 文档 | 内容 |
| --- | --- |
| [ai-agent-execution-plan.md](archive/ai-agent-execution-plan.md) | AI Agent 第一阶段执行计划 A1–A6（已实施；现行功能见 [22-ai-agent.md](../feature/22-ai-agent.md)） |
| [ai-agent-server-gap-plan.md](archive/ai-agent-server-gap-plan.md) | 为 Agent 补齐 Server / Monitor / 管理核心 C1–C7（已实施：只读字段、热路径计数、上游摘除与 CLI 证书续期通道） |
| [security-and-bugfix-plan.md](archive/security-and-bugfix-plan.md) | 全量安全漏洞与程序缺陷修复计划 S-01 ~ S-30（主体随 `1635e72`、`ce14248` 落地；2026-12-23 复核后的未闭环子项见 [plans/security-and-bugfix-followup.md](plans/security-and-bugfix-followup.md)） |
| [performance-slimming-plan.md](archive/performance-slimming-plan.md) | 精简与性能优化计划（依赖/死代码精简、P0 稳定性、上游连接池已落地；brotli 改为保留并接入协商；遗留项见 [plans/performance-followup.md](plans/performance-followup.md)） |
| [edge-case-hardening-plan.md](archive/edge-case-hardening-plan.md) | 边界加固的**功能需求**：符号链接策略、未知 SNI 兜底、XFF 与 hop-by-hop、压缩协商、Windows 保留名、reload 原子性与在途请求、拒绝日志字段、431/413、空 body 连接复用（R-01 ~ R-13 全部实现） |
| [desktop-console-wails3-plan.md](archive/desktop-console-wails3-plan.md) | 桌面管理端：Wails v3 单窗口 + 后台托盘，NSIS 与 Linux desktop deb 打包（功能已发布；剩余 Linux/托盘实机验证） |
| [v1.5.0-plan.md](archive/v1.5.0-plan.md) | 1.5.0 数据面功能收口：ACME、`site` 命令组、安全加固、测试与性能（1.5.0 已发布，全阶段随版本落地） |
| [fhs-layout-plan.md](archive/fhs-layout-plan.md) | 运行期目录改成 FHS 分离布局（阶段 0、1 已实施并随包发布；升级迁移实测与专用用户/sandbox 阶段未启动） |
| [architecture-convergence-plan.md](archive/architecture-convergence-plan.md) | 架构收敛计划（阶段 0-4 已完成，4b 快照化已做，阶段 5 按需） |
| [iteration-plan.md](archive/iteration-plan.md) | 迭代计划与回归项（R1-R6、R9 已落地；R7 暂缓，R8 未做） |
| [guardianwaf-adoption.md](archive/guardianwaf-adoption.md) | GuardianWAF 接入方案（2026-10-25 已实施，版本记录以 go.mod 为准） |
| [acme-certmagic-plan.md](archive/acme-certmagic-plan.md) | 用 certmagic 取代 shell/.acme.sh 的 ACME 方案（1.5.0 已实施：`modules/certmanager`） |
| [acme-hot-reload-plan.md](archive/acme-hot-reload-plan.md) | ACME 管理器热重载：reload 按差异重建证书申请/续期任务，不再需要 stop + start（2026-11-05 已实施） |

### 实测清单（plan-test/）

计划里"必须真实环境执行"的部分单独抽出来，每份都能独立执行并留下记录。

| 文档 | 覆盖 |
| --- | --- |
| [1-edge-case-hardening.md](plan-test/1-edge-case-hardening.md) | 边界加固 R-01 ~ R-13 的真环境验证（431、413、压缩长度、XFF、hop-by-hop、符号链接、默认证书） |
| [2-v1.5.0-performance.md](plan-test/2-v1.5.0-performance.md) | 阶段 5 性能基线：压测、goroutine 长稳、PGO 对照、基线表填写 |
| [3-platform-and-gates.md](plan-test/3-platform-and-gates.md) | 跨平台复跑、`-race` 门槛、两个既有失败的处理决策 |
| [4-test-report-2026-12-26.md](plan-test/4-test-report-2026-12-26.md) | 本轮实测结果：边界加固逐项结论、阶段 5 压测与 PGO 数据、4 个发现的问题 |

## 参考文档（docs 根目录）

- [architecture-map.md](../architecture-map.md) — 当前 package 盘点与依赖方向
- [about.md](../about.md) — 启动与运行逻辑（含流程图）
- [nginx-core-gap.md](../nginx-core-gap.md) — 与 Nginx 核心功能对比
- [product-design-latest.md](../product-design-latest.md) — 当前产品设计（只记录已经实现的行为）
- [fast-https AI agent功能设计与开发规范.md](../fast-https%20AI%20agent功能设计与开发规范.md) — AI Agent 总体设计与技术规范

## 约定速览

- 分支：功能开发在 `develop`，发布合入 `master`。
- 提交：conventional commits，中文主题（`feat(proxy): ...`），一类改动一个 commit。
- 每次提交前：`go build ./... && go vet ./... && go test -race ./...` 全绿。
- 行为变化同步 `archive/iteration-plan.md`；结构变化同步 `../architecture-map.md`；功能变化同步 `../feature/` 对应篇章。
