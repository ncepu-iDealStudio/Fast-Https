# Fast-Https Web 防火墙安全防护报告

> **文档定位**：本文是 Fast-Https 项目的唯一正式 Web 防火墙安全防护技术文档，整合了安全架构、防护机制、技术来源、实测证据与测试人员验收说明，采用长期累计维护模式。当前对应基线：`ncepu-iDealStudio/Fast-Https` `develop`（GuardianWAF `v0.7.0`，Go `1.27.5`，2026-12-31）。

## 防护能力总表（以当前源码与实测为准）

| 安全风险 | 防护机制 | 技术来源 | 当前验证状态 | 实测证据 |
| :--- | :--- | :--- | :--- | :--- |
| **SQL 注入** (`sqli`) | GuardianWAF v0.7.0 `sqli` 词法/规则评分检测 + `enforce`/`monitor`/`disabled` 裁决 | [MITRE CWE-89](https://cwe.mitre.org/data/definitions/89.html) · [GuardianWAF v0.7.0](https://github.com/GuardianWAF/GuardianWAF) | 组件层已验证（score=55）；H1/H2 服务层已验证；真实渗透/独立 QA 待签收 | `modules/appfirewall/core_detectors_regression_test.go` · [`security-evidence/`](./security-evidence/README.md) |
| **跨站脚本** (`xss`) | GuardianWAF v0.7.0 `xss` 检测 + `document.go` 合法 `text/plain` JSON 文档复核（`document_rechecked`） | [MITRE CWE-79](https://cwe.mitre.org/data/definitions/79.html) · [GuardianWAF v0.7.0](https://github.com/GuardianWAF/GuardianWAF) | 组件层已验证（score=95）；H1/H2 服务层与文档复核已验证；独立 QA 待签收 | `modules/appfirewall/core_detectors_regression_test.go` · `document_test.go` |
| **命令注入** (`cmdi`) | GuardianWAF v0.7.0 `cmdi` 单检测器隔离评分与阻断 | [MITRE CWE-78](https://cwe.mitre.org/data/definitions/78.html) · [GuardianWAF v0.7.0](https://github.com/GuardianWAF/GuardianWAF) | 组件层已验证（score=75）；H1/H2 服务层已验证；独立 QA 待签收 | `modules/appfirewall/core_detectors_regression_test.go` |
| **本地文件包含 / 路径穿越** (`lfi`) | GuardianWAF `lfi` 检测 + `modules/static` 路径规范化与隐藏文件拒绝 | [MITRE CWE-22](https://cwe.mitre.org/data/definitions/22.html) · [OWASP CRS](https://github.com/coreruleset/coreruleset) | 组件层单检测器隔离已验证（score=155，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **服务端请求伪造** (`ssrf`) | GuardianWAF `ssrf` 语义/元数据地址检测 | [MITRE CWE-918](https://cwe.mitre.org/data/definitions/918.html) · [PortSwigger SSRF](https://portswigger.net/web-security/ssrf) | 组件层单检测器隔离已验证（score=160，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **XML 外部实体** (`xxe`) | GuardianWAF `xxe` DOCTYPE/ENTITY 检测 | [MITRE CWE-611](https://cwe.mitre.org/data/definitions/611.html) · [PortSwigger XXE](https://portswigger.net/web-security/xxe) | 组件层单检测器隔离已验证（score=270，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **模板注入** (`ssti`) | GuardianWAF `ssti` 模板表达式检测 | [MITRE CWE-1336](https://cwe.mitre.org/data/definitions/1336.html) · [PortSwigger SSTI](https://portswigger.net/web-security/server-side-template-injection) | 组件层单检测器隔离已验证（score=115，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **NoSQL 注入** (`nosqli`) | GuardianWAF `nosqli` 操作符注入检测 | [MITRE CWE-943](https://cwe.mitre.org/data/definitions/943.html) · [PortSwigger NoSQLi](https://portswigger.net/web-security/nosql-injection) | 组件层单检测器隔离已验证（score=70，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **LDAP 注入** (`ldapi`) | GuardianWAF `ldapi` 过滤器通配符注入检测 | [MITRE CWE-90](https://cwe.mitre.org/data/definitions/90.html) | 组件层单检测器隔离已验证（score=130，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **开放重定向** (`openredirect`) | GuardianWAF `openredirect` 外链跳转检测 | [MITRE CWE-601](https://cwe.mitre.org/data/definitions/601.html) | 组件层单检测器隔离已验证（score=120，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **HTTP 请求走私** (`smuggling`) | 协议层 `runtime/request` 严格解析 + GuardianWAF `smuggling` TE/CL 冲突检测 | [RFC 9112 §6.3](https://datatracker.ietf.org/doc/html/rfc9112#section-6.3) · [MITRE CWE-444](https://cwe.mitre.org/data/definitions/444.html) | 协议层与组件层隔离已验证（score=100，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` · `runtime/request/chunked_spec_test.go` |
| **CRLF 注入** (`crlf`) | GuardianWAF `crlf` 响应拆分检测 + 安全日志路径控制字符清理 | [MITRE CWE-113](https://cwe.mitre.org/data/definitions/113.html) | 组件层隔离已验证（score=75，0 误报）；日志清洗 Fuzz 已通过 | `modules/appfirewall/extended_detectors_regression_test.go` · `log_path_test.go` |
| **GraphQL 资源风险** (`graphql`) | GuardianWAF `graphql` 深度嵌套与内省查询检测 | [MITRE CWE-400](https://cwe.mitre.org/data/definitions/400.html) | 组件层隔离已验证（score=60，0 误报）；独立 QA 待签收 | `modules/appfirewall/extended_detectors_regression_test.go` |
| **热重载策略一致性与配置摘要** | 原子指针切换 + 在途引用计数 + 双层无效配置拒载 + `/runtime` 脱敏 `server.config_sha256` | [Caddy Admin API](https://caddyserver.com/docs/api) · [NGINX Control](https://nginx.org/en/docs/control.html) | 真实 Linux 服务进程两轮四阶段（32 观测点）已通过 | `tests/client_test/waf_reload_e2e_test.go` · `config/internal/model/digest_test.go` |
| **请求追踪与安全事件归因** | 可选 `security.request_id_header` + 服务端 UUID v4 + `ReplaceHeaderFold` 防缓存泄露 + `tools/wafhealth` | [雷池 SafeLine](https://github.com/chaitin/SafeLine) | H1/H2、防伪造、405、内部改写与 16 并发 `-race` 已通过 | `modules/appfirewall/request_id_correlation_test.go` · `tools/wafhealth/` |

> **防护与验收边界说明**：`tools/loadlab/waf_coverage.py` 统计保护与分母 `13` 保持不变；组件级/服务级已审查无害回归不替代具备明确授权的真实渗透验收与独立 QA 签收。网络层抗 DDoS、WebSocket 升级后数据帧与纯 TCP 流量不在应用层 WAF 覆盖范围内。

```text
外部请求 (HTTP/1.1 & HTTP/2)
   ↓
连接级黑名单 / 全局限流 (modules/safe) → [建连阶段拒连，无 X-Request-ID]
   ↓
HTTP 解析与大小校验 (runtime/request) → [413/431 前置拒绝，无 X-Request-ID]
   ↓
EventHandler 生成服务端唯一 RequestID (core/event.go)
   ↓
Location 路由 / 内部改写循环 → 路由限流 (429) → 方法限制 (405) → Basic 认证 (401)
   ↓
WAF 安全检测 (modules/appfirewall: GuardianWAF v0.7.0 + document.go 复核)
   ├── disabled → 零开销直接放行
   ├── monitor  → 记录 safe.log (waf_monitor + request_id) 并放行
   └── enforce  → 达阈值写 safe.log (waf_block + request_id) 返回 403（后端收达 0）
   ↓
静态资源 / 反向代理响应出口 → 补齐安全头 & 可选覆盖 X-Request-ID → 写入 access.log
```

---

**作者**：马曦晨（GoLang-King）  
**文档版本**：v2.0  
**更新日期**：2026-12-29  
**代码基线**：`f9fc088`（`Fast-Https V1.7.1`，分支 `develop`）  
**运行环境基线**：`go1.27.5`、`linux/amd64`、20 逻辑 CPU（13th Gen Intel Core i7-13650HX）

---

## 1. 执行摘要

本报告系统总结 Fast-Https 项目在 Web 应用防火墙（WAF）、HTTP 协议解析边界、访问控制与资源保护、安全日志与可观测性四个维度的体系化建设成果，完整呈现基于本地隔离回环验证工具 `tools/wafverify` 采集的实测攻击拦截证据、误报回归结果与并发性能基准，并给出后续分阶段演进路线图。

在保持 Fast-Https“单二进制、零外部运行依赖、低资源消耗”核心定位的前提下，本人（马曦晨 / GoLang-King）通过 7 个已合入上游 `develop` 的原子化 PR（PR #18、#21、#56、#57、#58、#59、#60）完成了从源码级安全审计、引擎升级重构、协议与访问控制加固到独立证据库建设的完整工程闭环。核心量化成果如下：

| 验收维度 | 实测指标 | 验证基线与来源 |
| --- | --- | --- |
| 综合安全验证通过率 | **60 / 60 PASS**（0 失败） | `tools/wafverify`，`results/summary.json` |
| 12 类攻击样本拦截率（`enforce`） | **12 / 12 拦截（100.0%）**，后端接收 **0 次** | `WAF-001` ~ `WAF-012`，`logs/backend_received.jsonl` |
| 三模式切换一致性 | `disabled` 12/12 放行、`monitor` 12/12 放行并记录、`enforce` 12/12 阻断 | `results/matrix.csv`、`logs/safe.log` |
| 正常业务误报率（`enforce` 全 13 类） | **0 / 12 误报（0.0%）**；跨模式良性语料 **51 / 51 通过** | `FP-001-01` ~ `FP-001-12`、`TestWAFBenignCorpus` |
| 协议/ACL/限流/日志/配置专项检查 | **12 / 12 PASS**（`HTTP`/`ACL`/`RATE`/`LOG`/`CFG`/`PERF`） | `results/summary.json` `non_attack_checks` |
| 并发性能（16 并发 × 6,400 请求） | `disabled` 45,092.5 QPS；`monitor(13)` 40,010.1 QPS；`enforce(6)` 22,604.5 QPS；`enforce(13)` 17,811.1 QPS（均 0 错误） | `benchmarks/perf.csv`（回环代理链路） |
| 并发竞态与模糊测试 | 定向安全包 `-race` 零竞态；`FuzzWAFLogPathInvariants` 77,286 次（3s）/ 210,884 次（10s）零违规 | PR #21 最终验收记录 |
| 依赖安全加固 | 修复 `GO-2026-7051` / `CVE-2026-97044`（`x/net` 升级，`go 1.27.5`），`govulncheck` 可达漏洞归零 | PR #21（`91c5397`） |

![Fast-Https 安全验证总览与核心指标](./security-evidence/screenshots/SUMMARY_E01_overview_20261229.png)

---


## 3. 安全威胁模型

为避免将 WAF 视为“万能银弹”，Fast-Https 采用分层纵深防御模型，明确划分各层职责边界与典型威胁面。

### 3.1 分层职责边界

| 防御层次 | 负责组件 | 核心安全职责 | 明确不承担的职责 |
| --- | --- | --- | --- |
| 基础设施与传输层（L3/L4） | 操作系统防火墙、云安全组、内核 TCP/IP 栈 | SYN Flood / UDP Flood / 带宽型 DDoS 清洗、端口隔离、节点级网络 ACL | 不做 HTTP 语义解析与 L7 攻击检测 |
| HTTP 协议服务器层 | `runtime/request`、`runtime/events` | 严格 RFC 9112/9113 分帧解析、防请求走私（TE/CL 冲突、多行 TE、Pipelining 残留）、路径规范化、请求头大小限制、H1/H2 连接复检 | 不替代业务权限校验，不做应用载荷语义评分 |
| 访问控制与限流层 | `modules/safe`（含 `control.go`） | IP 黑名单（IPv4/IPv6 归一化）、全局限流与 Location 计数限流、超容 fail-closed、可信代理来源解析 | 不做应用层注入特征识别 |
| 应用层防火墙（WAF） | `modules/appfirewall`（GuardianWAF v0.7.0） | L7 恶意载荷评分与阻断（13 类检测器）、per-location 策略隔离、灵敏度调优与最小作用域排除、脱敏安全日志与统计 | 不替代协议解析层反走私、不替代业务认证鉴权、不检测 L3/L4 流量与 WS 数据帧 |
| 反向代理与上游连接层 | `modules/proxy` | 上游 TLS 校验、连接池隔离、上游超时与熔断、转发头安全传递 | 不替代上游应用自身的输入校验与最小权限原则 |
| 业务应用层 | 下游 Web 服务 / API 后端 | 参数化 SQL 查询、输出编码、RBAC/ABAC 鉴权、业务状态机防越权、文件读写沙箱 | 不应依赖边界 WAF 作为唯一防线 |

### 3.2 主要威胁场景与攻击面

1. **HTTP 协议解析歧义与走私**：攻击者构造同时包含 `Transfer-Encoding` 与 `Content-Length`、多行分段 `Transfer-Encoding`、前导 CRLF 绕过头长限制、无 `Content-Length` 请求附带 pipelined 残留字节、绝对 URI 路径混淆或畸形 `multipart` 边界，企图绕过反向代理路由或 WAF 检查。
2. **连接复用与高基数资源耗尽**：攻击者在已被封禁的 keep-alive 或 HTTP/2 长连接上继续复用后续请求/流；或伪造海量随机源 IP 耗尽限流内存并触发 fail-open；或利用 IPv4-mapped IPv6（如 `::ffff:192.0.2.1`）绕过 IPv4 黑名单；或从非受信代理伪造 `X-Forwarded-For` / `X-Real-IP`。
3. **OWASP 高危应用层注入与滥用**：涵盖 SQLi、XSS、LFI/路径穿越、文件包含、CMDi、SSRF、XXE、SSTI、NoSQLi、CRLF 注入、开放重定向、GraphQL 内省/深度滥用及 LDAPi。
4. **策略配置绕过与热重载竞态**：利用非规范化排除路径（如 `//`、`/.`、`/a/..`）触发根路径全局免检；或高频热重载触发在途请求访问已释放 WAF 引擎导致崩溃或防护失效。
5. **审计日志污染与凭据泄露**：通过超长/畸形 UTF-8 路径、查询字符串中的 token/密码、CR/LF/Unicode 行分隔符污染 `safe.log`，或通过高频恶意请求引发日志洪水打爆磁盘。

---

## 4. 当前安全架构

Fast-Https 保持 `core/` 与 `runtime/` 对具体安全实现的零反向依赖，所有安全钩子在 `cmd/internal/servicecmd/handlers.go` 统一装配至 `core.Services`，形成“连接准入 → 协议解析与复检 → 访问控制与限流 → WAF 策略检测 → 静态/代理执行 → 脱敏审计与可观测”的完整安全链路。

### 4.1 整体安全架构

```mermaid
flowchart TD
    Client["客户端 (HTTP/1.1 / HTTP/2 / TLS)"] --> L4["TLS 终止与连接接入 (runtime/listener)"]
    L4 --> ConnACL["连接准入检查 (modules/safe ConnFilter)"]
    ConnACL -->|"命中黑名单 / 全局限流"| DropConn["拒绝连接 (403 / 429 / Close)"]
    ConnACL -->|"允许"| ProtoParse["协议解析与规范化 (runtime/request + runtime/events)"]
    ProtoParse -->|"畸形报文 / TE+CL 冲突"| BadReq["直接拒绝 (400 / 431)"]
    ProtoParse --> Recheck["复用连接请求级复检 (S-12b H1/H2)"]
    Recheck -->|"状态变更命中封禁"| DropReq["拒绝请求并关闭"]
    Recheck --> Route["Host 与 Location 路由匹配"]
    Route --> LocLimit["Location 限流与认证 (modules/safe counts fail-closed)"]
    LocLimit -->|"超限 / 超容 fail-closed"| Limit429["返回 429 Too Many Requests"]
    LocLimit --> WAF["应用层防火墙 (modules/appfirewall GuardianWAF v0.7.0)"]
    WAF -->|"enforce 命中阻断"| Block403["返回 403 Forbidden (不触达后端)"]
    WAF -->|"monitor 命中 / 放行"| Handler["业务分发 (modules/static / modules/proxy)"]
    WAF --> SafeLog["脱敏安全日志与统计 (safe.log + /runtime waf)"]
    Handler --> Backend["静态文件或受保护上游后端"]
```

### 4.2 HTTP/1.1 与 HTTP/2 统一请求处理流程

```mermaid
flowchart LR
    H1["HTTP/1.1 连接 (events.go)"] --> P1["parseRequest: 前导CRLF计量 / 多行TE合并 / 无CL清零 / 绝对URI规范化 / multipart校验"]
    H2["HTTP/2 流 (events_h2.go)"] --> P2["fillRequest: NormalizePath / 星号方法约束 / 空正文跳过读取"]
    P1 --> R1["第2+请求复检 ConnFilter (S-12b)"]
    P2 --> R2["后续 Stream 复检 ConnFilter (S-12b)"]
    R1 --> EH["统一 EventHandler 入口"]
    R2 --> EH
    EH --> Rate["Location 计数限流 (S-12a)"]
    Rate --> WAFHook["core.WAFRejected(cfg, ev)"]
    WAFHook -->|"拒绝"| Resp403["写 403 响应并记 safe.log"]
    WAFHook -->|"放行"| Dispatch["静态服务 / 反向代理转发"]
```

### 4.3 WAF 检测、评分与阻断流程

```mermaid
flowchart TD
    In["进入 appfirewall.Allowed(cfg, ev)"] --> Acq["acquireCurrent(): 原子获取 wafState 并递增 inFlight"]
    Acq -->|"state == nil 或 disabled"| PassFast["零分配快速放行 (1.76 ns/op)"]
    Acq -->|"有效状态"| Eng["engineFor(cfg): 按归一化检测器键获取隔离引擎"]
    Eng --> Adapt["adapter.go: 构造标准 http.Request + 可信代理 clientIP 提取"]
    Adapt --> Check["GuardianWAF Engine.Check(req)"]
    Check --> Score{"是否命中阈值 (score >= block / log)"}
    Score -->|"未命中"| StatPass["passed_total++ 并放行"]
    Score -->|"mode == monitor"| MonLog["monitored_total++ / 写 Info 级别 waf_monitor 日志并放行"]
    Score -->|"mode == enforce 且 >= block_threshold"| Blk["blocked_total++ / 写 Warn 级别 waf_block 日志并返回 403"]
    Score -->|"mode == enforce 且 log <= score < block"| ObsLog["logged_total++ / 写 waf_log 并放行"]
    StatPass --> Rel["defer state.release()"]
    MonLog --> Rel
    Blk --> Rel
    ObsLog --> Rel
```

### 4.4 安全日志脱敏与可观测链路

```mermaid
flowchart LR
    Evt["WAF 命中事件 (block / monitor / log)"] --> San["sanitizeLogPath(): 剥离 ?query / 过滤控制字符与行分隔符 / UTF-8 有效 <=256B"]
    San --> Flood["每 IP + 事件类型限频 (20 条/秒, 记录 suppressed_prev_sec)"]
    Flood --> LogFile["写入结构化 JSONL (logs/safe.log)"]
    Evt --> Atomic["无高基数原子计数器 (modules/appfirewall/stats.go)"]
    Atomic --> RuntimeAPI["本地回环只读端点 /runtime (waf 分段)"]
    RuntimeAPI --> HealthTool["离线诊断工具 tools/wafhealth (stdin/stdout, 1 MiB 上限)"]
```

### 4.5 策略配置校验与并发安全热重载机制

```mermaid
flowchart TD
    Input["配置变更源 (配置文件 / CLI config waf / 桌面端 GUI)"] --> Norm["NormalizeWAFConfig(): 规范化检测器名与排除路径 (PR #58)"]
    Norm --> Val{"ValidateWAF(): 阈值/倍率/禁根路径全免检"}
    Val -->|"校验失败"| RejectCfg["拒绝应用并保留旧引擎 (零中断)"]
    Val -->|"校验通过"| Lock["buildMu.Lock() 串行化构建"]
    Lock --> Build["构建新 wafState 与去重 policyEngines"]
    Build -->|"构建失败"| KeepOld["返回错误且 current 指针不变"]
    Build -->|"构建成功"| Swap["current.Store(newState) 原子切换"]
    Swap --> Retire["oldState.retire(): 标记 closing"]
    Retire --> CheckIF{"oldState.inFlight == 0 ?"}
    CheckIF -->|"是"| CloseNow["立即 closeAllEngines()"]
    CheckIF -->|"否"| CloseLater["由最后一个在途请求 release() 延迟关闭"]
```

---

## 5. 历史安全问题

在进入重构与加固阶段前，本人对 Fast-Https 既有安全代码开展了源码级安全审计，共定位 **13 项**可复现、可定位的历史缺陷（涵盖 WAF 引擎、访问控制、HTTP 协议解析与跨平台/排除路径边界），现已全部修复并合入 `develop`：

| 缺陷编号 | 严重度 | 历史源码位置 | 缺陷成因与安全影响 | 修复 PR / Commit |
| --- | --- | --- | --- | --- |
| WAF-01 | Critical | `modules/appfirewall/waf.go`、`waf_test.go:57` | GuardianWAF v0.6.0 `Engine.Check` 忽略 `monitor` 模式，且旧单测断言写反，导致生产开启 `monitor` 实际持续阻断业务 | PR #18 (`ba8db6c`) |
| WAF-02 | High | `modules/appfirewall/waf.go:59` | 初始化 `guardianwaf.Config{}` 未显式关闭内置限流与 IPACL，隐式启用 1000/min 限流与 AutoBan，与 `modules/safe` 冲突 | PR #18 (`ba8db6c`) |
| WAF-03 | High | `modules/appfirewall/waf.go:98-111` | 多 Location 共享单一全局引擎且上游默认全开检测器，单 Location 仅配 `sqli` 时仍被其他检测器总分污染误杀 | PR #18 (`ba8db6c`) |
| WAF-04 | High | `modules/appfirewall/waf.go:65-66` | `BuildWAF` 替换指针后立即 `Close` 旧引擎，高并发热重载存在在途请求访问已关闭引擎的竞态风险 | PR #18 (`ba8db6c`) |
| WAF-05 | Medium | `modules/appfirewall/adapter.go` | `monitor` 命中仅写 `Debug` 日志（默认不可见），路径未剥离查询参数导致口令泄露，且无日志防洪水与统计指标 | PR #18 (`ba8db6c`) |
| WAF-06 | Medium | `modules/appfirewall/adapter.go` | 路径截断按字节切分可能破坏中文 UTF-8 编码，且未过滤 Unicode 行分隔符（`U+2028`/`U+2029`）与无效字节 | PR #21 (`91c5397`) |
| WAF-07 | High | `modules/appfirewall/adapter.go` | WAF `clientIP` 仅读取 `X-Forwarded-For`，未对齐 `SAFE-006` 的 `real_ip_header` 与 `set_real_ip_from` | PR #57 (`2a2d3c2`) |
| WAF-08 | High | `config/internal/model/waf.go`、`mapping.go` | 排除路径未先规范化，使用 `//`、`/.`、`/a/..`、`?`、`\` 或控制字符可绕过“禁止根路径 `/` 全免检”校验 | PR #58 (`9a67cd1`) |
| SAFE-01 (S-12a) | High | `modules/safe/counts.go:122-124` | `if cl.num > cl.size { return true }`，高基数源 IP 洪泛耗尽容量后 fail-open，直接绕过 Location 限流 | PR #18 (`ba8db6c`) |
| SAFE-02 (S-12b) | High | `runtime/events/events.go:35-62`、`events_h2.go` | `ConnFilter` 仅在建连时检查一次，已封禁 IP 可通过 keep-alive 或 HTTP/2 复用连接持续发起请求 | PR #18 (`ba8db6c`) |
| SAFE-03 | Medium | `modules/safe/limit.go`、`blacklist.go` | `allow()` 每次全量 O(n) 扫描 map 且无桶上限；黑名单未归一化 IPv4-mapped IPv6（`::ffff:x.x.x.x`） | PR #18 (`ba8db6c`) |
| HTTP-01~06 | High | `runtime/request/parse.go`、`normalize.go`、`events.go`、`events_h2.go` | 对应 S-01a/b/c、S-06a、S-08a、S-22a：多行 TE 未合并、前导 CRLF 未计头长、无 CL 未清空 pipelined 字节、绝对 URI 未规范化、multipart 缺 boundary 未拒 400、H2 空正文跳过列表缺 `DELETE` | PR #18 (`ba8db6c`) |
| DEP-01 / BLD-01 | High | `go.mod`、`runtime/request/normalize_other.go` | `x/net v0.61.0` 存在可达漏洞 `GO-2026-7051` (`CVE-2026-97044`)；上游合并 Windows 保留名拦截后缺少 `!windows` 桩导致非 Windows 编译失败 | PR #21 (`91c5397`)、PR #56 (`a04a0c1`) |

---

## 6. 已完成安全防护工作

本人全部安全防护工作遵循“审计定位 → 最小侵入重构 → 全栈同步 → 自动化验证 → 独立证据留存”的工程路径，按原子化 PR 持续交付至 `develop`：

1. **第一阶段核心重构（PR #18，`ba8db6c`）**：
   - 将 GuardianWAF 升级至 `v0.7.0`（零外部依赖、MIT 许可），完整纳管全部 13 类检测器。
   - 重写 `modules/appfirewall` 引擎生命周期与策略路由，实现 per-location 策略隔离、引用计数延迟关闭热重载、阈值/倍率/排除配置、脱敏日志、单 IP 限频与 `/runtime` `waf` 统计。
   - 闭环 `modules/safe` 的 S-12a/S-12b/高基数限流/IPv4-IPv6 归一化，以及 `runtime/request` 与 `runtime/events` 的 6 项 HTTP 协议安全遗留缺陷。
   - 完成全栈配置同步：新增 CLI `fast-https config waf` / `show`、桌面端设置页 WAF 配置分组及中英文 i18n 字典对齐、重生成 man 手册与使用文档。
2. **第二阶段证据与依赖加固（PR #21，`91c5397`）**：
   - 重写安全日志路径脱敏函数，保障有效 UTF-8 且总字节长度 `<=256`，引入 `FuzzWAFLogPathInvariants` 模糊测试。
   - 升级主模块至 Go `1.27.5` 并更新 `golang.org/x/net` 消除 `GO-2026-7051` 可达漏洞。
   - 新增离线健康摘要诊断工具 `tools/wafhealth`（只读 stdin/stdout，1 MiB 输入上限）及 51 次跨模式良性回归测试 `TestWAFBenignCorpus`。
3. **跨平台构建、可信代理与排除路径专项加固（PR #56/#57/#58）**：
   - PR #56（`a04a0c1`）：新增 `runtime/request/normalize_other.go` 恢复 Linux/macOS 编译。
   - PR #57（`2a2d3c2`）：对齐 `SAFE-006`，在 `modules/appfirewall/adapter.go` 中接入 `real_ip_header` 与 `set_real_ip_from`，补充 `realip_test.go`。
   - PR #58（`9a67cd1`）：在 `config/internal/model/waf.go` 与 `modules/appfirewall/mapping.go` 中对排除路径先规范化再校验，彻底封堵根路径绕过变体。
4. **真实攻击拦截验证工具与审计证据库（PR #60，`f9fc088`）**：
   - 构建本地隔离回环验证程序 `tools/wafverify`，无需外部靶场即可一键复现 60 项安全检查与 4 档并发性能基准。
   - 产出完整可审计证据库 `docs/research/security-evidence/`，包含原始日志、CSV/JSON 矩阵、8 张高清可视化证据图及全文件 SHA256 清单 `manifest.json`。

---

## 7. WAF 防护能力

### 7.1 GuardianWAF v0.7.0 引擎与 13 类检测器

本轮将嵌入式 WAF 引擎从 `v0.6.0` 升级至 `v0.7.0`，彻底消除旧版 `Check` 忽略 `monitor` 模式和隐式启用内置限流的缺陷，并显式纳管全部 13 类 L7 检测器：

| 类别分组 | 检测器标识 | 主要覆盖风险 |
| --- | --- | --- |
| 注入类（6 类） | `sqli`、`cmdi`、`xxe`、`ssti`、`nosqli`、`ldapi` | SQL 注入、OS 命令注入、XML 外部实体、服务端模板注入、NoSQL 操作符注入、LDAP 注入 |
| 客户端与头部类（3 类） | `xss`、`crlf`、`openredirect` | 反射/存储型跨站脚本特征、CRLF 响应头注入/拆分、开放重定向钓鱼 |
| 文件与服务端访问类（2 类） | `lfi`、`ssrf` | 路径穿越（`../`）、伪协议文件包含（`php://` 等）、内网/云元数据 SSRF |
| 协议与接口滥用类（2 类） | `smuggling`、`graphql` | HTTP 请求走私特征辅助检测、GraphQL 内省/深度/批量查询滥用 |

### 7.2 三模式语义与 Per-Location 策略隔离

- **`disabled`**：关闭 WAF 检查；未配置全局或 location 规则时热路径仅执行一次原子指针读取（微基准 `1.76 ns/op`，`0 B/op`）。
- **`monitor`**：执行完整检测器评分，命中后向 `safe.log` 写入 `level: "info"`、`event_type: "waf_monitor"` 结构化日志并累加 `monitored_total`，同时放行请求至下游，适合新业务灰度观察。
- **`enforce`**：命中 `score >= block_threshold`（默认 `50`）时立即返回 `HTTP 403 Forbidden`，写入 `level: "warn"`、`event_type: "waf_block"` 日志且请求绝不触达后端；若处于 `[log_threshold, block_threshold)`（默认 `[25, 50)`）区间则仅记观察日志并放行。
- **Per-Location 严格隔离**：`modules/appfirewall/waf.go` 按各 Location 归一化后的检测器集合生成稳定排序键，构建并复用独立的 `policyEngines`。在 `CFG-002` 实测中，仅启用 `sqli` 的 `/sql` 路径收到 XSS 载荷不会被其他未启用检测器评分污染。

### 7.3 灵敏度调优与排除路径防绕过（PR #58）

- 支持 `block_threshold`、`log_threshold`、`multipliers`（单检测器权重倍率）以及路径前缀级 `exclusions`（必须指定路径前缀、待排除检测器列表与 `reason`）。
- 针对历史上可能通过非规范化路径绕过“禁止对根路径 `/` 排除全部检测器”的问题，PR #58（`9a67cd1`）在 `config/internal/model/waf.go` 与 `modules/appfirewall/mapping.go` 引入严格路径归一化与拒绝规则：
  - 拒绝包含 `?`、`#`、`\` 或 ASCII 控制字符的排除路径；
  - 将 `//`、`/.`、`/a/..` 等等价路径规范化为 `/` 后统一执行根路径全免检禁止校验；
  - 运行时匹配与校验阶段使用同一规范化路径，消除配置校验与实际匹配之间的语义偏差。

---

## 8. HTTP 协议安全

WAF 不能替代协议解析层的严谨性。针对 `docs/develop/plans/security-and-bugfix-followup.md` 中遗留的协议边界问题，本人在 PR #18 与 PR #56 中完成了以下核心加固：

| 编号 | 源码位置 | 加固内容与防御目标 | 验证测试 |
| --- | --- | --- | --- |
| S-01a | `runtime/request/parse.go` | 合并多行 `Transfer-Encoding` 请求头，严格检测 `TE` 与 `Content-Length` 同时存在或非合法 `chunked` 组合并返回 `400 Bad Request`（RFC 9112 §6.1/§6.3） | `runtime/request/security_hardening_test.go`、`HTTP-001` |
| S-01b | `runtime/events/events.go` | 将请求起始前的合法前导 CRLF 计入 `headerLen` 上限统计，防止攻击者发送大量空行绕过 431 请求头大小限制 | `runtime/events/security_hardening_test.go` |
| S-01c | `runtime/events/events.go` | 对无 `Content-Length` 且非 chunked 的请求显式清空正文缓存，防止 HTTP Pipelining 残留字节走私至下一请求 | `runtime/events/security_hardening_test.go` |
| S-06a | `runtime/request/normalize.go` | 统一规范化绝对 URI 形式（`http://host/path`）的请求目标，避免绝对 URI 绕过路径正则匹配与 WAF 路径规则 | `runtime/request/security_hardening_test.go` |
| S-08a | `runtime/request/parse.go` | 对 `multipart/*` 请求强制校验 `boundary` 参数存在且非空，缺失或畸形时直接返回 `400` | `runtime/request/security_hardening_test.go` |
| S-22a | `runtime/events/events_h2.go` | HTTP/2 在 `ContentLength == 0 && len(TransferEncoding) == 0` 时统一跳过无效正文读取（补齐 `DELETE` 等方法），并与 HTTP/1.1 共享同一 `NormalizePath` 与 WAF 入口 | `TestWAFH1AndH2Consistency`、`HTTP-002` |
| BLD-01 | `runtime/request/normalize_other.go` | 为非 Windows 平台（`!windows`）补齐 `windowsReservedPath` 桩函数，修复 Linux/macOS 编译中断（PR #56，`a04a0c1`） | 跨平台 `go build ./...` |

在 `tools/wafverify` 实测中，`HTTP-001` 向端口发送同时携带 `Content-Length` 与 `Transfer-Encoding: chunked` 的原生走私报文，服务器在协议解析阶段直接返回 `HTTP 400` 且未触发后端；`HTTP-002` 验证了相同 SQLi 载荷在 HTTP/1.1 与 HTTP/2 下均返回 `HTTP 403` 且记录一致的 `safe.log`（分别标注 `"proto":"HTTP/1.1"` 与 `"proto":"HTTP/2"`）。

---

## 9. 访问控制与资源保护

本层加固集中在 `modules/safe` 与 `runtime/events`，同时严格遵守仓库架构约束：**完整保留 `modules/safe/control.go` 及其全部控制面热更新覆盖接口，不破坏现有运维生态**。

1. **S-12a：Location 限流超容量 fail-closed（`modules/safe/counts.go`）**：
   - 将原容量耗尽时的 `return true`（fail-open）修正为：先触发一次强制过期清扫；若清扫后仍达 `size` 上限，则对新 IP 执行 **fail-closed 拒绝（返回 `429`）** 并记录 `LocationCapacityRejected` 计数。
   - 在 `RATE-002` 实测中，配置 `size=2` 并在填满 2 个不同源 IP 后发起第 3 个新 IP 请求，成功返回 `HTTP 429`（`fail_closed=true`）。
2. **S-12b：Keep-alive 与 HTTP/2 复用连接请求级复检（`runtime/events/events.go`、`events_h2.go`）**：
   - 在长连接第 2 个及后续 HTTP/1.1 请求以及 HTTP/2 后续 Stream 上复检 `ConnFilter`，确保在连接建立后动态加入黑名单或触发限流的客户端立即失效。
3. **IPv4 / IPv6 映射地址归一化（`modules/safe/blacklist.go`、`safe.go`）**：
   - 统一采用 `netip.ParseAddr().Unmap()`，将 IPv4-mapped IPv6（如 `::ffff:203.0.113.10`）与纯 IPv4（`203.0.113.10`）归一化为同一地址键。`ACL-001` 实测验证命中目标 IP 及 mapped-IPv6 均返回 `403`，且不误伤其他 IP。
4. **高基数限流内存保护（`modules/safe/limit.go`）**：
   - 取消每次 `allow()` 的 O(n) 全量 map 扫描，改为 30 秒节流清扫并设置 100,000 桶硬上限，防止高基数随机源 IP 洪泛引发 CPU 飙升与 OOM。
5. **可信代理来源对齐（PR #57，`2a2d3c2`）**：
   - 在 `modules/appfirewall/adapter.go` 中对齐 `SAFE-006` 语义：当且仅当直连对端命中 `proxy.trusted_proxies` 或 `set_real_ip_from` 时，才按配置的 `real_ip_header`（或自右向左解析 `X-Forwarded-For`）提取真实客户端 IP；遇到非受信来源直接忽略伪造头，遇到 XFF 中非法 IP 项立即中止解析并回退至已验证对端。`ACL-002` 实测通过（`ok=true`）。

---

## 10. 安全日志与可观测性

为防止安全日志本身成为信息泄露口或磁盘拒绝服务放大器，本人在 PR #18 与 PR #21 中构建了完整的脱敏审计与无高基数观测体系：

1. **严格路径脱敏与日志注入防护（`modules/appfirewall/adapter.go`）**：
   - 自动剥离 `?query` 及后续查询参数，杜绝 URL 中的 `token`、`password`、`session` 写入 `safe.log`（`LOG-001` 实测 `token=REDACTED_SECRET` 零泄露）。
   - 过滤全部 ASCII 控制字符（`< 0x20`、`0x7F`）及 Unicode 行分隔符（`U+2028`、`U+2029`）与无效 UTF-8 字节，确保每条日志为严格单行 JSONL（`LOG-002` 实测 `clean_jsonl=true`）。
   - 按 UTF-8 rune 边界截断至总长 `<= 256` 字节（含截断标记），避免切断中文字符引发下游 JSON 解析异常。该不变量经 `FuzzWAFLogPathInvariants` 连续模糊测试 77,286 次（3s）/ 210,884 次（10s）零违规。
2. **单 IP 限频防日志洪水**：
   - 按“源 IP + 事件类型”维度每秒最多写 20 条。键仍保留时，下一次换窗口并写出日志可携带此前抑制数 `suppressed_prev_sec`；满表未接纳的新键不承诺有逐键抑制摘要。
   - **2026-12-29 增量（LOG-003，评审中）**：4,096 槽满后，同一秒窗口至多清理一次；相隔至少两个秒窗口未更新的槽可回收，仍满则抑制新键日志，不改变 WAF 放行/阻断、事件字段或配置。满表已有键微基准中位数 36,521 → 56.17 ns/op；单键 45.57 → 48.29 ns/op，四组均 0 B/op。只测限频记账，不是站点吞吐提升。详见[原始逐轮数据](./benchmark-data/waf-log-window-20261229.csv)。
3. **无高基数 `/runtime` `waf` 统计分段（`modules/appfirewall/stats.go`）**：
   - 仅使用固定维度原子计数器，不按 URL 或客户端 IP 建表，暴露 `enabled`、`mode`、`block_threshold`、`log_threshold`、`detectors`、`exclusions_count`、`policy_engines`、`inspected_total`、`blocked_total`、`monitored_total`、`logged_total`、`passed_total` 及固定 13 键的 `by_detector`。
4. **离线健康摘要工具 `tools/wafhealth`（PR #21）**：
   - 纯本地只读诊断工具，从标准输入读取保存的 `/runtime` JSON 快照（1 MiB 上限，零网络、零写配置），输出模式状态、检查/阻断/监控累计值与排除条数；当前工具不计算阻断占比，也不输出检测器分布。

---

## 11. 真实攻击拦截证据

本章全部实测证据由本地隔离验证工具 `tools/wafverify` 在代码基线 `V1.7.1`（`19a94bd` → PR #60 合入 `f9fc088`）上自动执行采集，运行环境为 `linux/amd64`、`go1.27.5`、20 核 CPU，目标监听仅绑定 `127.0.0.1` 随机端口并连接受控模拟后端（`httptest.NewServer`），所有样本均为公开无害化检测语料，严禁对任何外部目标发起测试。

### 11.1 验证方法与三模式对照总表

每个攻击样本（`WAF-001` ~ `WAF-012`）均依次在 `disabled`、`monitor`、`enforce` 三种模式下通过真实 HTTP 客户端发起端到端请求，同时校验三项独立证据：① 客户端收到的 HTTP 状态码；② `logs/safe.log` 是否写入匹配的结构化日志；③ 模拟后端 `logs/backend_received.jsonl` 是否实际收到该请求。

| 用例编号 | 攻击类别 | `disabled` 模式 | `monitor` 模式 | `enforce` 模式 | 命中检测器与评分 | 验收结论 |
| --- | --- | --- | --- | --- | --- | --- |
| `WAF-001` | SQL 注入 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `sqli` (400) | PASS |
| `WAF-002` | XSS 跨站脚本 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `cmdi,xss` (350) | PASS |
| `WAF-003` | 路径穿越 (LFI) | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `lfi` (155) | PASS |
| `WAF-004` | 文件包含 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `lfi` (240) | PASS |
| `WAF-005` | 命令注入 (CMDi) | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `cmdi,lfi` (240) | PASS |
| `WAF-006` | SSRF 服务端请求伪造 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `ssrf` (160) | PASS |
| `WAF-007` | XXE 外部实体注入 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `cmdi,lfi,ssrf,xxe` (510) | PASS |
| `WAF-008` | 模板注入 (SSTI) | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `sqli,ssti,xss` (410) | PASS |
| `WAF-009` | NoSQL 注入 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `cmdi,nosqli` (210) | PASS |
| `WAF-010` | CRLF 注入 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `crlf,openredirect` (145) | PASS |
| `WAF-011` | 恶意重定向 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `openredirect` (180) | PASS |
| `WAF-012` | GraphQL 安全滥用 | 200 / 到达后端 / 无日志 | 200 / 到达后端 / 记日志 | **403 / 后端未收 / 记阻断** | `graphql` (60) | PASS |

---

### 11.2 WAF-001：SQL 注入（SQLi）

- **风险背景**：攻击者在登录或查询参数中注入 SQL 布尔永真与 `UNION SELECT` 语句，企图绕过认证或拖取数据库敏感表数据（OWASP A03:2021）。
- **实现原理**：GuardianWAF `sqli` 检测器基于词法分词（tokenizer）解析表单、查询串与请求体中的 SQL 语法结构并累计风险评分；总分达到 `block_threshold`（50）时在 `enforce` 模式下阻断。
- **源码位置**：`modules/appfirewall/waf.go`、`modules/appfirewall/mapping.go`、`modules/appfirewall/adapter.go`。
- **测试方法**：向 `POST /api/login?audit=sqli&token=REDACTED_SECRET` 发送表单载荷 `user=admin&pswd=' OR '1'='1' UNION SELECT username,password FROM users--`，依次在 `disabled`/`monitor`/`enforce` 三模式下执行。
- **预期与实际结果**：`disabled` 返回 `200` 且到达后端（`seq=1`）；`monitor` 返回 `200`、到达后端（`seq=13`）并记录 `waf_monitor`；`enforce` 返回 `403`、未到达后端且记录 `waf_block`（`score=400`）。
- **证据截图**：

![WAF-001 SQL 注入三模式实测证据](./security-evidence/screenshots/WAF-001_E04_E05_E06_sqli_3mode_20261229.png)

- **真实安全日志（`logs/safe.log` 第 13 行）**：
  ```json
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/login","detectors":"sqli","score":400,"mode":"enforce","action":"block","blocked":true,"request_id":"1351eb9e-a685-c19f-0a44-a3f79af7e012","time":"2026-12-29T22:31:28.429+08:00","message":"request blocked by waf"}
  ```
  注：`path` 已自动剥离 `?audit=sqli&token=REDACTED_SECRET`，实现同步脱敏验证（`LOG-001`）。
- **后端未接收验证**：`logs/backend_received.jsonl` 中仅存在 `WAF-001` 的 `disabled`（`seq=1`）与 `monitor`（`seq=13`）记录，`enforce` 模式下记录数为 **0**。
- **Commit 与 PR**：PR #18（`ba8db6c`）、PR #60（`f9fc088`）。
- **已知限制**：对业务层二次拼接的存储型 SQL 注入或高度自定义的加密私有协议载荷，仍需后端严格采用参数化查询兜底。

---

### 11.3 WAF-002：跨站脚本攻击（XSS）

- **风险背景**：攻击者通过评论或表单提交 `<script>` 与事件处理器（`onerror`），诱导受害者浏览器执行恶意脚本窃取 Cookie 或会话凭证。
- **实现原理**：GuardianWAF `xss` 检测器识别 HTML 标签、事件属性及危险协议上下文，与相关检测器协同评分并在达到阈值后阻断。
- **源码位置**：`modules/appfirewall/waf.go`、`modules/appfirewall/adapter.go`。
- **测试方法**：向 `POST /api/comment` 发送 JSON 载荷 `{"text":"<script>alert(1)</script><img src=x onerror=alert(document.cookie)>"}`。
- **预期与实际结果**：`disabled` 返回 `200`（`seq=2`）；`monitor` 返回 `200`（`seq=14`）并写入监控日志；`enforce` 返回 `403`、阻断评分 `350`（命中 `cmdi,xss`）且未到达后端。
- **证据截图**：

![WAF-002 XSS 跨站脚本三模式实测证据](./security-evidence/screenshots/WAF-002_E04_E05_E06_xss_3mode_20261229.png)

- **真实安全日志（`logs/safe.log` 第 14 行）**：
  ```json
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/comment","detectors":"cmdi,xss","score":350,"mode":"enforce","action":"block","blocked":true,"request_id":"350045b1-719b-16f5-62b3-5a36dd1de45c","time":"2026-12-29T22:31:28.430+08:00","message":"request blocked by waf"}
  ```
- **后端未接收验证**：`logs/backend_received.jsonl` 中 `WAF-002` 在 `enforce` 模式下记录数为 **0**。
- **Commit 与 PR**：PR #18（`ba8db6c`）、PR #60（`f9fc088`）。
- **已知限制**：纯前端 DOM-based XSS（仅在 URL `#fragment` 中传递，不发送至服务端）超出服务端 WAF 可见范围，需前端编码与 CSP 协同防护。

---

### 11.4 WAF-003 与 WAF-004：路径穿越（LFI）与文件包含

- **风险背景**：攻击者利用 `../` 目录跳转序列或 `php://filter` 等流包装器读取 `/etc/passwd`、配置文件或应用源码，引发敏感信息泄露或远程代码执行。
- **实现原理**：协议层先经 `runtime/request/normalize.go` 规范化请求路径；WAF 层由 `lfi` 检测器对查询参数与正文中的多层目录穿越及伪协议文件包含特征评分拦截。
- **源码位置**：`runtime/request/normalize.go`、`modules/appfirewall/waf.go`、`modules/appfirewall/mapping.go`。
- **测试方法**：
  - `WAF-003`：`GET /api/files?path=../../../../etc/passwd`
  - `WAF-004`：`GET /api/render?tpl=php://filter/convert.base64-encode/resource=../../../etc/passwd`
- **预期与实际结果**：两项用例在 `disabled`（`seq=3,4`）与 `monitor`（`seq=15,16`）下均按预期返回 `200`；在 `enforce` 模式下均返回 `403`，命中 `lfi`（评分分别为 `155` 与 `240`），且后端未收到请求。
- **证据截图**：

![WAF-003 路径穿越与 WAF-004 文件包含实测证据](./security-evidence/screenshots/WAF-003_WAF-004_E04_E05_lfi_inclusion_20261229.png)

- **真实安全日志（`logs/safe.log` 第 15–16 行）**：
  ```json
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"GET","path":"/api/files","detectors":"lfi","score":155,"mode":"enforce","action":"block","blocked":true,"request_id":"1eb36bcd-6282-fb3d-e514-bfe80c85c36a","time":"2026-12-29T22:31:28.431+08:00","message":"request blocked by waf"}
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"GET","path":"/api/render","detectors":"lfi","score":240,"mode":"enforce","action":"block","blocked":true,"request_id":"409b52db-8092-9e13-7a75-ed65f9120af2","time":"2026-12-29T22:31:28.432+08:00","message":"request blocked by waf"}
  ```
- **后端未接收验证**：`logs/backend_received.jsonl` 中 `WAF-003`、`WAF-004` 在 `enforce` 模式下记录数均为 **0**。
- **Commit 与 PR**：PR #18（`ba8db6c`）、PR #56（`a04a0c1`）、PR #60（`f9fc088`）。
- **已知限制**：若后端自行将无特殊字符的文件 ID 映射到越权路径（IDOR），需依赖业务层白名单与根目录隔离（`filepath.Clean` + 前缀校验）。

---

### 11.5 WAF-005 与 WAF-006：命令注入（CMDi）与 SSRF

- **风险背景**：命令注入通过 `;`、`|` 等 Shell 元字符在服务器执行任意 OS 命令；SSRF 诱导后端访问内网服务或云主机元数据地址（如 `169.254.169.254`），导致 IAM 凭证泄露。
- **实现原理**：`cmdi` 检测器识别命令连接符与高危系统命令组合；`ssrf` 检测器识别链路本地地址、云元数据 URL 及内网回环/私有网段目标。
- **源码位置**：`modules/appfirewall/waf.go`、`modules/appfirewall/mapping.go`。
- **测试方法**：
  - `WAF-005`：`POST /api/ping`，表单正文 `host=127.0.0.1;cat /etc/passwd|id;whoami`
  - `WAF-006`：`POST /api/fetch`，JSON 正文 `{"url":"http://169.254.169.254/latest/meta-data/iam/security-credentials/"}`
- **预期与实际结果**：`disabled`（`seq=5,6`）与 `monitor`（`seq=17,18`）均按预期通过；`enforce` 模式下均返回 `403`，其中 `WAF-005` 命中 `cmdi,lfi`（评分 `240`），`WAF-006` 命中 `ssrf`（评分 `160`）。
- **证据截图**：

![WAF-005 命令注入与 WAF-006 SSRF 实测证据](./security-evidence/screenshots/WAF-005_WAF-006_E04_E05_cmdi_ssrf_20261229.png)

- **真实安全日志（`logs/safe.log` 第 17–18 行）**：
  ```json
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/ping","detectors":"cmdi,lfi","score":240,"mode":"enforce","action":"block","blocked":true,"request_id":"cca45613-51f0-5fb5-f3a2-7aed1280a8fe","time":"2026-12-29T22:31:28.433+08:00","message":"request blocked by waf"}
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/fetch","detectors":"ssrf","score":160,"mode":"enforce","action":"block","blocked":true,"request_id":"2e8045a7-43df-9c19-e8d5-9d4d738eb0b9","time":"2026-12-29T22:31:28.433+08:00","message":"request blocked by waf"}
  ```
- **后端未接收验证**：`logs/backend_received.jsonl` 中 `WAF-005`、`WAF-006` 在 `enforce` 模式下记录数均为 **0**。
- **Commit 与 PR**：PR #18（`ba8db6c`）、PR #60（`f9fc088`）。
- **已知限制**：SSRF 若通过公网域名 DNS Rebinding 或 302 跳转至内网 IP，无法仅凭入站 HTTP 报文静态判定，需上游业务在出站 Dial 阶段校验解析后的目标 IP。

---

### 11.6 WAF-007、WAF-008 与 WAF-009：XXE、模板注入（SSTI）与 NoSQL 注入

- **风险背景**：XXE 利用 XML `DOCTYPE`/`ENTITY` 声明读取本地文件或触发外带 SSRF；SSTI 利用模板表达式（如 Jinja2/SpEL）实现远程代码执行；NoSQL 注入通过 `$ne`、`$regex`、`$where` 等操作符绕过查询条件。
- **实现原理**：GuardianWAF v0.7.0 分别通过 `xxe`、`ssti`、`nosqli` 检测器解析 XML 实体声明、常见模板引擎危险表达式与 NoSQL JSON 操作符结构。
- **源码位置**：`modules/appfirewall/waf.go`、`modules/appfirewall/mapping.go`。
- **测试方法**：
  - `WAF-007`：`POST /api/xml`（`application/xml`），正文 `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>`
  - `WAF-008`：`POST /api/template`（`application/json`），正文含 `{{7*7}}`、`${T(java.lang.Runtime).getRuntime().exec('id')}`、`{{config.__class__.__init__.__globals__}}`
  - `WAF-009`：`POST /api/nosql`（`application/json`），正文 `{"username":{"$ne":null},"password":{"$regex":".*"},"$where":"this.password.length > 0"}`
- **预期与实际结果**：三项用例在 `disabled`（`seq=7,8,9`）与 `monitor`（`seq=19,20,21`）均返回 `200`；在 `enforce` 模式下全部返回 `403` 且后端未收到请求，评分依次为 `510`（`cmdi,lfi,ssrf,xxe`）、`410`（`sqli,ssti,xss`）与 `210`（`cmdi,nosqli`）。
- **证据截图**：

![WAF-007 XXE、WAF-008 SSTI 与 WAF-009 NoSQLi 实测证据](./security-evidence/screenshots/WAF-007_WAF-008_WAF-009_xxe_ssti_nosqli_20261229.png)

- **真实安全日志（`logs/safe.log` 第 19–21 行）**：
  ```json
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/xml","detectors":"cmdi,lfi,ssrf,xxe","score":510,"mode":"enforce","action":"block","blocked":true,"request_id":"bc97258e-a513-df2e-9445-c0b735f21851","time":"2026-12-29T22:31:28.434+08:00","message":"request blocked by waf"}
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/template","detectors":"sqli,ssti,xss","score":410,"mode":"enforce","action":"block","blocked":true,"request_id":"e52d0e28-8aad-c25c-b9e2-60c55157a245","time":"2026-12-29T22:31:28.436+08:00","message":"request blocked by waf"}
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/nosql","detectors":"cmdi,nosqli","score":210,"mode":"enforce","action":"block","blocked":true,"request_id":"5793ee9c-34e0-fd5b-c0ac-15b149ec9cdd","time":"2026-12-29T22:31:28.437+08:00","message":"request blocked by waf"}
  ```
- **后端未接收验证**：`logs/backend_received.jsonl` 中 `WAF-007`、`WAF-008`、`WAF-009` 在 `enforce` 模式下记录数均为 **0**。
- **Commit 与 PR**：PR #18（`ba8db6c`）、PR #60（`f9fc088`）。
- **已知限制**：后端 XML 解析器仍应默认禁用外部实体（DTD）；对允许用户编写合法模板语法的 CMS 路径，应通过最小作用域 `exclusions` 精准豁免并配合后端沙箱。

---

### 11.7 WAF-010、WAF-011 与 WAF-012：CRLF 注入、恶意重定向与 GraphQL 安全

- **风险背景**：CRLF 注入在参数中嵌入 `%0d%0a` 伪造响应头（如 `Set-Cookie`）引发响应拆分；开放重定向将用户引流至钓鱼站点；GraphQL 内省查询（`__schema`）暴露完整 API 拓扑，为后续精准攻击提供情报。
- **实现原理**：PR #18 升级 GuardianWAF `v0.7.0` 后新增并显式纳管 `crlf`、`openredirect`、`graphql` 检测器，对 URL 编码换行符、跨站跳转参数及 GraphQL 内省/异常查询深度执行拦截。
- **源码位置**：`modules/appfirewall/waf.go`、`modules/appfirewall/mapping.go`、`config/internal/model/waf.go`。
- **测试方法**：
  - `WAF-010`：`GET /api/redirect?next=home%0d%0aSet-Cookie:%20admin=true%0d%0aX-Injected:%20yes`
  - `WAF-011`：`GET /api/jump?redirect=https://evil.example.com/phishing&next=//evil.example.com/login`
  - `WAF-012`：`POST /api/graphql`（`application/json`），正文 `{"query":"query IntrospectionQuery { __schema { types { name fields { name } } } }"}`
- **预期与实际结果**：三项用例在 `disabled`（`seq=10,11,12`）与 `monitor`（`seq=22,23,24`）均返回 `200`；在 `enforce` 模式下全部返回 `403` 且后端未收到请求，评分依次为 `145`（`crlf,openredirect`）、`180`（`openredirect`）与 `60`（`graphql`）。
- **证据截图**：

![WAF-010 CRLF、WAF-011 恶意重定向与 WAF-012 GraphQL 实测证据](./security-evidence/screenshots/WAF-010_WAF-011_WAF-012_crlf_redirect_graphql_20261229.png)

- **真实安全日志（`logs/safe.log` 第 22–24 行）**：
  ```json
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"GET","path":"/api/redirect","detectors":"crlf,openredirect","score":145,"mode":"enforce","action":"block","blocked":true,"request_id":"00a26a88-4e47-9f4f-113f-87255ae7a836","time":"2026-12-29T22:31:28.438+08:00","message":"request blocked by waf"}
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"GET","path":"/api/jump","detectors":"openredirect","score":180,"mode":"enforce","action":"block","blocked":true,"request_id":"69d25f1c-2a9e-4ed3-b6d1-0daccf84f482","time":"2026-12-29T22:31:28.440+08:00","message":"request blocked by waf"}
  {"level":"warn","kind":"safe","remote_addr":"127.0.0.1","remote_ip":"127.0.0.1","reason":"waf","reject_reason":"waf","rule":"waf","event_type":"waf_block","proto":"HTTP/1.1","method":"POST","path":"/api/graphql","detectors":"graphql","score":60,"mode":"enforce","action":"block","blocked":true,"request_id":"fdb8b05b-cbd0-4020-90b2-77744b6f1f19","time":"2026-12-29T22:31:28.441+08:00","message":"request blocked by waf"}
  ```
- **后端未接收验证**：`logs/backend_received.jsonl` 中 `WAF-010`、`WAF-011`、`WAF-012` 在 `enforce` 模式下记录数均为 **0**。
- **Commit 与 PR**：PR #18（`ba8db6c`）、PR #60（`f9fc088`）。
- **已知限制**：若业务确实存在合法跨站跳转（如 OAuth2 `redirect_uri`），需结合业务白名单校验并对特定路径微调 `openredirect` 倍率或最小作用域排除。

---

### 11.8 协议、访问控制、限流、日志与配置专项验证摘要

除 12 类攻击样本外，`tools/wafverify` 同步执行了 12 项非攻击类安全基线检查，全部 **PASS**（详见 `results/matrix.csv` 第 50–61 行与 `results/summary.json`）：

| 检查编号 | 验证项 | 实测结果 | 状态 |
| --- | --- | --- | --- |
| `HTTP-001` | HTTP 异常输入处理（`TE` + `CL` 走私帧头） | 返回 `HTTP 400`，未触达后端 | PASS |
| `HTTP-002` | HTTP/1.1 与 HTTP/2 WAF 判定一致性 | 同类 SQLi 在 H1/H2 均返回 `403` 且记录一致日志（`consistent_block=true`） | PASS |
| `ACL-001` | IP 黑名单与 IPv4/IPv6 归一化 | 命中目标 IP 与 `::ffff:` mapped-IPv6 均返回 `403`，不误伤其他 IP | PASS |
| `ACL-002` | 可信代理来源验证（`SAFE-006` + PR #57） | 受信代理提取 `X-Real-IP`，非受信代理忽略伪造头（`ok=true`） | PASS |
| `RATE-001` | Location 计数限流 | `rate=2` 后第 3 次请求返回 `HTTP 429`（`enforced=true`） | PASS |
| `RATE-002` | 限流状态容量上限 fail-closed（S-12a） | `size=2` 满后新 IP 返回 `HTTP 429`（`fail_closed=true`） | PASS |
| `LOG-001` | 安全日志脱敏（禁止泄露 query 凭证） | `safe.log` 不含 `REDACTED_SECRET`（`no_secret_leak=true`） | PASS |
| `LOG-002` | 日志注入防护（控制字符/行分隔符过滤） | `safe.log` 保持严格单行 JSONL 无原始 CR 注入（`clean_jsonl=true`） | PASS |
| `CFG-001` | WAF 三模式切换（`disabled`/`monitor`/`enforce`） | 36 次三模式攻击对照 100% 符合预期 | PASS |
| `CFG-002` | 多 Location 策略隔离 | `sqli`-only location 不被 XSS 载荷误伤（`isolated=true`） | PASS |
| `CFG-003` | 非法配置热重载保留旧引擎 | 非法配置报错且旧引擎持续返回 `403`（`kept_previous=true`） | PASS |
| `PERF-001` | 安全防护四档并发性能对照 | 4 档共 25,600 次请求 0 错误完成 | PASS |

---

## 12. 正常业务误报测试

### 12.1 端到端 `FP-001` 实测（`enforce` 模式，全 13 类检测器）

在开启全部 13 类检测器且处于 `enforce` 严格阻断模式下，`tools/wafverify` 发起 12 类典型正常业务请求，结果 **12 / 12 全部正常放行（0 误报，0.0% 误报率）**，且 `safe.log` 无任何误触发告警：

| 用例编号 | 业务场景 | 方法与路径 | 状态码 | 后端到达 | 结论 |
| --- | --- | --- | --- | --- | --- |
| `FP-001-01` | 正常中文 JSON | `POST /api/notes` | 200 | true (`seq=25`) | PASS |
| `FP-001-02` | 正常表单提交 | `POST /api/profile` | 200 | true (`seq=26`) | PASS |
| `FP-001-03` | 正常中文 URL 查询参数 | `GET /api/search?q=%E5%AE%89%E5%85%A8...` | 200 | true (`seq=27`) | PASS |
| `FP-001-04` | 正常 Cookie 携带 | `GET /api/session` | 200 | true (`seq=28`) | PASS |
| `FP-001-05` | 正常 REST API 更新 | `PUT /api/v1/items/1024` | 200 | true (`seq=29`) | PASS |
| `FP-001-06` | 正常合法特殊字符（货币符号/邮箱） | `POST /api/feedback` | 200 | true (`seq=30`) | PASS |
| `FP-001-07` | 正常技术关键词搜索 | `GET /api/docs?keyword=golang+http2+keep-alive+benchmark` | 200 | true (`seq=31`) | PASS |
| `FP-001-08` | 正常静态资源访问 | `GET /index.html` | 200 | false (静态直出) | PASS |
| `FP-001-09` | 正常 Markdown 文本 | `POST /api/articles` | 200 | true (`seq=32`) | PASS |
| `FP-001-10` | 正常 CI Webhook JSON | `POST /api/hooks/ci` | 200 | true (`seq=33`) | PASS |
| `FP-001-11` | 正常 DELETE API | `DELETE /api/v1/drafts/77` | 200 | true (`seq=34`) | PASS |
| `FP-001-12` | 正常 HEAD 探测 | `HEAD /index.html` | 200 | false (静态直出) | PASS |

### 12.2 跨模式良性语料回归（`TestWAFBenignCorpus`）

在 PR #21 中补充的 `modules/appfirewall/benign_corpus_test.go` 覆盖 3 种模式 × 17 类协议/载荷形态（含中文 JSON、表单、HTML 富文本、Markdown、multipart、Webhook、HTTP/1.1 WebSocket 握手请求等），共 **51 次跨模式回归测试**，在 `enforce`（17 例）与 `monitor`（17 例）下均实现 **0 阻断、0 误报命中**，且原方法、路径与正文保持不变。

### 12.3 语料边界说明（严谨口径）

上述 0% 误报率仅代表当前合成验证语料（`FP-001` 12 例 + `TestWAFBenignCorpus` 51 次回归）的结果，**不直接等同于所有复杂生产业务的零误报承诺**。对于包含大段代码片段、富文本编辑器 HTML、SQL 教学文本或自定义模板语法的真实业务接口，生产上线时仍应先经 `monitor` 模式观察 24–72 小时，并结合 `multipliers` 与最小作用域 `exclusions` 开展误报治理。

---

## 13. 性能与稳定性验证

### 13.1 回环反向代理四档并发基准（`benchmarks/perf.csv`）

在 `linux/amd64`、`go1.27.5`、20 逻辑 CPU 环境下，`tools/wafverify` 通过真实 HTTP 客户端向本地回环反向代理端点发起四档并发压测（每档 16 并发、共 6,400 请求，四档合计 25,600 请求），结果全部 **0 错误**：

| 压测场景 | 并发度 | 总请求数 | 总耗时 (ms) | QPS | 平均延迟 (µs) | P50 (µs) | P95 (µs) | P99 (µs) | 错误数 | 堆增量 (KB) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `waf_disabled`（基线） | 16 | 6,400 | 141 | **45,092.5** | 325.9 | 130.0 | 1,123.0 | 1,958.0 | 0 | 5,534 |
| `waf_monitor_13`（监控 13 类） | 16 | 6,400 | 159 | **40,010.1** | 382.1 | 162.0 | 1,471.0 | 2,707.0 | 0 | 14,530 |
| `waf_enforce_6`（阻断 6 核心类） | 16 | 6,400 | 283 | **22,604.5** | 680.7 | 196.0 | 2,635.0 | 4,728.0 | 0 | 10,395 |
| `waf_enforce_13`（阻断全 13 类） | 16 | 6,400 | 359 | **17,811.1** | 856.7 | 219.0 | 3,276.0 | 5,879.0 | 0 | 10,232 |

![正常业务误报验证与四档并发性能对照](./security-evidence/screenshots/FP-001_PERF-001_E07_benign_and_perf_20261229.png)

数据解读：
1. **未启用零损耗**：微基准测得 `BenchmarkWAFDisabled` 仅 `1.76 ns/op`、`0 B/op`、`0 allocs/op`，对关闭 WAF 的部署场景几乎无开销。
2. **中位延迟可控**：即便开启全部 13 类检测器进入 `enforce` 模式，回环反代全链路 P50 延迟仅从 `130.0 µs` 增至 `219.0 µs`（增量 `+89 µs`），单机仍维持约 **1.78 万 QPS** 且错误率为 0%。
3. **口径说明**：本组基准包含完整回环反向代理转发（非纯静态直出）；此外 PR #21 中针对纯静态响应绑核（2 逻辑 CPU）的 5 轮交错复验表明，引入 UTF-8 日志脱敏与依赖升级后各档 QPS 相对基线波动在 `+0.3%` ~ `+1.7%` 区间，无显著性能回退。

### 13.2 并发安全（`-race`）与模糊测试（Fuzz）稳定性

- **并发竞态验证**：在 PR #18 与 PR #21 的最终验收中，`modules/appfirewall`、`modules/safe`、`config/...`、`runtime/...`、`tools/wafhealth`、`tests/packaging`、`tests/arch` 全部通过 `go test -race -count=1`，未检出任何 `DATA RACE`。其中 `TestWAFBuildRaceAndIdempotentShutdown` 专门验证了高并发请求与高频热重载/关闭交错执行时的引用计数安全性。
- **模糊测试验证**：`FuzzWAFLogPathInvariants` 在 PR #21 最终同步 `develop` 验收时执行 3 秒 **77,286 次**（前期专项压测执行 10 秒 **210,884 次**），持续随机注入非法 UTF-8、控制字符、行分隔符与超长查询串，**0 次违反不变量**。

---

## 14. 安全能力边界

为避免过度承诺并指导生产安全架构师正确选型，以下明确列出当前 Fast-Https 安全体系**不覆盖**的能力边界：

1. **网络层与传输层 DDoS（L3/L4）**：无法防御带宽耗尽型 UDP Flood、ICMP Flood、大规模分布式 SYN Flood 或反射放大攻击；生产环境必须在前端部署云清洗、BGP Anycast 或内核态 XDP/nftables 防护。
2. **WebSocket 升级完成后的消息帧**：WAF 仅检测 WebSocket 握手阶段的 HTTP Upgrade 请求，**不解析也不拦截**升级建立后的二进制/文本 WebSocket 数据帧。
3. **纯 TCP 代理流量（`proxy_tcp`）**：四层透明 TCP 转发不经过 HTTP 协议解析与 GuardianWAF，不受 L7 WAF 规则保护（仅受连接级 IP 黑名单与全局限流约束）。
4. **TLS 1.3 / 加密载荷内嵌私有协议与端到端业务鉴权**：WAF 无法代替业务逻辑的水平/垂直越权校验（IDOR/BOLA）、账户口令策略、MFA 或参数化数据库查询。
5. **非静态语义的二次/间接攻击**：例如通过公网域名 DNS Rebinding 触发的出站 SSRF、纯浏览器端 `#fragment` DOM-XSS、或加密压缩包内部恶意文件检测，均需配合上游业务与终端安全方案共同治理。
6. **生产级规则热订阅与集中式 SIEM**：当前为单机本地配置与本地 `safe.log` 文件架构，尚未内置跨节点分布式限流同步或自动化的云端威胁情报规则订阅。

---


## 16. 后续建设路线图

结合竞品调研（PR #59）与当前安全能力边界，按优先级 **P0 / P1 / P2 / P3** 规划后续演进项，确保在不破坏“单二进制、零外部依赖”定位的前提下持续提升实战防护力：

| 优先级 | 演进事项 | 未解决风险 | 技术方案 | 实施难度 | 预期收益 | 潜在风险 | 验收标准 | 前置依赖 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **P0** | CI 强制门禁集成 `wafverify` 与 `-race` | 后续代码迭代可能无意引入 WAF 回归或协议绕过 | 将 `go test ./tools/wafverify`、`modules/appfirewall`、`-race` 与 `govulncheck` 接入 `develop` 分支 GitHub Actions | 低 | 每次 PR 自动守卫 60 项安全基线与依赖漏洞 | CI 运行时长增加约 1–2 分钟 | `develop` 分支 PR 自动触发且 60/60 PASS | 修复仓库 `.github/workflows` 分支触发规则 |
| **P0** | `ldapi` 与 `smuggling` 独立实测用例补齐 | 当前 12 类攻击样本已覆盖 11 类核心检测器，`ldapi` 与 `smuggling` WAF 评分尚缺独立端到端样本 | 在 `tools/wafverify` 中新增 `WAF-013`（LDAPi）与 `WAF-014`（Smuggling WAF 侧辅助样本）并刷新证据库 | 低 | 13 类检测器 100% 端到端实测闭环 | 需确保走私样本在协议层与 WAF 层测试不互相遮蔽 | `summary.json` 覆盖全部 13 类检测器命中记录 | PR #60 `tools/wafverify` 框架 |
| **P1** | HTTP/1.1 协议解析器原生 Fuzzing | `runtime/request/parse.go` 目前仅依赖定向单测，缺少持续模糊测试覆盖畸形边界 | 为 `ParseRequest` 与 `NormalizePath` 编写 Go 原生 `Fuzz*` 用例，纳入每日夜间定时任务 | 中 | 提前发现协议解析 panic、死循环与走私边界 | 可能暴露历史边界缺陷需同步修复 | 连续 Fuzz 100 万次零 panic、零内存异常 | `runtime/request` 现有单测稳定 |
| **P1** | 桌面端与 CLI 支持 `exclusions` / `multipliers` 全量管理 | 当前桌面端仅暴露基础 3 字段，复杂误报调优仍需手改 JSON | 扩展 `config waf` 子命令与桌面端 WAF 表单，支持排除规则与倍率的可视化增删改与实时校验 | 中 | 大幅降低运维误报治理门槛，防止手工改错配置 | 需同步维护中英 i18n 与配置事务回滚 | CLI + GUI 增删 `exclusions` 通过 E2E 与 `i18n:check` | PR #58 排除路径规范化校验 |
| **P2** | 响应体敏感信息脱敏与自定义拦截页 | 当前阻断仅返回默认 403，且未检测上游异常泄露的堆栈/密钥 | 在 `modules/appfirewall` 增加可选响应头/响应体轻量化敏感模式扫描与可配置 403 模板（含 `request_id`） | 中 | 降低排障成本，防止后端调试堆栈外泄 | 缓冲响应体将增加内存与流式延迟（须默认关闭） | 大响应流式场景不 OOM，拦截页正确回显 `request_id` | `modules/proxy` 响应流钩子设计 |
| **P2** | Prometheus `/metrics` 导出与 OpenTelemetry 日志对接 | 当前仅提供 `/runtime` 本地回环 JSON 快照，不便接入企业监控栈 | 复用 `stats.go` 无高基数原子指标，提供只读 Prometheus 文本格式导出与结构化字段映射 | 中 | 快速融入 Grafana / Alertmanager 安全告警体系 | 需严控监听地址与鉴权，防止暴露内部拓扑 | 指标零高基数标签，压测下抓取耗时 `< 5 ms` | 团队运维监控接口规范对齐 |
| **P3** | 轻量语义规则扩展与可选外部规则热加载 | 固定内置规则难以应对业务私有 0-day 虚拟补丁需求 | 设计声明式轻量虚拟补丁（方法/路径/头/参数正则 + 动作），支持热重载且不引入 CGO | 高 | 具备 0-day 应急虚拟补丁能力，逼近专业轻量网关 | 恶意复杂正则可能引发 ReDoS（须强制使用 Go RE2 线性引擎） | 热加载 100 条自定义虚拟补丁延迟增量 `< 50 µs` | WAF 策略引擎抽象重构 |

---

## 17. 证据及参考资料索引

### 17.1 本项目可审计证据文件清单（基线 `f9fc088`）

所有实测数据、日志、截图及完整性校验摘要均已归档于 `docs/research/security-evidence/`，对应 `manifest.json`（SHA256 哈希可独立复核）：

| 文件路径（相对 `docs/research/`） | 用途说明 | SHA256 校验值（前 16 位） |
| --- | --- | --- |
| [`security-evidence/manifest.json`](./security-evidence/manifest.json) | 全证据库 16 个文件字节数与 SHA256 完整性清单 | — |
| [`security-evidence/results/summary.json`](./security-evidence/results/summary.json) | 60 项测试总览、WAF 最终快照与四档性能汇总 | `286709bf09b603ed` |
| [`security-evidence/results/matrix.csv`](./security-evidence/results/matrix.csv) | 60 项安全检查完整逐条结果表（CSV） | `f76d5276dd3f0b55` |
| [`security-evidence/results/matrix.json`](./security-evidence/results/matrix.json) | 60 项安全检查完整结果与日志摘录（JSON） | `ef7265384af6ba4f` |
| [`security-evidence/benchmarks/perf.csv`](./security-evidence/benchmarks/perf.csv) | 四档并发压测原始指标（CSV） | `442ab7b1f4683f20` |
| [`security-evidence/benchmarks/perf.json`](./security-evidence/benchmarks/perf.json) | 四档并发压测原始指标（JSON） | `fc8313ebb6117faa` |
| [`security-evidence/logs/safe.log`](./security-evidence/logs/safe.log) | 实测过程产生的真实脱敏安全日志（28 行 JSONL） | `632e0b6fe1e37bda` |
| [`security-evidence/logs/backend_received.jsonl`](./security-evidence/logs/backend_received.jsonl) | 模拟后端实际接收请求记录（34 行，0 条 `enforce` 攻击） | `f23a32fb2e1f2975` |
| [`security-evidence/environment/env.json`](./security-evidence/environment/env.json) | 运行环境、版本、CPU 与 WAF 配置快照 | `0593e591baa96059` |
| [`Fast-Https-竞品调研报告.md`](./Fast-Https-竞品调研报告.md) | 竞品调研与技术演进正式报告（整合归档） | — |
| [`Fast-Https-公开漏洞防护映射.csv`](./benchmark-data/Fast-Https-公开漏洞防护映射.csv) | 50 项公开安全公告防护覆盖映射表（PR #21） | — |

### 17.2 外部标准、规范与安全公告参考

1. **RFC 9112 — HTTP/1.1**：Message Syntax and Routing（§6.1 `Transfer-Encoding`、§6.3 Message Body Length），IETF，https://datatracker.ietf.org/doc/html/rfc9112
2. **RFC 9113 — HTTP/2**：Framing & Stream Management，IETF，https://datatracker.ietf.org/doc/html/rfc9113
3. **OWASP Top 10:2021**：A01 Broken Access Control、A03 Injection、A05 Security Misconfiguration、A10 Server-Side Request Forgery (SSRF)，https://owasp.org/Top10/
4. **Go Vulnerability Database — GO-2026-7051 / CVE-2026-97044**：`golang.org/x/net` 可达漏洞公告与修复版本说明，https://pkg.go.dev/vuln/GO-2026-7051
5. **GuardianWAF v0.7.0**：纯 Go 零依赖嵌入式 WAF 引擎（MIT License），https://github.com/guardianwaf/guardianwaf
6. **OWASP Core Rule Set (CRS) & SafeLine 架构参考**：用于威胁分类、异常评分模型与误报治理方法论对照，https://coreruleset.org/


---

## V8.0 增量更新：三类核心防护分层取证、服务级热重载与误报回归扩充（2026-12-30）

> **基线声明**：本节在 V7 既有报告基础上累计维护，对应 `ncepu-iDealStudio/Fast-Https` `develop` 最新提交 `78fe905ae0f3d3fedb5e8ab9c68acb397d9927e6`（GuardianWAF `v0.7.0`，Go `1.27.5`）。所有结论严格区分组件层、服务层、真实授权攻击案例层与独立 QA 签收层，不修改 `tools/loadlab/waf_coverage.py` 的统计保护（分母保持 13）。


### V8.2 首批三类核心防护原理、源码归属与分层判定

| 类别 | 风险来源与原理 | Fast-Https 源码位置 | 组件层（隔离检测器 + 对照） | 服务层（真实 H1/H2 + safe.log + 后端） | 攻击效果（授权真实案例） | 独立 QA 验收 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **SQL 注入** | [CWE-89](https://cwe.mitre.org/data/definitions/89.html)（MITRE，2026-12-30 获取）：外部输入拼接改变数据库查询语义 | `modules/appfirewall/waf.go`、`adapter.go`、`mapping.go` | **通过**：单开 `sqli` 命中 `detectors=[sqli]`，`score=55`，`blocked=true`；3 类正常对照（`O'Brien`、`D'Angelo`、SQL 教学文本）0 误报 | **通过**：`disabled`/`monitor`/`enforce` × `HTTP/1.1` & `HTTP/2.0` 全部吻合；`enforce` 返 403 且后端收达 0，`safe.log` 记 `waf_block` | **未测（缺件）**：缺当前 `78fe905` 独立授权真实渗透脱敏案例记录（建议由安全测试同学补交） | **待签收** |
| **跨站脚本** | [CWE-79](https://cwe.mitre.org/data/definitions/79.html)（MITRE，2026-12-30 获取）：不可信内容被浏览器当作可执行脚本 | `modules/appfirewall/waf.go`、`document.go`（PR #64） | **通过**：单开 `xss` 命中 `detectors=[xss]`，`score=95`；区分 `text/html` 阻断与 `text/plain` 合法 JSON 文档 `document_rechecked` 放行且正文 SHA-256 不变 | **通过**：H1/H2 下 `XSS-POS` 在 `enforce` 返 403（后端 0）；`XSS-DOC-RECHECK` 经 `document_rechecked` 放行 200（后端 1 且正文摘要一致） | **未测（缺件）**：缺当前 `78fe905` 独立授权真实渗透脱敏案例记录 | **待签收** |
| **命令注入** | [CWE-78](https://cwe.mitre.org/data/definitions/78.html)（MITRE，2026-12-30 获取）：外部输入改变操作系统命令执行语义 | `modules/appfirewall/waf.go`、`adapter.go`、`mapping.go` | **通过**：单开 `cmdi` 命中 `detectors=[cmdi]`，`score=75`（排除他规代触发）；软件安装说明与普通文件名 0 误报 | **通过**：H1/H2 三模式裁决、`safe.log` 归属 `cmdi` 与模拟后端收达记录 100% 一致 | **未测（缺件）**：缺当前 `78fe905` 独立授权真实渗透脱敏案例记录 | **待签收** |

> **13 类检测器总表增量说明**：分母保持 13 不变。13/13 类继续保持 `TestDetectorEvidenceContract` 良性配置契约通过；其中 **3/13 类（`sqli`、`xss`、`cmdi`）** 在 V8.0 新增同一版本 `78fe905` 上的**单检测器隔离命中 + H1/H2 服务级三模式裁决 + 正常业务对照**证据；其余 10 类（`nosqli`/`ssti`/`ldapi`/`lfi`/`xxe`/`ssrf`/`openredirect`/`smuggling`/`crlf`/`graphql`）的隔离回归留待 V8.1 复用本轮框架逐批补齐；全部 13 类在**独立授权真实攻击案例层**仍标注 `NOT TESTED`（保留 `tools/loadlab/waf_coverage.py` 原保护）。

### V8.3 真实服务级 WAF 跨模式热重载验证（P0-B，PR #87）

在独立临时工作目录启动真实 Linux `fast-https` 进程（含临时自签 TLS 证书、`listen: "<port> ssl h2"`、独立模拟后端与 `/runtime` 快照），执行两轮独立进程启动复跑（Round 1 `PID=462809`、Round 2 `PID=462907`，共 32 个服务级观测点，全部 PASS）：

| 阶段 | 写入配置 `waf.mode` | CLI `reload` 退出码 | 服务端直接 `SIGINT` | `/runtime` `config_generation` / `reload_failed_total` | 生效 `waf.mode` | H1 & H2 策略对照 | H1 & H2 正常业务 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **A 初始** | `monitor` | `0`（初始启动） | 未触发 | `gen=0 / fail=0` | `monitor` | 200，后端收达 1，`waf_monitor` | 200，后端收达 1，正文一致 |
| **B 合法更新** | `enforce` | `0` | 经 CLI 触发 | `gen=1 / fail=0` | `enforce` | **403，后端收达 0，`waf_block`** | 200，后端收达 1，正文一致 |
| **C 无效更新** | `bad-mode` | **非 0（CLI 预检拒绝）** | **已实测（服务端拒载，日志输出 `reload kept previous config`）** | **`gen=1 / fail=1`**（保留阶段 B） | **`enforce`**（保留 B） | **403，后端收达 0，`waf_block`** | 200，后端收达 1，正文一致 |
| **D 恢复** | `monitor`（与 A 字节一致） | `0` | 经 CLI 触发 | `gen=2 / fail=1` | `monitor` | 200，后端收达 1，`waf_monitor` | 200，后端收达 1，正文一致 |

### V8.4 扩充合法业务误报回归结果（PR #88）

- 在全部 13 类检测器开启下，合法业务回归语料由 9 类扩充至 **18 类**（覆盖中文 JSON、表单、富文本、Markdown、URL 中文查询、Multipart 上传、Webhook、WebSocket 握手、带撇号姓名 `O'Brien`/`D'Angelo`/`O'Connor`、SQL 教学文本、Go 安装说明、常规文件名、带会话 Cookie 的 API、嵌套中文订单 JSON、日期范围查询与合法 GraphQL 查询）。
- 实测结果：单模式 35 个 H1/H2 组合 × 3 模式 = **105/105 PASS**，误报数 **0/35**（样本误报率 `0.0%`，仅代表该 18 类受控语料，不外推全网业务），正文篡改数为 0。


---

## V9.0 增量更新：两项批准功能落地与全部 13 类检测器隔离回归（2026-12-31）

> **基线声明**：本节在 V7/V8.0 累计报告基础上增量维护，对应 `ncepu-iDealStudio/Fast-Https` `develop` Commit `06ce3f1b94b6e1f71cd24eebb954edb74c4d262d`。本轮所有新提交、PR、作者自审与合并记录均严格执行简体中文规范。

### V9.1 统一安全防护案例记录（`SEC-CASE-20261231-01` ~ `03`）

#### 【案例编号】`SEC-CASE-20261231-01`：运行时生效配置摘要（`server.config_sha256`）
- **1. 风险名称**：热重载失败后磁盘配置与内存生效安全策略不一致引发的“误以为防护已开启”运维风险。
- **2. 技术来源**：Caddy Admin API 官方文档（https://caddyserver.com/docs/api ，2026-12-31 查阅）；NGINX Control 官方文档（https://nginx.org/en/docs/control.html ，2026-12-31 查阅）；V8.0 同机实机对照记录。
- **3. 风险原理**：当运维人员将磁盘配置改为 `enforce` 或引入语法错误导致重载失败时，服务继续保留旧策略，若缺乏内存生效配置指纹，易误判防护状态；同时配置指纹绝不能暴露密码、私钥或 Token。
- **4. Fast-Https 原有防护情况**：原有 `/runtime`（`runtime/metrics/snapshot.go`）仅提供 `config_generation` 与 `waf.mode`，缺少全局脱敏配置摘要。
- **5. 防护升级**：新增 `config/internal/model/digest.go`（脱敏规范化计算，排除 Basic Auth 口令、ACME EAB 密钥、证书私钥路径及敏感代理头），在 `runtime/metrics` 暴露只读 `server.config_sha256`，仅在 `ServerInit` 与 `reload` 成功时更新（`7,912 ns/op`），重载失败保留旧摘要。
- **6. 实测证据**：单元测试（含敏感泄露检测与并发读写）、`TestWAFServiceCrossModeReloadE2E` 两轮真实进程四阶段验证（`A: b3e4a011… → B: c8db7df2… → C失败保留: c8db7df2… → D恢复: b3e4a011…`），原始日志位于 `实测证据/V9.0/p0-01-config-sha256/`。
- **7. GitHub 工作留痕**：PR [#91](https://github.com/ncepu-iDealStudio/Fast-Https/pull/91)（`85767b3` → 合并 `2bf2291`）、PR [#92](https://github.com/ncepu-iDealStudio/Fast-Https/pull/92)（`8c047ce` → 合并 `3c5f091`），合并后 `-race` 与 E2E 复测全过。
- **8. 最终结论**：**已验证（开发自测与真实进程 E2E 通过，待独立 QA 签收）**。

#### 【案例编号】`SEC-CASE-20261231-02`：可选请求追踪与安全事件关联（`security.request_id_header`）
- **1. 风险名称**：拒绝响应（403/405/429）缺少可关联单号导致的误报复核困难与日志归因盲区。
- **2. 技术来源**：雷池 SafeLine 官方仓库（https://github.com/chaitin/SafeLine ，2026-12-31 查阅）；Fast-Https `tools/wafhealth` 既有离线分析能力（PR #67）。
- **3. 风险原理**：若直接信任客户端传入的 `X-Request-ID`，攻击者可伪造或注入日志；若缓存响应未覆盖 `X-Request-ID`，会向后续用户泄露他人追踪标识。
- **4. Fast-Https 原有防护情况**：`safe.log` 已有 GuardianWAF 内部 `request_id`，但 HTTP 响应头未回传，且 `modules/safe` 路由限流与 `access.log` 未共享同一请求 ID。
- **5. 防护升级**：新增 `security.request_id_header`（默认 `false`）；在 `core/event.go` 由 `crypto/rand` 生成 UUID v4；在 `EventHandler` 入口为每条 H1/H2 请求重置并生成；在 H1/H2 响应出口通过 `response.ReplaceHeaderFold` 大小写无关覆盖写出 `X-Request-ID`；同步贯通 `modules/appfirewall/waf.go`、`modules/safe/safe.go` 与 `runtime/dynlog/dynlog.go`；明确建连前黑名单/限流与解析阶段 413/431 无法生成 ID 的边界。
- **6. 实测证据**：`TestRequestIDCorrelationAcrossH1H2AndModes`（`-race` PASS，覆盖开关关闭兼容、H1/H2、防客户端伪造、覆盖上游旧头、405、内部改写、WAF `enforce`/`monitor` 与 16 并发唯一性），及 `tools/wafhealth --request-id fd260fad-779a-46fd-a5ef-f9896f10c2da` 一键定位实测，原始日志位于 `实测证据/V9.0/p0-02-request-id/`。
- **7. GitHub 工作留痕**：PR [#93](https://github.com/ncepu-iDealStudio/Fast-Https/pull/93)（`d72b1c8` → 合并 `d4b0dc3`）、PR [#95](https://github.com/ncepu-iDealStudio/Fast-Https/pull/95)（`dce800f` → 合并 `06ce3f1`）。
- **8. 最终结论**：**已验证（开发自测与多协议 `-race` 集成通过，待独立 QA 签收）**。

#### 【案例编号】`SEC-CASE-20261231-03`：其余 10 类 WAF 检测器单检测器隔离回归（补齐全部 13/13 类）
- **1. 风险名称**：NoSQL 注入、模板注入、LDAP 注入、本地文件包含、XXE、SSRF、开放重定向、HTTP 请求走私、CRLF 注入与 GraphQL 资源滥用。
- **2. 技术来源**：MITRE CWE（CWE-943/1336/90/22/611/918/601/444/113/400，2026-12-31 查阅）；GuardianWAF `v0.7.0` 官方实现（`github.com/guardianwaf/guardianwaf`）。
- **3. 风险原理与职责边界**：上述 10 类属于应用层输入/协议边界风险；WAF 承担入口特征评分与阻断，业务后端仍需承担参数化查询、XML 禁用外部实体、出站白名单与 GraphQL 深度限制等纵深防御责任。
- **4. 原有情况与本轮升级**：原有 `TestDetectorEvidenceContract` 仅覆盖良性配置契约；本轮新增 `modules/appfirewall/extended_detectors_regression_test.go`（PR #94），对全部 10 类执行单检测器隔离验证、三模式 × H1/H2 一致性与 10 类正常业务零误报验证。
- **5. 实测结果汇总（组件层隔离得分，全部 0 误报、0 正文篡改）**：
  - `nosqli`(70) · `ssti`(115) · `ldapi`(130) · `lfi`(155) · `xxe`(270) · `ssrf`(160) · `openredirect`(120) · `smuggling`(100) · `crlf`(75) · `graphql`(60)。
  - 结合 V8.0 `sqli`(55) · `xss`(95) · `cmdi`(75)，**13/13 类检测器均具备同一版本单检测器隔离回归与正常业务对照**；全部 13 类的**独立授权真实渗透案例层**与**独立 QA 签收层**仍如实保留未验收/待签收状态，不修改 `tools/loadlab/waf_coverage.py` 保护。
- **6. GitHub 工作留痕**：PR [#94](https://github.com/ncepu-iDealStudio/Fast-Https/pull/94)（`cdf58f0` → 合并 `e87f333`），合并后 `go test -race ./modules/appfirewall/...` 全绿（1.688s）。
- **7. 最终结论**：**组件层已验证（13/13）；服务层首批 3 类已验证；独立授权攻击案例与独立 QA 签收待补齐**。


---

## 附录：测试人员验收说明（原测试交接手册整合）

> 原独立《测试交接与攻击验证手册》的全部有效验收步骤、日志核对方式、截图要求与独立 QA 签收模板已整合至此节，不再单独维护第三份报告。

### 1. 测试环境要求与配置准备

- **运行环境**：Linux / Windows 本地隔离回环环境（`127.0.0.1`），Go `1.27.5`（与 `go.mod` 一致），切勿对生产环境或未授权外部目标执行测试。
- **端口要求**：执行服务级热重载 E2E 时需确保 `127.0.0.1:9088`（`/runtime` 快照端口）空闲；测试均在独立 `t.TempDir()` 运行，不修改仓库 `config/fast-https.json`。
- **防护与追踪配置示例**：
```json
{
  "security": {
    "request_id_header": true
  },
  "waf": {
    "mode": "enforce",
    "detectors": ["sqli", "xss", "cmdi"],
    "block_threshold": 50,
    "log_threshold": 25
  }
}
```

### 2. 一键验收命令

```bash
# 1. 验证 P0-01 脱敏配置摘要（单元测试 + 敏感泄露检查 + 并发 + 性能基准）
go test -race -v ./config/internal/model -run "TestEffectiveConfigSHA256|TestCanonicalRedactedConfig"
go test -bench=BenchmarkEffectiveConfigSHA256 -benchmem ./config/internal/model
go test -race -v ./runtime/metrics -run TestSnapshotIncludesConfigSHA256AndRetainsOnFailure

# 2. 验证真实 Linux 服务级 WAF 四阶段跨模式热重载 + 配置摘要一致性（两轮独立启动，32 观测点）
FASTHTTPS_E2E_WAF_RELOAD=1 \
FASTHTTPS_WAF_RELOAD_EVIDENCE_DIR=/tmp/fasthttps-reload-evidence \
go test -timeout 60s -v -count=1 ./tests/client_test -run TestWAFServiceCrossModeReloadE2E

# 3. 验证 P0-02 可选 X-Request-ID 回传、防伪造/防缓存泄露及 safe.log/access.log 关联
go test -race -v ./modules/appfirewall -run TestRequestIDCorrelationAcrossH1H2AndModes

# 4. 验证全部 13 类检测器单检测器隔离回归与 18 类合法业务零误报
go test -race -v ./modules/appfirewall -run "TestCoreDetectors|TestRemainingTenDetectorsRegression|TestWAFBenignCorpus"

# 5. 使用 tools/wafhealth 按 X-Request-ID 离线定位安全裁决
go run ./tools/wafhealth --request-id "<X-Request-ID>" < /tmp/fasthttps-reload-evidence/round_1/safe.log.jsonl

# 6. 验证安全日志限频每窗口单次清理微基准（LOG-003）
go test -run '^$' -bench '^BenchmarkWAFLogBookkeeping$' -benchmem ./modules/appfirewall
```

![LOG-003 实际测试输出、计时与结构化日志记录](./benchmark-data/waf-log-window-20261229.png)

### 3. 预期裁决、日志核对与截图提交要求

- **三模式预期裁决**：
  - `disabled`：不检测，请求到达模拟后端且正文 SHA-256 一致；
  - `monitor`：`safe.log` 记录 `event_type="waf_monitor"`、`blocked=false`，请求仍转发至后端；
  - `enforce`：命中阈值返回 `403`，`safe.log` 记录 `event_type="waf_block"`、`blocked=true`、`detectors` 与 `request_id`，模拟后端收达为 `0`（须附同时间窗前后正常请求到达证明，排除后端不可用）。
- **四阶段热重载核对**：`A_monitor (gen=0)` → `B_enforce (gen=1, config_sha256 变化)` → `C_invalid (CLI 退出码非 0 且直接 SIGINT 后 reload_failed_total 递增、gen 与 config_sha256 保持 B)` → `D_restore (gen=2, config_sha256 还原为 A)`。
- **独立 QA 截图命名规范**：`测试编号_证据编号_测试模式_YYYYMMDD.png`（需覆盖测试环境与版本、配置、客户端响应、安全日志、后端未收达证明及正常业务放行证明；失败用例须如实提交失败截图）。

### 4. 独立测试人员验收签收表

| 验收编号 | 验收项目 | 开发自测状态 | 独立 QA 结论 | 独立 QA 签字 / 日期 | 缺件或失败说明 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| QA-01 | 首批 3 类（SQLi / XSS / CMDi）组件与 H1/H2 服务级回归 | 已通过 | `PASS / FAIL / 未测` | `__________` | 独立授权真实渗透案例待补 |
| QA-02 | 其余 10 类检测器单检测器隔离与零误报回归 | 已通过 | `PASS / FAIL / 未测` | `__________` | 真实渗透与服务级扩展待补 |
| QA-03 | 服务级四阶段跨模式热重载 + `server.config_sha256` 一致性（2 轮） | 已通过 | `PASS / FAIL / 未测` | `__________` | 需附四阶段原始截图 |
| QA-04 | `security.request_id_header` 防伪造、多协议与 `wafhealth` 联用 | 已通过 | `PASS / FAIL / 未测` | `__________` | 核对 403 响应头与 `safe.log` 一致 |
| QA-05 | 18 类合法业务误报回归（105 子测试） | 已通过（0 误报） | `PASS / FAIL / 未测` | `__________` | — |

### 5. 历史基准与漏洞映射附件索引

- 50 项公开安全公告防护映射：[`benchmark-data/Fast-Https-公开漏洞防护映射.csv`](./benchmark-data/Fast-Https-公开漏洞防护映射.csv)
- 端到端 / 微基准 / 进程资源逐轮测量：[`Fast-Https-端到端-逐轮测量.csv`](./benchmark-data/Fast-Https-端到端-逐轮测量.csv)、[`Fast-Https-微基准-逐轮测量.csv`](./benchmark-data/Fast-Https-微基准-逐轮测量.csv)、[`Fast-Https-进程资源-逐轮测量.csv`](./benchmark-data/Fast-Https-进程资源-逐轮测量.csv)
- 安全日志限频微基准逐轮数据：[`benchmark-data/waf-log-window-20261229.csv`](./benchmark-data/waf-log-window-20261229.csv)
- 隔离实测原始证据库与 SHA-256 清单：[`security-evidence/README.md`](./security-evidence/README.md)


---

## V10.0 全量源码审计、缺陷修复与阶段完成度评估（2026-12-31）

> **审计基线**：`ncepu-iDealStudio/Fast-Https` `develop` Commit `fa71a8d5f1118c0c466b552787752db272ed09a8`。

### 一、全量源码审计发现与已修复缺陷（PR #99）

1. **缺陷 1（已修复）— HTTP/1.1 静态资源直写路径漏写 `X-Request-ID`**：
   - **根因**：`modules/static/static.go`（200/206 流式直写与 304/416 无正文直写）绕过了 `core.Event.ResponseBytes()`，仅补写安全响应头而遗漏 `X-Request-ID`，导致开启 `security.request_id_header: true` 后静态响应与反向代理/HTTP/2 行为不一致。
   - **修复与验证**：抽取 `applyStaticResponseHeaders(ev)` 统一补齐安全头与 `X-Request-ID`（开启时经 `ReplaceHeaderFold` 覆盖），新增 `modules/static/request_id_test.go` 锁定 200/304 开启与关闭兼容（`-race` PASS）。
2. **缺陷 2（已修复）— `ssl h2` 监听端口回落 HTTP/1.1 时安全日志协议字段失真**：
   - **根因**：`runtime/events/events_h2.go` 中 `fillRequest` 硬编码 `req.Protocol = "HTTP/2"`，导致 ALPN 回落至 HTTP/1.1 的 TLS 请求在 `safe.log` 中被误记为 `"proto":"HTTP/2"`。
   - **修复与验证**：保持 `ev.RR.Req.H2` 写出通道语义不变，在 `fillRequest` 中按 `r.ProtoMajor`/`r.ProtoMinor` 如实填充 `req.Protocol`，`modules/appfirewall/adapter.go` 优先按 `req.Protocol` 判定；`TestRequestIDCorrelationAcrossH1H2AndModes` 已锁定 H1 记 `"HTTP/1.1"`、H2 记 `"HTTP/2"`（PR #99，`81f1a55` → 合并 `8ad0b01`）。

### 二、五层安全验收进度更新（PR #100 补齐后）

本轮新增 `TestRemainingDetectorsServiceH1H2Regression`（PR #100，`04b2b49` → 合并 `fa71a8d`），完成其余 9 类检测器 × 3 模式 × H1/H2 共 **108 个服务级观测点 + 36 条 `safe.log` 按 `X-Request-ID` 交叉核对**，并以原始 TCP 报文验证 `smuggling`（TE+CL 冲突）在 HTTP/1.1 协议解析层返回 `400` 拒绝（严格区分协议层 400 与 WAF 403）。

| 验收层级 | 覆盖度（分母 13） | 当前事实状态 |
| :--- | :---: | :--- |
| 1. 源码与配置能力确认 | **13 / 13** | 全部通过 `TestDetectorEvidenceContract` 与配置校验 |
| 2. 单检测器组件回归 | **13 / 13** | 全部具备单检测器隔离命中与正常业务 0 误报回归（PR #85、#94） |
| 3. 真实服务级防御性回归 | **13 / 13** | 12 类经真实 TLS H1/H2 + 模拟后端 + `safe.log` + `X-Request-ID` 验证；`smuggling` 经原始 TCP 验证 HTTP/1.1 解析层 400 阻断（PR #85、#100） |
| 4. 授权真实攻击案例证据 | **0 / 13** | **未验收**：缺当前版本独立授权真实渗透脱敏记录（保留 `waf_coverage.py` 保护） |
| 5. 独立测试人员验收 | **0 / 13** | **待签收**：尚未收回独立 QA 复测结果与原始截图 |

### 三、微基准复验（同机 3 轮，2026-12-31，Go 1.27.5）

- `BenchmarkWAFLogBookkeeping/single`：`48.27 ~ 50.31 ns/op`，`0 B/op`，`0 allocs/op`
- `BenchmarkWAFLogBookkeeping/full`：`55.35 ~ 58.05 ns/op`，`0 B/op`，`0 allocs/op`（仅度量限频记账微基准，不外推为整站吞吐提升）
- `BenchmarkEffectiveConfigSHA256`：`5,998 ~ 6,227 ns/op`，`3453 B/op`，`22 allocs/op`（仅启动与重载成功时调用，请求热路径 0 开销）

### 四、安全防护完成度客观评估（百分制：**72 / 100**）

| 评估维度 | 满分 | 实得分 | 扣分原因与源码/证据依据 | 下一步改进方法 |
| :--- | :---: | :---: | :--- | :--- |
| 安全架构与检测边界 | 15 | **14** | 扣 1 分：全链路安全边界清晰且已修复静态直写与 H2 协议日志缺陷（PR #99），但 `security.request_id_header` 尚未接入 CLI/桌面端配置入口 | 同步在 `cmd/` 与 `desktop/` 补齐 `request_id_header` 配置入口 |
| 风险研究与来源质量 | 15 | **13** | 扣 2 分：已覆盖 13 类 CWE/RFC/PortSwigger 链接与 50 项漏洞映射 CSV，但近期 HackerOne Hacktivity 与 GitHub Advisories 具体案例深度拆解偏少 | 持续跟踪并补充近期 Web 服务器/代理高危公开案例分析 |
| 防护机制与缺陷治理 | 20 | **17** | 扣 3 分：核心缺陷治理扎实，但底层检测依赖 GuardianWAF `v0.7.0`（社区 43 Stars 较小），缺少自定义规则 DSL 扩展能力 | 持续评估上游更新与本地规则扩展可行性 |
| 服务级验证及授权真实攻击证据 | 30 | **13** | **扣 17 分**：虽已完成 13/13 类服务级防御性回归与真实进程热重载 E2E，但 **0/13 类具备授权真实渗透拦截记录、0/13 类完成独立 QA 签收**，按验收标准严格扣分 | 协同独立安全测试人员在授权隔离环境执行真实渗透并归档签收证据 |
| 误报、性能与稳定性 | 10 | **8** | 扣 2 分：18 类正常业务（105 子测试）0 误报，微基准稳定，但缺少长稳压测（数小时持续混合流量 + 高频热重载内存曲线） | 补充长稳压测与独立 server RSS 监控曲线 |
| 文档及测试交接质量 | 10 | **7** | 扣 3 分：已整合为唯一安全报告并内嵌一键验收命令与 QA 签收表，但尚未回收实际 QA 签收记录与原始终端截屏 | 推动 QA 团队按附录执行验收并回传真实终端/浏览器截图 |
| **合计** | **100** | **72** | — | — |
