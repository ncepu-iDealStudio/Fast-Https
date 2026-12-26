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

### 已实施的方案（archive/）

已完成的工作移到这里留档，正文保持原样不改写，只作为历史记录。

| 文档 | 内容 |
| --- | --- |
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

## 约定速览

- 分支：功能开发在 `develop`，发布合入 `master`。
- 提交：conventional commits，中文主题（`feat(proxy): ...`），一类改动一个 commit。
- 每次提交前：`go build ./... && go vet ./... && go test -race ./...` 全绿。
- 行为变化同步 `archive/iteration-plan.md`；结构变化同步 `../architecture-map.md`；功能变化同步 `../feature/` 对应篇章。
