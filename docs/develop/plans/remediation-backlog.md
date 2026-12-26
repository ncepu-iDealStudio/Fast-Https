# 修复与收口任务清单

生成日期：2026-12-26。来源：`docs/develop/plans/` 下全部 9 份计划文档。

本文只列**要做什么**，不写怎么做。按实施难度从低到高分成四层，
每层内的条目可以独立提交、独立验收。

排序依据：改动面大小、是否触碰热路径、是否引入新状态、是否需要
外部环境（Docker / 实机 / 多平台）。

> 状态口径：以各计划文档**自身声明**为准，已标注「已完成 / 已落地」的
> 条目不列入。本轮未逐条回归代码复核，个别条目可能已部分完成，
> 开工前先确认一次。

## 第 1 层：简单（单点改动、低风险、不碰热路径）

| ID | 要修的内容 | 来源 |
| --- | --- | --- |
| S-01 | 补 `tls.default_certificate` 生效路径的测试；现有测试只覆盖「回落第一张」 | edge-case R-03 |
| S-02 | 补同名多证书按客户端能力选择的测试 | edge-case R-04 |
| S-03 | 补 `resetEventState` 的独立单测；目前只有端到端间接覆盖 | edge-case R-08 |
| S-04 | 补并发 reload 的测试 | edge-case R-09 |
| S-05 | `usage.md` 补齐 6 个新配置项，以及 431 对应的限额表行 | edge-case R-03/R-04/R-11 |
| S-06 | `dynlog.LogRegister` 只 append 不重置，reload 后访问日志字段成倍重复 | performance-slimming P0 |
| S-07 | `LisType == PROXY_TCP(3)` 与实际写入的 `2` 不一致，tcp 分支永不进入 | performance-slimming P0 |
| S-08 | `ssl`（非 h2）监听把 `h2` 放进了 `NextProtos` | performance-slimming P0 |
| S-09 | `Authorization` 解析缺少长度检查 | performance-slimming P0 |
| S-10 | 补 `logrotate` 配置；日志进 `/var/log` 后当前无大小上限 | fhs-layout |
| S-11 | 记录 `go test -p 1 ./...` 的全绿结果（V1） | cli-monitor V1 |
| S-12 | 记录 `go test -race ./...` 全量结果（V2） | cli-monitor V2 |
| S-13 | 跑 `FASTHTTPS_E2E_RUNTIME=1` 下的 runtime 用例（V7） | cli-monitor V7 |
| S-14 | 补 `NOT_SUPPORTED` 命令壳（退出码 11），避免续期不可用时只报「未知命令」 | cli-monitor F2 |

## 第 2 层：中等（跨文件、需要设计判断、或依赖外部环境）

| ID | 要修的内容 | 来源 |
| --- | --- | --- |
| M-01 | 非法 `Content-Length` 直接 panic，单请求可打死进程 | performance-slimming P0 |
| M-02 | 请求协程内 `logger.Fatal`（`os.Exit`）需改为可恢复的失败路径 | performance-slimming P0 |
| M-03 | `TryFixHeader` 是空实现，超长 header 无法拼装，需明确是拒绝还是实现 | performance-slimming P0 |
| M-04 | 清理无用依赖与死包，`go mod tidy` 收敛 | performance-slimming §3 |
| M-05 | 两个既有失败用例：`TestSiteAddDuplicateCLI` 语义与用例不一致；`TestNoExecInProduction` 白名单未覆盖「拉起自身进程」 | cmd / tests/arch |
| M-06 | 补阶段 5 的三项验收：基线写入 README、`-race` 协程断言、PGO 前后数据 | v1.5.0 阶段 5 |
| M-07 | deb / rpm 真实升级迁移验证（旧 `/usr/share` 配置迁到 `/etc`） | fhs-layout 阶段 2 |
| M-08 | 专用用户与 sandbox 落地 | fhs-layout 阶段 3 |
| M-09 | 补齐 V3 发行版容器实装（deb/rpm/apk 装、升、卸 + Monitor 单元） | cli-monitor V3 |
| M-10 | 补齐 V4 `goreleaser check` | cli-monitor V4 |
| M-11 | 补齐 V6 DSH 只读 SSH 五项检查，确认 stdout 只有一个 JSON | cli-monitor V6 |
| M-12 | 补齐 V8 Monitor 隔离环境七条核对 | cli-monitor V8 |
| M-13 | 补齐 V9 Monitor 手工场景（停服、5xx 升高、只起 Monitor） | cli-monitor V9 |
| M-14 | 补 Linux 侧与 Windows 同口径的压测数据（V10） | cli-monitor V10 |
| M-15 | 托盘交互、无边框拖拽在 Windows 实机验证 | desktop-console 待办 |
| M-16 | Linux 桌面端 GTK4/WebKitGTK 与菜单入口实机验证 | desktop-console 待办 |
| M-17 | 桌面端单实例保护 | desktop-console 待办 |
| M-18 | 版本号、README 中英双版、发布清单独项收口 | v1.5.0 阶段 6 |
| M-19 | 桌面端打包（NSIS 组件页、deb 安装后菜单可见） | desktop-console 验收 |

## 第 3 层：较难（触碰热路径或并发模型）

| ID | 要修的内容 | 来源 |
| --- | --- | --- |
| L-01 | 日志降本：H2 每帧调试串、每条日志一个 goroutine、热路径颜色串先求值 | performance-slimming P1 |
| L-02 | HTTP/1 热路径：响应生成与请求解析的字符串拼接、读缓冲分配、MIME 查表、location 匹配顺序 | performance-slimming P2 |
| L-03 | HTTP/2 写路径：窗口为 0 时忙等自旋、每帧 O(n²) 拷贝、stream 清理、锁竞争 | performance-slimming P3 |
| L-04 | 代理 I/O：上游连接池扩展、`ChangeHeader`/`ReadBytes` 多次全量拷贝、热路径 `fmt.Println`、`InsecureSkipVerify` 可配置 | performance-slimming P4 |
| L-05 | 并发与全局配置：accept 锁改原子标志、`safe` 计数分片、配置快照发布消除 reload 竞态 | performance-slimming P5 |
| L-06 | 剩余结构收敛：`websocket → proxy` 抽公共接口、`request → listener` 最小接口、`static/proxy → appfirewall` 走钩子注入 | performance-slimming §5 |
| L-07 | 建立可对比的性能基线（benchmark + pprof + 静态/代理基线） | performance-slimming M0 |

## 第 4 层：复杂（新功能或大架构）

| ID | 要做的内容 | 来源 |
| --- | --- | --- |
| X-01 | `proxy_pass` 支持多上游地址列表（含可选权重）与配置校验 | upstream-failover |
| X-02 | 被动健康检查：失败/超时计数熔断 + 半开恢复；主动探测作为可选 | upstream-failover |
| X-03 | 负载均衡策略（轮询 / 最少连接），连接池键从单地址改为地址组 | upstream-failover |
| X-04 | 幂等失败重试与 `proxy_next_upstream` 式开关；全部节点失败时保留兜底错误页 | upstream-failover |
| X-05 | 上下游语义确认：会话保持是否进首版、健康探测判定标准是否配置化 | upstream-failover 开放问题 |
| X-06 | 配置文件自动重载：watch + 防抖，复用现有 reload 全链路 | config-autoreload |
| X-07 | `cert renew` 子命令（需先过安全评审：令牌、回环、域名白名单、私钥不外泄） | cli-monitor F1 |

## 排除项（不列入任务）

| 文档 | 原因 |
| --- | --- |
| `agent-refactor-plan.md` | 文首声明其所依据的产品设计稿已删除，**不再作为现行方案**，生产代码 0 命中 |
| `v1.5.0-plan.md` 阶段 0–4 | 文档标注已完成：版本命令清理、ACME、site 命令组、安全加固、测试补齐 |
| `cli-monitor-followup.md` 的 S0–S12、S14 文档安全部分 | 文档标注已落地 |
| `performance-slimming-plan.md` P1 的控制台改造 | 文档标注已完成 |
| `fhs-layout-plan.md` 阶段 0、1 | 文档标注已实施 |
| `edge-case-hardening.md` R-01~R-13 的代码部分 | 代码已落地，只剩第 1 层 S-01~S-05 的用例与文档缺口 |
| `cli-monitor-followup.md` F3–F6 | 文档明确「不进这四批」，属单独立项 |

## 数量概览

| 层 | 条目数 | 特征 |
| --- | --- | --- |
| 1 简单 | 14 | 补测试、补文档、单点缺陷 |
| 2 中等 | 19 | 跨文件、需环境 |
| 3 较难 | 7 | 热路径与并发 |
| 4 复杂 | 7 | 新功能 |
| 合计 | 47 | |

## 建议起步顺序

1. 先做第 1 层的 S-01 ~ S-05：这一组做完，`edge-case-hardening-plan.md`
   就能满足自己的验收条款，可以归档。
2. 再做 S-06 ~ S-09：全是单点稳定性缺陷，独立提交风险低。
3. 第 2 层挑 M-05、M-06：前者清门禁颜色，后者闭合 v1.5.0 阶段 5。
4. 第 3、4 层需要先有 L-07 的基线，否则热路径优化无法证明效果。

## 2026-12-26 实测进展

本轮无人值守执行了边界加固与阶段 5 的自动化测试，结果见
[4-test-report-2026-12-26.md](../plan-test/4-test-report-2026-12-26.md)。
对照本文条目：

| 条目 | 变化 |
| --- | --- |
| M-06 | 部分完成：基线表已填、PGO 前后数据已产出（结论不采用）；`-race` 协程断言因本机无 gcc 未完成 |
| S-01 ~ S-05 | 未动，仍需补 R-03/R-04/R-08/R-09 用例与 `usage.md` |
| S-11 / S-12 | S-11 已执行并记录；S-12 需 gcc，未完成 |

本轮新增了 3 条待办，尚未进入上表：

| 新增 | 内容 |
| --- | --- |
| N-01 | `pgo.ps1` 两轮压测之间缺少端口回落等待，背靠背执行必然失败 |
| N-02 | PGO 判定缺少多轮取中位数，测量噪声 10% 大于 3% 阈值，会出假阳性结论 |
| N-03 | 真环境 curl 验证（431/413/压缩/XFF/hop-by-hop/默认证书）尚未执行 |

`pgo.ps1` 的 UTF-8 BOM 缺陷已在本轮修复，不单列条目。

## 维护约定

- 每完成一条，把该条从本文删除，并回到来源计划文档更新对应状态。
- 新增待办时标明来源文档与条目 ID，不要只写一句描述。
- 第 4 层开工前需要重新评审：`upstream-failover` 与 `config-autoreload`
  都还是「仅规划、待评审」状态。
