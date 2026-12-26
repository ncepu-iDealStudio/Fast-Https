# Fast-Https Web 应用防火墙安全防护体系设计、实现与验证报告

**文档正式名称**：《Fast-Https Web 应用防火墙安全防护体系设计、实现与验证报告》  
**负责人**：马曦晨（ncepu-iDealStudio / 竞品调研与 WAF 负责人）  
**日期**：2026-12-24  
**开发分支**：`feat/maxichen-waf-security-hardening`（基于 `origin/develop` `a0183b98dbe1261ad2176d325cc6f7624698ab4a`）

---

## 1. 防护体系建设背景

Fast-Https 是由 ncepu-iDealStudio 研发的轻量级 Go 语言 Web 服务器与反向代理，内置 ACME 自动证书签发、静态资源服务、HTTP/1.1 与 HTTP/2 支持、反向代理、缓存压缩、CLI 配置事务与桌面端管理界面。根据 2026-12-19 项目组会纪要，安全防护建设以雷池 SafeLine 为能力参考，同时严格坚守 Fast-Https“单二进制、零外部运行依赖、低资源消耗”的定位。

项目前期已引入 `github.com/guardianwaf/guardianwaf v0.6.0` 作为应用层防火墙（WAF）引擎，但在本轮源码级安全审计中，我们发现了多项关键隐患：`monitor` 模式实际失效并被反写测试断言掩盖、上游内置限流/ACL 与 `modules/safe` 隐式冲突、多 location 策略评分串扰、热重载在途请求竞态、监控日志级别不可见、缺乏可观测统计，以及 `modules/safe`（S-12a/S-12b）和 HTTP 协议解析边界（S-01a/b/c、S-06a、S-08a、S-22a）的遗留安全问题。本轮围绕“审计—重构—加固—全栈同步—实测验证”形成完整工程闭环。

## 2. 威胁模型及防护边界

### 2.1 保护资产与主要威胁
- **HTTP 协议解析层**：请求走私（CL.TE / TE.CL / 多行 TE / Pipelining 残留字节）、绝对 URI 路径规范化绕过、畸形 multipart 边界导致解析状态错位、超长头/前导空行绕过 431 限制。
- **连接与访问控制层**：已封禁 IP 在 keep-alive / HTTP/2 复用连接上持续发起请求、高基数源 IP 洪泛耗尽限流内存或触发 fail-open 绕过、IPv4-mapped IPv6 绕过黑名单比对、伪造 `X-Forwarded-For` 欺骗真实来源。
- **应用层（L7）**：SQL 注入（SQLi）、跨站脚本（XSS）、路径穿越（LFI）、命令注入（CMDi）、XML 外部实体（XXE）、服务端请求伪造（SSRF）、服务端模板注入（SSTI）、NoSQL 注入、HTTP 走私特征、开放重定向、GraphQL 滥用、CRLF 注入、LDAP 注入。
- **运维与审计层**：敏感查询参数/口令泄露到安全日志、攻击流量引发安全日志磁盘打爆、错误配置热重载导致防护中断。

### 2.2 明确防护边界（不夸大宣传）
- **已覆盖**：HTTP/1.1 与 HTTP/2 完整应用层请求（静态资源、反向代理、WebSocket 升级握手阶段的 HTTP 请求）。
- **未覆盖**：网络层（L3/L4）抗 DDoS 清洗、WebSocket 升级完成后的二进制/文本数据帧检测、纯 TCP 代理（`proxy_tcp`）流量检测。

## 3. 现有安全架构

Fast-Https 采用分层解耦架构，`runtime/` 与 `core/` 不反向依赖具体安全模块，全部安全检查通过 `cmd/internal/servicecmd/handlers.go` 装配的 `core.Services` 钩子注入：

```mermaid
flowchart LR
    C["客户端连接"] --> CF["ConnFilter: 黑名单 + per-IP 令牌桶"]
    CF --> PARSE["HTTP/1.1 或 HTTP/2 解析与规范化"]
    PARSE --> RECHECK["keep-alive / H2 后续请求复检 ConnFilter (S-12b)"]
    RECHECK --> HOST["Host 校验 (off/warn/enforce)"]
    HOST --> LOC["Location 路由匹配"]
    LOC --> LOCLIM["Location 计数限流 (fail-closed, S-12a)"]
    LOCLIM --> METH["AllowMethods 方法校验"]
    METH --> AUTH["Basic 认证"]
    AUTH --> WAF["AppFirewall (GuardianWAF v0.7.0, Per-Policy 隔离)"]
    WAF --> HANDLER["业务处理器 (Static / Proxy / Rewrite)"]
    HANDLER --> RESP["响应写出 + 安全响应头 + 访问/安全日志"]
```

## 4. 安全技术与竞品对比

本轮同步产出了《[Fast-Https 竞品调研与技术演进报告](./Fast-Https-竞品调研与技术演进报告.md)》，系统对比了 Nginx（含 ModSecurity/F5 WAF）、Caddy（含 `coraza-caddy`）、雷池 SafeLine（语义分析引擎 + Tengine 网关）以及 GuardianWAF / OWASP CRS / Coraza。核心选型结论：
1. **保留嵌入式 GuardianWAF**：纯 Go 零外部依赖（无 CGO、无外部数据库/Docker 栈），MIT 许可，单请求微基准 ~18.5 µs，最契合 Fast-Https 轻量定位。
2. **明确职责切分**：连接/请求级 IP 黑名单与限流由 `modules/safe` 统一管控（支持控制面 `control.go` overlay），安全响应头由 `config.Security.Headers` 负责，GuardianWAF 专注 L7 攻击检测，彻底消除双层规则冲突。

## 5. GuardianWAF 集成架构与版本演进（v0.6.0 → v0.7.0）

| 评估维度 | GuardianWAF v0.6.0（旧） | GuardianWAF v0.7.0（本轮升级） |
| --- | --- | --- |
| 发布时间与许可 | 2026-09-12，MIT，0 外部依赖 | 2026-11-08，MIT，0 外部依赖 |
| Go 版本要求 | Go 1.26.6 | Go 1.26.10（兼容本项目 Go 1.27.0） |
| 支持检测器数量 | 11 类（旧代码仅映射 6 类） | **13 类**（新增 `crlf`、`ldapi`，全部显式纳管） |
| `Engine.Check` 模式支持 | **忽略 `monitor`/`disabled`** | **完整支持 `enforce`/`monitor`/`disabled`** |
| `RateLimit.Enabled: false` | 隐式保留 1000/min burst 50 限流 | **正确关闭内置限流层，无隐式冲突** |
| 公开 API 兼容性 | 基线 | 100% 向后兼容 |

## 6. HTTP 请求安全链路

在请求进入 WAF 之前，协议解析边界必须先消除歧义，不能依赖 WAF 正则兜底请求走私：
1. **HTTP/1.1**：`runtime/events/events.go` 的 `parseRequest` 结合 `runtime/request/parse.go`、`normalize.go` 完成前导 CRLF 计量与剥除、严格 `Content-Length` / 多行 `Transfer-Encoding` 合并与冲突拒绝（RFC 9112 §6.1/§6.3）、无 CL 请求体清零防 pipelining 走私、绝对 URI 统一规范化与 multipart `boundary` 严格校验。
2. **HTTP/2**：`runtime/events/events_h2.go` 的 `fillRequest` 复用同一 `request.NormalizePath` 与 `*` 方法约束，对 `ContentLength == 0 && len(TransferEncoding) == 0` 统一跳过读取，复用同一 `EventHandler` 与 WAF 检查点。

## 7. 源码级安全审计结论

本轮审计共定位 **13 项**可验证缺陷（全部已在源码与测试中复现并修复）：
1. **WAF-01（Critical）**：v0.6.0 `Engine.Check` 不读 `cfg.Mode`，且 `waf_test.go` 的 `TestWAFMonitorDoesNotBlock` 断言写反，导致 `monitor` 模式实际持续阻断请求。
2. **WAF-02（High）**：构造 `guardianwaf.Config{}` 时未关闭重复内置层，隐式启用每 IP 1000/min 限流与 AutoBan，与 `modules/safe` 冲突。
3. **WAF-03（High）**：多 location 共享单一全局引擎且上游默认启用全部检测器，导致仅配 `sqli` 的 location 会被其他检测器总分污染。
4. **WAF-04（High）**：`BuildWAF` 在 `current.Store` 后立即 `Close` 旧引擎，高并发热重载存在在途请求访问已关闭引擎的竞态风险。
5. **WAF-05（Medium）**：`monitor` 命中仅记 `Debug` 日志（默认不可见），且无 WAF 统计指标与日志限频防洪水机制。
6. **SAFE-01（S-12a，High）**：`modules/safe/counts.go:122` 容量耗尽时 `return true`（fail-open），高基数源 IP 洪泛可直接绕过 location 限流。
7. **SAFE-02（S-12b，High）**：keep-alive 后续请求与 HTTP/2 后续流未复检黑名单与全局限流。
8. **SAFE-03（Medium）**：`modules/safe/limit.go` 每次 `allow` 全量扫描 map（O(n)）且无桶上限；黑名单未归一化 IPv4-mapped IPv6。
9. **HTTP-01~05（S-01a/b/c、S-06a、S-08a、S-22a）**：多行 TE 未合并、前导 CRLF 未计入 `headerLen`、无 CL 的 POST/PUT 未清空 pipelined 字节、绝对 URI 未规范化、multipart 缺 boundary 未拒 400、H2 空正文跳过列表缺 `DELETE`。

## 8. 发现问题的代码证据

| 缺陷编号 | 审计前代码位置 | 关键证据 |
| --- | --- | --- |
| WAF-01 | `modules/appfirewall/waf_test.go:57` | `if Allowed(...) { t.Error("monitor mode must not block") }`（断言取反） |
| WAF-02 | `modules/appfirewall/waf.go:59` | `guardianwaf.New(guardianwaf.Config{}, opts...)` 继承默认开启的限流与 IPACL |
| WAF-03 | `modules/appfirewall/waf.go:98-111` | 单引擎 `Check` 后只按 Finding 过滤，但 `TotalScore`/`Blocked` 含未启用检测器得分 |
| WAF-04 | `modules/appfirewall/waf.go:65-66` | `current.Store(...); closeEngine(old)` 无在途引用保护 |
| SAFE-01 | `modules/safe/counts.go:122-124` | `if cl.num > cl.size { return true }` |
| SAFE-02 | `runtime/events/events.go:35-62` | `ConnFilter` 仅在循环外调用一次；`events_h2.go` 仅建连检查一次 |
| HTTP-01~05 | `runtime/request/parse.go`、`normalize.go`、`events.go`、`events_h2.go` | 对应 `docs/develop/plans/security-and-bugfix-followup.md` 第 2 节全部条目 |

## 9. 防护策略设计

- **最小暴露原则**：未配置 `waf` 且无 location `appfirewall` 时 `current == nil`，热路径仅一次原子指针读取（`1.76 ns/op`，`0 allocs`）。
- **Per-Location 严格隔离**：按归一化检测器集合的稳定排序键构建并复用 `policyEngines`，确保不同站点/路径的检测器互不污染。
- **作用域误报治理**：支持 `block_threshold`、`log_threshold`、`multipliers`（检测器灵敏度倍率）与路径前缀级 `exclusions`，校验层硬性禁止对根路径 `/` 一次性排除全部检测器。
- **可信代理边界**：客户端 IP 默认严格取直连 `RemoteAddr`；仅当直连对端命中 `proxy.trusted_proxies` 时才自右向左解析 `X-Forwarded-For` 中最右非可信 IP。

## 10. 本轮具体实现

- **配置与校验**：`config/internal/model/waf.go`、`types.go`、`config/types.go`、`config/api.go`、`config/internal/validate/validate.go`、`config/internal/wafconf/write.go`。
- **WAF 引擎与适配**：`modules/appfirewall/waf.go`、`mapping.go`、`adapter.go`、`stats.go`。
- **限流与访问控制**：`modules/safe/counts.go`、`limit.go`、`safe.go`、`blacklist.go`（严守硬规则 5，完整保留 `modules/safe/control.go` 及全部控制面接口）。
- **HTTP 协议安全**：`runtime/request/parse.go`、`normalize.go`、`runtime/events/events.go`、`runtime/events/events_h2.go`。
- **CLI 与桌面端**：`cmd/internal/configcmd/waf.go`、`path.go`、`cmd/internal/servicecmd/handlers.go`、`desktop/internal/configops/editor.go`、`desktop/frontend/src/i18n/locales/zh-CN.ts` & `en-US.ts`。

## 11. 配置参数及使用方法

```json
{
  "waf": {
    "mode": "enforce",
    "block_threshold": 50,
    "log_threshold": 25,
    "detectors": ["sqli", "xss", "lfi", "cmdi", "xxe", "ssrf", "ssti", "nosqli", "smuggling", "openredirect", "graphql", "crlf", "ldapi"],
    "multipliers": { "sqli": 1.2, "xss": 1.0 },
    "exclusions": [
      { "path": "/api/webhook", "detectors": ["sqli"], "reason": "GitHub signed webhook" }
    ]
  }
}
```

- **CLI 入口**：`fast-https config waf --mode monitor --block-threshold 60 --log-threshold 25 --detectors sqli,xss --dry-run`、`fast-https config waf show --json`。
- **桌面端入口**：设置页「WAF」分组可直接配置模式、阻断阈值、记录阈值与全局检测器（通过 `config apply` 事务安全落盘与自动回滚）。

## 12. 安全事件日志与统计

- **脱敏安全日志（`safe.log`）**：包含 `time`、`remote_addr`、`remote_ip`、`proto`、`method`、`path`（自动剥离 `?query` 并过滤控制字符、限长 256 字节）、`reason`、`reject_reason`、`rule`、`event_type`（`waf_block`/`waf_monitor`/`waf_log`）、`detectors`、`score`、`mode`、`action`、`blocked`、`request_id`；单 IP 单事件类型每秒限频 20 条（超限汇总 `suppressed_prev_sec`）。
- **无高基数统计（`/runtime` 的 `"waf"` 分段）**：暴露 `enabled`、`mode`、`block_threshold`、`log_threshold`、`detectors`、`exclusions_count`、`policy_engines`、`inspected_total`、`blocked_total`、`monitored_total`、`logged_total`、`passed_total` 及固定 13 键的 `by_detector`。

## 13. 并发控制和热重载机制

- `buildMu` 串行化 `BuildWAF` 与 `ShutdownWAF`，防止并发重载交错写入。
- `wafState` 使用 `inFlight` 引用计数与 `closing/closed` 状态位：每次 `Allowed` 通过 `acquireCurrent()` 登记在途计数，结束 `defer st.release()`；热重载或关闭调用 `old.retire()`，若仍有在途请求则由最后一个退出的请求安全触发 `closeAllEngines()`。
- 配置非法或构建失败时立即返回错误并保持 `current` 指向旧引擎，服务与防护零中断。

## 14. HTTP/1.1 与 HTTP/2 一致性

HTTP/1.1（`events.go`）与 HTTP/2（`events_h2.go`）均通过统一的 `EventHandler` 调用 `core.WAFRejected(cfg, ev)`，并由 `adapter.go` 规范映射 `Proto`/`Method`/`URL`/`Header`/`Body`。实测 `TestWAFH1AndH2Consistency` 证明两协议对同类攻击与正常请求给出完全一致的拦截/放行判定与结构化日志。

## 15. 测试设计

采用单元测试 + 并发竞态测试（`-race`）+ 端到端集成测试 + 性能基准测试四层验证：
- **WAF 单元与 E2E**：`modules/appfirewall/waf_test.go`、`adapter_test.go`、`reject_log_test.go`、`e2e_waf_test.go`、`perf_comparison_test.go`。
- **限流与访问控制**：`modules/safe/hardening_test.go`、`runtime/events/s12b_recheck_test.go`。
- **HTTP 协议安全**：`runtime/request/security_hardening_test.go`、`runtime/events/security_hardening_test.go`。
- **配置/CLI/桌面端**：`config/internal/model/waf_test.go`、`cmd/internal/configcmd/waf_test.go`、`desktop/internal/configops/editor_test.go`、`npm run i18n:check`。

## 16. 安全验证结果

- `go build ./...`、`go vet ./...`、`go vet -tags=rpm ./...`：全部通过（0 警告/错误）。
- `-race` 竞态验证：`modules/appfirewall`、`modules/safe`、`runtime/...`、`config/...`、`cmd/internal/configcmd`、`tests/packaging`、`tests/arch`、`tools/manpage`、`tools/docgen` 全部 PASS。
- 端到端集成测试（`TestWAFEndToEndStaticAndProxyModes`）：验证静态资源与反向代理均受 WAF 保护；正常中文 JSON 与表单请求 100% 放行（0 误报）；SQLi/XSS 在 `enforce` 下 403 阻断且 0 穿透后端；热重载切至 `monitor` 后 200 放行且 `safe.log` 准确记录、敏感 query 参数 `TOPSECRET`/`SHOULD_NOT_LOG` 零泄露。
- 桌面端验证：`desktop/internal/...` 全 7 个包 PASS；`npm run i18n:check` 通过（中英字典各 829 键，100% 对齐）。

## 17. 性能测试结果

**测试环境**：Linux x86_64，13th Gen Intel(R) Core(TM) i7-13650HX（20 线程），23 GiB RAM，`go1.27.5 linux/amd64`。

### 17.1 微基准测试（`go test -bench=BenchmarkWAF -benchmem -count=3`）

| 场景 | 耗时（ns/op） | 内存分配（B/op） | 分配次数（allocs/op） |
| --- | --- | --- | --- |
| `BenchmarkWAFDisabled`（未启用） | 1.744 / 1.767 / 1.774（均值 **1.76 ns**） | **0** | **0** |
| `BenchmarkWAFEnabledNormalRequest`（6 检测器） | 19,498 / 17,668 / 18,331（均值 **18.50 µs**） | **16,499** | **96** |

### 17.2 端到端 HTTP 并发对比（16 并发 × 600 请求 = 9,600 正常请求，0 错误）

| 场景 | 总耗时 | QPS | 平均延迟 | P50 延迟 | P95 延迟 | P99 延迟 | 错误率 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `waf_disabled`（基线） | 118 ms | 81,299.8 | 171.22 µs | 108.24 µs | 552.31 µs | 1.14 ms | 0% |
| `waf_6_detectors`（6 核心检测器） | 143 ms | 67,040.0 | 222.21 µs | 137.06 µs | 642.20 µs | 1.30 ms | 0% |
| `waf_13_detectors`（全部 13 检测器） | 148 ms | 64,719.0 | 228.19 µs | 158.47 µs | 600.64 µs | 1.13 ms | 0% |

结论：开启 6 类或全部 13 类检测器仅增加约 **51–57 µs** 平均单请求延迟，P99 延迟稳定在 ~1.13–1.30 ms 区间，单机仍保持 **6.4 万+ QPS**，完全满足轻量高性能定位。

## 18. 部署和运维指南

1. **灰度上线**：新业务接入先设为 `waf.mode: "monitor"`，观察 24–72 小时 `safe.log` 中的 `event_type: "waf_monitor"` 事件与 `/runtime` 的 `waf.by_detector` 分布。
2. **正式切换**：确认无误报后，通过 `fast-https config waf --mode enforce --yes` + `fast-https service reload` 平滑切入阻断模式（在途请求不受中断）。
3. **日志检索**：使用 `fast-https logs query --kind safe --reject-reason waf` 快速检索安全拦截与监控命中事件。

## 19. 误报治理方法

1. **调整检测器灵敏度**：对偶发偏敏感的检测器在 `waf.multipliers` 中微调倍率（如 `0.7`–`0.9`），而非直接关闭。
2. **微调阈值**：在 `waf.block_threshold` 与 `waf.log_threshold` 间留出观察缓冲带（如 `log=25, block=60`）。
3. **最小作用域排除**：仅对确有业务特殊载荷的精确路径前缀配置 `waf.exclusions`（指定单一检测器并填写 `reason`），禁止大范围或根路径全量免检。

## 20. 回退方案

- **快速降级**：执行 `fast-https config waf --mode monitor --yes && fast-https service reload`（或 `--mode disabled`）秒级解除阻断。
- **配置事务回滚**：执行 `fast-https config rollback --version <上一版本> --yes` 一键恢复上一配置快照。
- **代码/依赖回退**：GuardianWAF `v0.7.0` 升级与各功能模块按独立原子 commit 提交，支持精准 `git revert`。

## 21. 防护覆盖矩阵

| 攻击/风险类别 | 防护层次 | 实现状态 | 覆盖协议 | 验收测试 |
| --- | --- | --- | --- | --- |
| SQLi / XSS / LFI / CMDi / XXE / SSRF | WAF (GuardianWAF) | 已强化（隔离+阈值+倍率+排除） | HTTP/1.1 & HTTP/2 | `waf_test.go`, `e2e_waf_test.go` |
| SSTI / NoSQLi / Smuggling / OpenRedirect / GraphQL / CRLF / LDAPi | WAF (GuardianWAF v0.7.0) | 本轮新增纳管（全 13 检测器） | HTTP/1.1 & HTTP/2 | `waf_test.go`, `model/waf_test.go` |
| HTTP 请求走私（TE/CL、多行 TE、Pipelining） | 协议解析层 | 本轮修复（S-01a/b/c） | HTTP/1.1 | `runtime/request/security_hardening_test.go` |
| 绝对 URI 规范化绕过 / multipart 缺 boundary | 协议解析层 | 本轮修复（S-06a、S-08a） | HTTP/1.1 & HTTP/2 | `runtime/request/security_hardening_test.go` |
| Location 限流容量耗尽 fail-open | 访问控制层 | 本轮修复（S-12a） | HTTP/1.1 & HTTP/2 | `modules/safe/hardening_test.go` |
| Keep-alive / H2 已封禁连接续发请求 | 访问控制层 | 本轮修复（S-12b） | HTTP/1.1 & HTTP/2 | `runtime/events/s12b_recheck_test.go` |
| IPv4/IPv6 映射地址黑名单绕过 | 访问控制层 | 本轮修复 | TCP/HTTP | `modules/safe/hardening_test.go` |
| 安全日志凭证泄露与日志洪水 | 审计与观测层 | 本轮修复 | HTTP/1.1 & HTTP/2 | `adapter_test.go`, `e2e_waf_test.go` |

## 22. 对应 Git Commit、PR 与验收证据

本轮全部代码、测试与文档改动按功能拆分为独立原子提交，推送至远端分支 `feat/maxichen-waf-security-hardening` 并向 `develop` 发起 GitHub Pull Request（具体 Commit SHA、PR 编号及 CI 运行结果见最终交付反馈与 `WAF_TASK_MATRIX.md`）。
