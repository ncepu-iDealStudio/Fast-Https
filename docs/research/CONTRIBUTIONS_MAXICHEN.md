# Fast-Https 个人历史贡献中文索引（马曦晨 / GoLang-King）

> **说明**：本索引在不重写组织公共分支 Git 历史的前提下，为 `ncepu-iDealStudio/Fast-Https` `develop` 分支中由马曦晨（`GoLang-King`）负责的历史英文提交与 PR 建立统一的中文工作说明与 SHA 映射台账。自 V9.0 起，本人所有新提交、PR 标题/正文、作者自审与合并说明统一采用简体中文规范。

## 一、历史 PR 与 Commit 中文映射台账（PR #63 ~ #89）

| PR 编号 | 分类 | 中文工作摘要 | 合并 Commit SHA | 原英文标题（历史留存） | 状态 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| [#63](https://github.com/ncepu-iDealStudio/Fast-Https/pull/63) | 性能优化 | 限制 WAF 安全日志限频器每窗口至多一次全表清扫，避免高并发扫描抖动 | `52d4d75` | `fix(waf): bound log limiter sweeps to one per window` | 已合并，PR 标题已更新为中文 |
| [#64](https://github.com/ncepu-iDealStudio/Fast-Https/pull/64) | 缺陷修复 | 复核纯文本合法 JSON 数据块并保留审计证据，消除合法技术文档误报 | `7d859f6` | `fix(waf): recheck inert text data blocks without discarding audit evidence` | 已合并，PR 标题已更新为中文 |
| [#67](https://github.com/ncepu-iDealStudio/Fast-Https/pull/67) | 新增功能 | 支持 `tools/wafhealth` 离线安全事件归因并区分日志配额与容量抑制原因 | `5854fbc` | `feat(waf): explain saved security decisions and distinguish log suppression causes` | 已合并，PR 标题已更新为中文 |
| [#74](https://github.com/ncepu-iDealStudio/Fast-Https/pull/74) | 测试改进 | 验证内部改写（`rewrite_mode: internal`）后目标路由 WAF 与方法策略生效 | `8c71d62` | `test(loadlab): verify destination policy after internal rewrites` | 已合并，PR 标题已更新为中文 |
| [#81](https://github.com/ncepu-iDealStudio/Fast-Https/pull/81) | 测试改进 | 建立 13 类检测器良性配置契约与 `waf_coverage.py` 证据分层审计 | `5c26dd1` | `test(waf): audit detector evidence without promoting policy controls` | 已合并，PR 标题已更新为中文 |
| [#82](https://github.com/ncepu-iDealStudio/Fast-Https/pull/82) | 测试改进 | 验证可信代理真实客户端 IP 解析与独立 location 限频配额隔离 | `e5201f2` | `test(loadlab): verify trusted source and isolated location quotas` | 已合并，PR 标题已更新为中文 |
| [#83](https://github.com/ncepu-iDealStudio/Fast-Https/pull/83) | 测试改进 | 验证进程内 WAF 跨模式切换及无效配置时保留上一有效策略 | `ba7f02d` | `test(waf): verify mode transitions retain the last valid policy` | 已合并，PR 标题已更新为中文 |
| [#84](https://github.com/ncepu-iDealStudio/Fast-Https/pull/84) | 文档更新 | 校准 `docs/product-design-latest.md` 中改写、真实 IP 与 `/runtime` 快照边界 | `48a6e56` | `docs(design): align product capability descriptions with current implementation` | 已合并，PR 标题已更新为中文 |
| [#85](https://github.com/ncepu-iDealStudio/Fast-Https/pull/85) | 测试改进 | 补充 SQLi/XSS/CMDi 单检测器隔离、PR #64 文档复核与 H1/H2 服务级回归 | `776c5eb` | `test(waf): add regression and benign controls for sqli, xss and cmdi` | 已合并，PR 标题已更新为中文 |
| [#87](https://github.com/ncepu-iDealStudio/Fast-Https/pull/87) | 测试改进 | 完成真实 Linux 服务级 WAF 四阶段跨模式热重载（双层拒载 + 两轮独立复跑） | `65c8c06` | `test(reload): verify service-level WAF mode transitions and invalid-config retention` | 已合并，PR 标题已更新为中文 |
| [#88](https://github.com/ncepu-iDealStudio/Fast-Https/pull/88) | 测试改进 | 扩充 18 类合法业务误报回归语料（H1/H2 × 三模式共 105 子测试，0 误报） | `78fe905` | `test(waf): expand legitimate business false-positive regression corpus` | 已合并，PR 标题已更新为中文 |
| [#89](https://github.com/ncepu-iDealStudio/Fast-Https/pull/89) | 文档更新 | 累计更新 V8.0 竞品热重载实机对照、安全实测证据与 QA 交接手册 | `0402452` | `docs(research): add V8.0 competitive reload lab, P0-A/P0-B evidence and QA handoff` | 已合并，PR 标题已更新为中文 |

## 二、更早阶段基础安全与文档贡献索引（PR #18 ~ #62）

| PR 编号 | 分类 | 中文工作摘要 | 合并 Commit SHA |
| :--- | :--- | :--- | :--- |
| [#18](https://github.com/ncepu-iDealStudio/Fast-Https/pull/18) | 功能与修复 | 首轮 WAF 架构增强、安全日志脱敏、统计指标接入 `/runtime` 与基线调研文档 | `ba8db6c` |
| [#21](https://github.com/ncepu-iDealStudio/Fast-Https/pull/21) | 安全加固 | 第二阶段 WAF 安全回归、公开漏洞映射与可复现验证证据 | `91c5397` |
| [#56](https://github.com/ncepu-iDealStudio/Fast-Https/pull/56) | 缺陷修复 | 补齐非 Windows 平台 `windowsReservedPath` 兼容桩，保障跨平台构建 | `a04a0c1` |
| [#57](https://github.com/ncepu-iDealStudio/Fast-Https/pull/57) | 缺陷修复 | 对齐 WAF 客户端 IP 提取逻辑与 `real_ip_header` / `set_real_ip_from` 受信代理规则 | `2a2d3c2` |
| [#58](https://github.com/ncepu-iDealStudio/Fast-Https/pull/58) | 缺陷修复 | 规范化 WAF 排除路径并阻断根路径绕过变体 | `9a67cd1` |
| [#59](https://github.com/ncepu-iDealStudio/Fast-Https/pull/59) | 文档更新 | 交付竞品深度调研与差异化技术演进报告（v2.0） | `19a94bd` |
| [#60](https://github.com/ncepu-iDealStudio/Fast-Https/pull/60) | 测试改进 | 新增 `tools/wafverify` 隔离测试套件与 `docs/research/security-evidence/` 证据目录 | `f9fc088` |
| [#61](https://github.com/ncepu-iDealStudio/Fast-Https/pull/61) | 文档更新 | 交付安全防护体系建设、实测证据与后续演进报告（v2.0） | `f0a8108` |
| [#62](https://github.com/ncepu-iDealStudio/Fast-Https/pull/62) | 文档更新 | 交付 WAF 安全防护测试交接与攻击验证手册（v2.0） | `6566639` |

## 三、V9.0 新增贡献台账（2026-12-31 起，全中文提交规范）

> 本表随 V9.0 原子化 PR 合入持续追加。

| PR 编号 | 分类 | 中文标题与工作摘要 | 作者提交 SHA | 合并 Commit SHA | 合并后复测 |
| :--- | :--- | :--- | :---: | :---: | :--- |
| [#90](https://github.com/ncepu-iDealStudio/Fast-Https/pull/90) | 文档更新 | 文档：建立马曦晨历史安全与竞品贡献中文索引（并更新 PR #63~#89 为中文标题） | `00d01a5` | `96be755` | `git diff --check` PASS |
| [#91](https://github.com/ncepu-iDealStudio/Fast-Https/pull/91) | 新增产品功能 | 功能：新增运行时生效配置摘要与脱敏规范化计算（P0-01 `server.config_sha256`） | `85767b3` | `2bf2291` | `-race` & 双平台编译 PASS |
| [#92](https://github.com/ncepu-iDealStudio/Fast-Https/pull/92) | 测试改进 | 测试：补充运行时生效配置摘要热重载一致性端到端验证（两轮四阶段 32 观测点） | `8c047ce` | `3c5f091` | 真实进程 E2E PASS (2.393s) |
| [#93](https://github.com/ncepu-iDealStudio/Fast-Https/pull/93) | 新增产品功能 | 功能：新增可选请求追踪标识与安全事件关联能力（P0-02 `security.request_id_header`） | `d72b1c8` | `d4b0dc3` | 5 核心包 `-race` & 双平台编译 PASS |
| [#94](https://github.com/ncepu-iDealStudio/Fast-Https/pull/94) | 测试改进 | 测试：补充其余十类 WAF 检测器隔离回归与多协议一致性验证（补齐 13/13 类） | `cdf58f0` | `e87f333` | `-race` PASS (1.688s) |
| [#95](https://github.com/ncepu-iDealStudio/Fast-Https/pull/95) | 文档更新 | 文档：补充运行配置摘要、请求追踪与拒绝来源速查说明（`15-appfirewall.md`、`20-runtime.md`） | `dce800f` | `06ce3f1` | `git diff --check` PASS |
