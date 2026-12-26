# Fast-Https 竞品调研与技术演进报告

**作者**：马曦晨　　**文档版本**：2.0　　**更新日期**：2026-12-26

**第二阶段 Git 基线**：develop / 9d5778b222fb7397ecfc79a42e8cd5bc18b0be2b　　**当前评审**：[草稿 PR #21](https://github.com/ncepu-iDealStudio/Fast-Https/pull/21)

**阅读口径**：2026-12-24 母版章节保留当时审计、选型及测试记录，按历史证据阅读，不代表当前仍有该缺陷。第二阶段结果和验收边界见第 16.6–16.7 节。

- **文档状态**：第一阶段原稿；第 16 章当次成果已回填（后续证据见 16.6–16.7）
- **调研负责人**：马曦晨（竞品调研与安全演进）
- **调研日期**：2026-12-24
- **仓库基线**：`origin/develop`（`a0183b9`），当前分支 `feat/maxichen-waf-security-hardening`，产品版本 `1.7.1`，Go 工具链 `go 1.27.0` / `toolchain go1.27.1`
- **适用范围**：Fast-Https Web 服务器、反向代理、内置安全防护与 WAF 演进决策

---

## 1. 摘要

Fast-Https 是一款基于 Go 编写的轻量级单二进制 Web 服务器与反向代理，核心定位为「一份 JSONC 配置 + 自动 HTTPS + 基础安全防护 + 跨平台（含 Windows 桌面端）」，面向单机静态站点、内网管理后台与中小规模 HTTP/WebSocket/TCP 反向代理场景。根据 2026-12-19 组会纪要要求，本报告以 **Nginx**、**Caddy** 为 Web 服务器参考，以 **雷池 SafeLine** 为安全防护参考，并结合 **GuardianWAF** 及 **ModSecurity v3 / OWASP CRS v4 / Coraza / OpenResty / Traefik / HAProxy** 展开横向对比与技术剖析，所有关于 Fast-Https 现状的判断均以当前仓库源码为准。

核心结论如下：

1. **产品定位清晰，不应盲目向重型网关膨胀**：Nginx 的多进程 worker、复杂配置表达式语言与 FastCGI/gRPC 生态，以及雷池 SafeLine 的多容器微服务与前端代码动态混淆，均超出了 Fast-Https「轻量单二进制」的定位边界。Fast-Https 应坚持单二进制、低运维门槛与三端一致（CLI / 桌面端 GUI / 配置文档）的差异化优势。
2. **本轮源码审计暴露出关键安全与可用性隐患，必须优先止血**：
   - `modules/appfirewall` 接入 `guardianwaf v0.6.0` 存在多处结构性缺陷：上游 `Engine.Check` 不读取 `cfg.Mode` 导致 `waf.mode: monitor` 实际仍会阻断（且单测 `TestWAFMonitorDoesNotBlock` 断言写反固化了该缺陷）；上游 `v0.6.0` 实际内置并默认启用 11 个检测器，而 `mapping.go` 仅识别前 6 个，其余 5 个处于不可配置且未入文档的隐式启用状态；以空 `guardianwaf.Config{}` 初始化会默认打开上游 IPACL（含 AutoBan 1h）、RateLimit（1000 次/分 burst 50）、Sanitizer 与 Response 层，与 `modules/safe` 重复且对用户不可见；location 级策略存在事后过滤串扰；热重载存在关闭旧引擎与在途请求的并发竞态风险。
   - `modules/safe` 存在连接级黑名单/限流在 HTTP/1.1 keep-alive 与 HTTP/2 后续请求上不复检（S-12b）、location 计数限流容量满时静默放行（S-12a）、令牌桶每次 `allow` 全量扫描 map、以及安全层未接入 `proxy.trusted_proxies` 真实客户端 IP 等问题。
   - `runtime/request` 与 `runtime/events` 仍存在多行 `Transfer-Encoding` 合并、前导 CRLF 偏移同步、无 `Content-Length` 非安全方法 pipelining 走私等 HTTP 协议安全遗留项（对照 RFC 9112）。
3. **技术选型与演进策略**：初审时建议**保留 GuardianWAF 集成**（实现阶段升至 v0.7.0）（零传递依赖、分词评分优于手写正则，且已通过 `modules/appfirewall` 隔离），通过显式关闭上游重复层、实现 per-policy 策略隔离、在应用层接管 `monitor` 模式、暴露阈值/灵敏度/排除规则与 WAF 统计指标来消除缺陷；中期补齐真实 IP 贯穿、CIDR/Radix 黑名单、代理拨号超时与多上游故障转移（按需），并保留以 **Coraza WAF + OWASP CRS v4** 作为长期备选替换引擎的逃生舱。

---

## 2. 研究背景和目标

### 2.1 研究背景

2026-12-19 项目组会纪要对 Fast-Https 下一阶段的产品演进与安全加固提出明确调研要求：

- **Web 服务器参考基准**：以 **Nginx**（传统高性能 Web 服务器与反向代理事实标准）和 **Caddy**（现代 Go 单二进制自动 HTTPS 服务器）作为核心对照。
- **安全防护参考基准**：以 **雷池 SafeLine**（长亭科技推出的语义分析驱动自托管 WAF 与反向代理）作为核心对照，并结合当前已引入的 **GuardianWAF** 及主流开源 WAF 生态进行评估。
- **核心回答三问**：针对竞品的每一项核心能力，明确说明**「对方解决了什么问题」**、**「Fast-Https 目前是否支持（附源码证据）」**以及**「是否值得在 Fast-Https 中实现及优先级」**。

Fast-Https 已在前期完成核心架构收敛（`infra` / `config` / `core` / `runtime` / `modules` / `management` 分层与依赖守卫）、HTTP/2（`golang.org/x/net/http2`）、ACME 自动签发（`certmagic` + `acmez/v3`）、GuardianWAF 初版接入以及全量安全漏洞第一轮修复（提交 `1635e72` 与 `ce14248`）。但随着功能进入深水区，仓库文档与代码实现之间出现部分漂移，且 WAF 与限流模块在深入源码审计中暴露出若干高危实现缺陷，亟需系统性的竞品对标与演进规划。

### 2.2 研究目标

1. 建立基于源码实证的 Fast-Https 能力基线，消除文档过时导致的认知偏差。
2. 深度拆解 Nginx、Caddy、雷池 SafeLine、GuardianWAF 的架构与安全设计，并补充 ModSecurity v3、OWASP CRS v4、Coraza、OpenResty、Traefik、HAProxy 的生态参照。
3. 系统识别 Fast-Https 在基础服务器能力与安全防护上的核心缺口，论证 WAF 技术选型与重构方案。
4. 形成可落地的加权优先级矩阵与分阶段演进路线图，直接指导本轮安全加固与后续迭代。

---

## 3. 研究方法及信息来源

### 3.1 研究方法

1. **源码优先审计（Code as Source of Truth）**：通读 `AGENT.md`、`README.md`、`docs/architecture-map.md`、`docs/product-design-latest.md`、`docs/nginx-core-gap.md`、`docs/feature/13-safe.md`、`docs/feature/15-appfirewall.md`、`docs/develop/archive/guardianwaf-adoption.md`、`docs/develop/plans/security-and-bugfix-followup.md`，并逐一核对 `modules/appfirewall/`、`modules/safe/`、`runtime/events/`、`runtime/request/`、`modules/proxy/`、`modules/static/`、`modules/certmanager/`、`cmd/internal/servicecmd/handlers.go` 等核心源码。凡文档与代码不一致处，一律以代码为准并显式指出。
2. **公开权威资料核验**：通过网络检索核对 Nginx、F5、Caddy、长亭雷池 SafeLine、GuardianWAF、OWASP（Coraza / CRS / ModSecurity / Top 10）、OpenResty、Traefik、HAProxy 官方文档与开源仓库，以及 IETF RFC 9110 / RFC 9112 / RFC 9113 规范。
3. **定位约束下的决策评估**：不以「功能越多越好」为标准，而是结合 Fast-Https 的单二进制轻量定位、Go 协程并发模型、零/少依赖原则及三端一致约束（CLI + 桌面端 + 文档），采用 5 维加权评分模型输出客观优先级。

### 3.2 信息来源与核实原则

- **调研日期统一标注为 `2026-12-24`**。
- 严格禁止伪造引用链接、GitHub Star 数或未经实测的性能基准数据；对于未在官方公开文档中确认的具体数字（如闭源企业版内部算法细节、未做同环境基准测试的吞吐对比），均以「公开资料未披露」或「需同环境压测验证」如实标明。
- 第 17 章提供完整编号参考文献与源码证据索引。

---

## 4. Fast-Https 当前架构及产品定位

### 4.1 产品定位与工程特征

- **核心定位**：Go 语言编写的单二进制 Web 服务器与反向代理，内置 HTTP/1.1 自研解析器、`golang.org/x/net/http2` HTTP/2 协议栈、标准库 TLS、ACME 自动证书管理与基础应用层安全防护。
- **配置与交互**：使用允许注释和尾随逗号的 JSONC 主配置（`config/fast-https.json`）加 `config/conf.d/*.json` 站点拆分；同时提供 CLI（`cobra`）、Wails v3 桌面管理端（`desktop/`，独立 Go module，通过 `fast-https <cmd> --json` 驱动）与独立只读监控进程（`monitor/`，轮询本机 `127.0.0.1:9088` 的 `GET /runtime`）。
- **多形态交付**：同一源码支持源码直跑、tar.gz/zip 归档、Docker（Alpine）、Windows NSIS 安装包、Linux deb/rpm/apk（已加入 openEuler 社区 `src-openeuler/fast-https`），目录布局由编译期 `-tags=rpm` 决定。
- **分层约束**：由 `tests/arch/layering_test.go` 强制守卫单向依赖：`infra/*` ← `config` ← `core` ← `runtime/*`（不依赖 `modules`）与 `modules/*`（不依赖 `runtime/{server,events,filters,metrics}`），由组合根 `cmd/` 在 `cmd/internal/servicecmd/handlers.go` 的 `RegisterHandlers()` 与 `RegisterServices()` 统一装配。

### 4.2 源码核实与既有文档差异说明

对比 `docs/product-design-latest.md` 与当前仓库源码，发现以下文档滞后于源码实现之处（本报告后续章节均以源码为准）：

| 能力项 | `docs/product-design-latest.md` 记载 | 源码实证现状 |
| --- | --- | --- |
| 运行状态与指标出口 | 称「没有连接数、4xx/5xx 的对外接口」 | **已实现**：`runtime/metrics` 采集请求/状态码/耗时，`cmd/` 暴露本机 `127.0.0.1:9088` `GET /runtime`，`cmd/internal/servicecmd/handlers.go:60` 注册了 `upstream` 指标段，且 `management/rtclient` 与 `monitor` 消费该接口。 |
| 上游 HTTPS 证书校验 | 称「HTTPS 上游不校验对端证书」 | **已修复（提交 `ce14248`）**：`modules/proxy/tls.go:54-69`（`buildUpstreamTLSConfig`）默认严格校验证书链、SNI 与主机名，支持自定义 CA（带 mtime/size 缓存），仅显式配置 `insecure_skip_verify` 时跳过。 |
| 可信代理与真实客户端 IP | 称「尚无可信代理与真实 IP 还原能力」 | **部分实现**：`config` 与 `runtime/listener/listener.go:80,389` 已实现 `proxy.trusted_proxies` 与 `forwarded_for.max_hops`（用于反向代理转发链校验）；但 `modules/safe/safe.go:69-78`（`RemoteIP`）与 `modules/appfirewall/waf.go:152-161`（`remoteIP`）仍直接读取 `ev.Conn.RemoteAddr()`，**安全层尚未使用可信代理还原后的真实 IP**。 |
| 静态文件与代理压缩 | `docs/nginx-core-gap.md` 早期写 brotli 未使用 | **已实现**：`README.md` 与 `modules/static/compression.go`、`modules/proxy/compress.go` 已支持按 `Accept-Encoding` 协商 `br` 与 `gzip`。 |

### 4.3 请求处理链路（区分 HTTP/1.1 与 HTTP/2）

依据 `runtime/events/events.go`、`runtime/events/events_h2.go` 与 `cmd/internal/servicecmd/handlers.go`，当前完整请求处理链路如下：

```diagram
第二阶段 HTTP 主路径（不含提前应答）
客户端 TCP / TLS
H1 自研解析 / H2 协议库
头体预算与请求适配
Host / Location / 访问控制与认证
WAF 决策与脱敏统计
静态 / 代理 / 重写
```

从链路图可以直观看出两个关键结构事实：

1. **HTTP/1.1 与 HTTP/2 在 `EventHandler` 处完全汇合**：`H2HandleEvent` 通过 `fillRequest` 将 `*http.Request` 转为相同的 `core.Event`，从而复用了 ACME、Host 校验、路由、location 限流、方法检查、Basic 认证、WAF 与业务 Handler。
2. **连接检查与复用复查是两层**：早期基线只在建连时检查，PR #18 已让 keep-alive 和 H2 后续请求/流复查；图为当前主路径，不含 ACME、非 HTTP 转发或早期拒绝分支。

---

## 5. Nginx 深度分析

### 5.1 产品定位与版本体系

Nginx 是全球部署最广泛的事件驱动型 Web 服务器、反向代理与负载均衡器，采用 C 语言编写，分为两大产品线 [1][2]：

- **NGINX 开源版（NGINX Open Source）**：采用双轨发布——**Stable 分支**（偶次版本号，当前稳定分支为 `1.30.x`）与 **Mainline 分支**（奇次版本号，当前主线分支为 `1.31.x`）[1]。覆盖静态文件服务、HTTP/HTTPS 反向代理、基础负载均衡（轮询/IP Hash/最少连接）、HTTP 缓存、基础限流（`limit_req`/`limit_conn`）、HTTP/2 与 HTTP/3（QUIC）、TCP/UDP `stream` 代理以及 `stub_status` 基础计数 [1]。
- **NGINX Plus（商业版）**：提供企业级 SLA 支持，发布模型分为长期支持版（LTS，如 `PLS.37.x`，提供长达 3 年安全补丁）与持续发布版（CR）[2]。在开源版基础上增加了**动态配置 REST API（无需 reload 增删上游）**、**主动健康检查**、**高级会话保持（Cookie/Learn 模式）**、**原生 JWT 校验**、**实时 JSON 监控指标 API** 以及多租户带宽/会话限流 [2]。

### 5.2 Nginx 解决的核心问题

1. **极致高并发与稳定性**：Master-Worker 多进程 + 非阻塞事件循环（epoll/kqueue）+ 共享内存（Shared Memory Zone），在百万级并发连接下具备极低内存占用与稳定尾延迟。
2. **企业级流量治理与协议桥接**：完善的 `upstream` 多上游负载均衡、被动/主动故障转移、精细化超时与缓冲控制（`proxy_connect_timeout`/`proxy_read_timeout`/`proxy_buffering`）、FastCGI/uWSGI/SCGI/gRPC 后端直连，以及 `real_ip`（`set_real_ip_from`）在多层 CDN/SLB 场景下还原真实客户端 IP。
3. **高度可编程的路由与改写**：`rewrite` 正则引擎、`map`、`geo`、`if` 与变量体系支持复杂的流量路由与灰度控制。

### 5.3 安全防护生态（ModSecurity v3 vs F5 WAF for NGINX）

Nginx 自身原生仅提供 L4/L7 访问控制（`allow`/`deny`、`limit_req`/`limit_conn`、请求大小与超时限制、mTLS 等），应用层 WAF 依赖扩展模块：

- **开源方案（ModSecurity v3 + OWASP CRS）**：通过 `ModSecurity-nginx` connector 挂载 C++ 库 `libmodsecurity` [11][12]。痛点在于编译部署繁琐（需与 Nginx 版本匹配编译动态模块）、C++ 内存安全风险、高吞吐下正则评估易成瓶颈，且 Trustwave 商业 EOL 后社区处于慢速维护状态 [11][12]。
- **商业方案（NGINX App Protect WAF，已更名为 F5 WAF for NGINX）**：F5 将企业级 WAF 能力直接嵌入 Nginx 架构，分为 V4（传统 VM/裸机）与 V5（容器与 Kubernetes）两条主线 [3]。提供 OWASP Top 10 防护、REST/gRPC/GraphQL API 深度解析、**Data Guard（响应敏感数据如 PII/银行卡号脱敏与拦截）**、威胁情报签名库、Bot 防护以及声明式 JSON/YAML 策略（适配 DevSecOps）[3]。

### 5.4 与 Fast-Https 的对照与借鉴判断

仓库已有 [docs/nginx-core-gap.md](file:///home/user/projects/golangproject/Fast-Https/docs/nginx-core-gap.md) 对 Nginx 开源版基础指令做了逐项比对，此处不重复其清单，仅做架构级判断：

- **Fast-Https 已具备对应语义的能力**：多端口监听、虚拟主机与正则 location、静态文件（含 304/Range/gzip/br）、单上游代理（含连接池、缓存、WebSocket、TCP 转发）、HTTP/2、配置校验与优雅重载/停机、自定义错误页。
- **值得借鉴并优先补齐**：真实客户端 IP 还原贯穿安全层（对标 `ngx_http_realip_module`）、代理拨号与读写分阶段超时（对标 `proxy_connect_timeout`）、高并发下更优的限流/黑名单数据结构（对标共享内存区与 radix/hash 查找），以及按需补齐多上游故障转移（R8）。
- **明确不对齐的能力**：Master-Worker 多进程模型（Go 协程模型已足够覆盖定位场景）、FastCGI/uWSGI/gRPC 原生协议、`map`/`if` 配置脚本语言、以及 F5 级别的商业威胁情报与 Data Guard。

---

## 6. Caddy 深度分析

### 6.1 产品定位与架构特征

Caddy v2（`github.com/caddyserver/caddy`）是目前最具代表性的 Go 语言现代 Web 服务器与反向代理 [4][5]。与 Nginx 追求极致 C 性能不同，Caddy 优先解决**「TLS 运维复杂度高」**与**「云原生环境配置动态化」**两大痛点：

1. **Automatic HTTPS（核心差异化）**：基于自研的 **CertMagic**（`github.com/caddyserver/certmagic`），Caddy 默认自动为配置了域名的站点向 Let's Encrypt 或 ZeroSSL 申请、安装并续期 TLS 证书，自动开启 HTTP→HTTPS 重定向、OCSP Stapling 与现代 TLS 1.3 加密套件，支持 `http-01`、`tls-alpn-01` 以及通过插件扩展的数十家 DNS 服务商 `dns-01` 通配符签发 [4][5]。
2. **原生 JSON 配置 + Admin API**：Caddy 内部完全由结构化 JSON 驱动，默认在 `localhost:2019` 暴露 **JSON Admin API**（`POST /load` 等），支持运行时热更新任意配置而不中断现有连接，支持动态查询路由与证书状态 [4]。人类可读的 `Caddyfile` 仅作为配置适配器在加载时编译为 JSON。
3. **开箱即用 HTTP/3 与高度模块化**：内置 HTTP/1.1、HTTP/2、HTTP/3 全协议栈，所有功能均为注册模块，开发者通过 `xcaddy` 按需静态编入第三方插件 [4][5]。

### 6.2 安全防护生态（`coraza-caddy`）

Caddy 自身核心不含 WAF，但通过官方社区广泛采用的 **`coraza-caddy`**（`github.com/corazawaf/coraza-caddy/v2`）插件将纯 Go 编写的 **Coraza WAF v3** 嵌入 HTTP 中间件链 [4][6][10]：

- 需使用 `xcaddy build --with github.com/corazawaf/coraza-caddy/v2` 重新编译二进制 [6]。
- 通过 `order coraza_waf first` 确保 WAF 在反向代理之前拦截请求，支持 `load_owasp_crs` 一键加载 **OWASP CRS v4** 与自定义 SecLang 规则 [6][10][11]。

### 6.3 与 Fast-Https 的对照与借鉴判断

- **Fast-Https 已深度借鉴的部分**：Fast-Https 的 `modules/certmanager` 直接复用了 Caddy 生态的 `certmagic` 与 `acmez/v3`（见 `go.mod:9,15`），实现了 `http-01` 与 `tls-alpn-01` 零准备自动签发、续期与失败回落自签名证书，解决了与 Caddy 相同的「单机 HTTPS 零准备上线」核心痛点。
- **架构路线差异**：
  - **配置与控制面**：Caddy 选择「Admin HTTP API 动态改写 + Caddyfile 适配器」；Fast-Https 选择「JSONC 唯一配置真源 + CLI/桌面端事务改写 + 信号热重载 + 本机只读 `/runtime` + 进程内 `safe/control.go` overlay」。Fast-Https 的做法攻击面更小（无写权限网络管理端口），更符合轻量与桌面端场景。
  - **WAF 交付方式**：Caddy 需要用户自行用 `xcaddy` 编译集成 Coraza；Fast-Https 将 WAF 编译进默认单二进制（未配置时零开销），开箱即用门槛更低。
- **值得评估借鉴的方向**：ACME `dns-01` 通配符证书（按需评估主流 DNS 厂商）、HTTP/3（中期观察）、以及类似 Caddy 中间件明确顺序契约的请求安全管线清晰化。

---

## 7. 雷池 SafeLine 深度分析

### 7.1 产品定位与版本划分

雷池（SafeLine，GitHub 仓库 `chaitin/SafeLine`）是长亭科技推出的开源与商业并行自托管 Web 应用防火墙与反向代理系统（持续迭代至 `v9.4.x` 系列）[7][8]。其产品形态分为：

- **社区版（Community Edition）**：管理与生态部分在 GitHub 开源，支持 Linux 下通过官方脚本（Docker + Docker Compose）一键免费部署；提供核心智能语义分析引擎、多站点反向代理、基础 CC 防护、基础人机验证（CAPTCHA）、可视化攻击事件与统计看板 [7][8]。
- **专业版 / 企业版（Commercial Editions）**：面向企业合规与高可用场景，提供高级 CC 策略与精细化 Bot 管理、多节点/集群高可用、威胁情报联动、更严格的定制化合规策略以及官方商业 SLA 支持 [8]。

### 7.2 核心架构与关键技术

雷池解决的是「传统正则 WAF 易被编码变形绕过、维护规则成本高、误报高，且缺少自动化爬虫与 CC 对抗」的行业痛点 [7][8]：

1. **Tengine 反代 + 容器化微服务架构**：
   - 流量入口采用阿里开源的 **Tengine**（`safeline-tengine`，基于 Nginx 二次开发），负责 TLS 终止、高性能 HTTP 代理与拦截页返回 [7][8]。
   - 后端拆分为多个 Docker 容器协作：管理后台、语义检测引擎、动态防护模块（`safeline-chaos`）、数据库等 [7][8]。该架构非常适合作为独立安全网关前置部署在业务集群之前，但资源占用（需 Docker 环境与多容器内存）显著高于单二进制服务器。
2. **智能语义分析引擎**：
   - 不依赖海量脆弱的正则表达式，而是像编译器前端一样对 HTTP 参数、头部、路径与正文做词法与语法语义解析，还原请求中的真实代码意图（SQL/HTML/JS/Shell/表达式等）[7][8]。
   - 优势在于对 SQL 注入、XSS、命令注入、XXE、SSRF、路径遍历及部分未公开 0day 变种具备更高的抗混淆能力与更低误报率；官方宣称线性检测算法配合 Tengine 可实现毫秒级检测延迟（注：该数据源自官方公开宣传，未在本项目同环境下独立实测）[8]。
3. **CC 防护与人机验证（CAPTCHA）**：
   - 结合频率限制与请求行为分析抵御 HTTP Flood（CC 攻击）；当触发异常阈值或可疑自动化访问时，自动下发交互式人机验证（CAPTCHA）挑战，区分真实浏览器与脚本/扫描器 [7][8]。
4. **动态防护（Dynamic Protection，`safeline-chaos`）**：
   - 属于移动目标防御（MTD）思路：在响应返回浏览器时动态对 HTML 结构与 JavaScript 代码进行实时加密混淆，使普通爬虫、漏洞扫描器（`curl`/Python `requests`）无法静态解析页面逻辑，而真实浏览器可正常解密渲染 [7][8]。

### 7.3 与 Fast-Https 的对照与借鉴判断

| 雷池 SafeLine 能力 | 解决的问题 | Fast-Https 现状（源码证据） | 是否值得实现 |
| --- | --- | --- | --- |
| 语义/分词级攻击检测 | 降低正则绕过与误报 | **已部分支持**：接入 GuardianWAF 分词评分引擎（`modules/appfirewall/waf.go`），但存在配置映射缺失与模式缺陷。 | **必须修复并完善**（补齐 11 检测器、阈值/灵敏度/排除、修复 monitor 模式）。 |
| CC 防护（多维限频） | 抵御应用层高频耗尽攻击 | **基础支持**：全局 per-IP 令牌桶（`modules/safe/limit.go`）+ location 秒级计数（`modules/safe/counts.go`），存在 S-12a/S-12b 缺陷。 | **必须加固**（修 keep-alive/H2 复检、淘汰/fail-closed 策略、优化 map 性能）。 |
| 攻击日志与可视化统计 | 安全事件可观测与误报调优 | **较弱**：仅写 `safe.log`，监控命中仅 Debug 日志，无 WAF 统计指标（`waf.go:112-133`）。 | **值得实现**（补齐 WAF 统计进 `/runtime` 与桌面端/CLI 展示）。 |
| 人机验证（PoW / CAPTCHA） | 区分真人与自动化脚本 | **未支持**（GuardianWAF 含 PoW 挑战能力，但 Fast-Https 未开放且可能破坏 API 客户端）。 | **暂缓 / 长期按需**（轻量静态/API 反代默认不开，后续可作为可选配置项评估）。 |
| 动态防护（HTML/JS 动态混淆） | 反爬虫与防扫描器解析 | **未支持**。 | **明确不做**（需改写响应 DOM/JS，复杂度极高且违背轻量透明代理定位）。 |
| 独立容器化安全网关架构 | 多节点集中安全管理 | **不适用**（单二进制内嵌）。 | **明确不做**（保持单二进制轻量优势）。 |

---

## 8. GuardianWAF 及其他 WAF 技术分析

### 8.1 GuardianWAF 深度剖析与本轮源码审计发现

**GuardianWAF**（`github.com/guardianwaf/guardianwaf`，MIT 许可）是一款纯 Go 编写、**零外部依赖**的开源 WAF，支持独立反向代理、Docker Sidecar 以及嵌入式 Go 库三种部署形态 [9]。其核心机制为「词法分词 + 多检测器并行加权评分 + 阈值分级处置（Allow / Log / Challenge / Block）」[9]。

结合仓库 `go.mod` 与 `modules/appfirewall/` 源码，**本轮源码审计发现以下 7 项关键事实**（均经源码逐行核实）：

1. **检测器数量认知与映射错位（11 vs 6）**：
   - `go.mod:13` 依赖 `github.com/guardianwaf/guardianwaf v0.6.0`（发布于 2026-09-12）。
   - 上游 `v0.6.0` 源码 `internal/layers/detection` 下在初审时记录为 **11 个检测器**：`sqli`、`xss`、`lfi`、`cmdi`、`xxe`、`ssrf`、`ssti`、`nosqli`、`smuggling`、`openredirect`、`graphql`，且上游 `defaults.go` 默认全部启用。
   - 然而，Fast-Https 的 `modules/appfirewall/mapping.go:11` 仅定义了 `wafDetectorNames = []string{"sqli", "xss", "lfi", "cmdi", "xxe", "ssrf"}` 共 6 个，`docs/feature/15-appfirewall.md:32` 也误记其余 5 个不在 `v0.6.0` 中。这导致 `ssti`、`nosqli`、`smuggling`、`openredirect`、`graphql` 处于**上游默认启用、但用户无法在 Fast-Https 中配置开关、也未写入文档**的失控状态。
2. **`waf.mode: monitor` 实际仍会阻断请求（高危功能缺陷）**：
   - 上游库模式 `Engine.Check` 并不读取 `cfg.Mode`，只要总分达到 block 阈值，`result.Blocked` 仍为 `true`。
   - `modules/appfirewall/waf.go:120-141` 直接依赖 `result.Blocked` 返回 403 并关闭连接，导致默认配置 `waf.mode: "monitor"` 失效、线上灰度观察模式会直接误杀业务流量；更严重的是，现有单测 `TestWAFMonitorDoesNotBlock` 断言写反，固化了这一缺陷。
3. **上游默认层隐式启用，与 `modules/safe` 重复且不可见**：
   - `modules/appfirewall/waf.go:63` 使用空结构体 `guardianwaf.New(guardianwaf.Config{}, opts...)` 初始化引擎。
   - 上游在空配置下默认启用了 **IPACL（含 AutoBan 1 小时）**、**RateLimit（1000 次/分、burst 50）**、**Sanitizer** 与 **Response** 层。这些隐式策略与 Fast-Https 自身的 `modules/safe`（黑名单与限流）重叠，用户未配置却可能遭遇莫名其妙的 1 小时自动封禁或 1000 req/min 限流，极难排障。
4. **location 级策略存在跨路由串扰**：
   - `modules/appfirewall/waf.go:98-111` 全局仅构建一个合并了所有 location 检测器并集的引擎，单请求先跑全量检测器，再事后检查 `result.Findings` 是否命中当前 location 的 `appfirewall` 列表；但 `result.Blocked` 仍按全量检测器的 `TotalScore` 判定。若某 location 只开启 `["sql"]`，但请求同时触发了 `sql` 低分与另一 location 开启的 `xss` 高分，合并总分越线仍会触发阻断。
5. **可观测性缺失与热重载并发竞态**：
   - `waf.go:112-119` 监控命中仅写 `Debug` 级别日志，生产默认 `info` 级别不可见；全局无 WAF 检测/拦截/监控统计指标（未接入 `runtime/metrics` 与 `GET /runtime`）。
   - `waf.go:69-70` 在 `current.Store(new)` 后立即调用 `closeEngine(old)`，若此时仍有在途请求持有 `old` 指针并正在执行 `old.e.Check(...)`，存在关闭底层资源与并发检测的竞态风险。
6. **上游模块代理版本时间线异常**：
   - 经 Go 模块代理核查，可见版本为 `v0.6.0`（2026-09-12）、`v0.7.0`（2026-11-08）以及一个时间戳为 `2026-04-05`、`go 1.23` 的 `v1.0.0`（早于 `v0.6.0`，且上游 GitHub 仓库已删除该 tag，不可用）。
7. **供应链风险客观存在**：
   - GuardianWAF 为单一维护者项目（参考仓库文档 `guardianwaf-adoption.md` 记载），版本策略必须严格钉死并通过封装隔离风险。

### 8.2 扩展参考竞品简明对比

除三大核心竞品与 GuardianWAF 外，调研同步评估了以下 6 个主流开源 WAF 与反向代理方案，用于校准技术选型边界：

| 项目 | 定位与语言 | 核心机制 / 架构特点 | 对 Fast-Https 的参考意义 |
| --- | --- | --- | --- |
| **ModSecurity v3** (`libmodsecurity`) [12] | 经典开源 WAF 引擎（C++，OWASP 维护，近期如 `v3.0.18`） | SecLang 规则语言，通过 connector 挂载到 Nginx/Apache；Trustwave EOL 后转入 OWASP 慢速维护。 | **不采用**：引入 CGO/C++ 编译依赖，破坏单二进制跨平台与内存安全优势。 |
| **OWASP CRS v4** (`coreruleset`) [11] | 行业标准通用 WAF 规则集（SecLang） | 异常评分模式 + 偏执等级（PL1–PL4），覆盖 OWASP Top 10 与现代 API，兼容 ModSecurity 与 Coraza。 | **重要能力标杆**：其异常评分阈值与排除规则（Exclusion）模型值得 Fast-Https 配置面借鉴。 |
| **Coraza WAF v3** (`corazawaf/coraza`) [10] | 云原生开源 WAF 引擎（纯 Go，OWASP 官方项目） | 100% 兼容 SecLang 与 OWASP CRS v4，零 C 依赖，广泛集成于 Caddy、Traefik、Envoy（proxy-wasm）、HAProxy。 | **长期备选替换引擎**：若 GuardianWAF 停止维护或需要完整 CRS v4 合规能力，可仅重写 `modules/appfirewall` 平滑切换。 |
| **OpenResty** [13] | 高性能可编程 Web 平台 / API 网关（Nginx + LuaJIT） | 将 LuaJIT 嵌入 Nginx 事件循环，通过 `lua-resty-waf`、LuaRocks 实现高吞吐自定义认证、限流与 WAF。 | 证明「在数据面管线内嵌可编程安全钩子」的高效性，但脚本运行时超出 Fast-Https 轻量边界。 |
| **Traefik** [14] | 云原生边缘路由器（Go） | 自动服务发现（Docker/K8s）、内置 Let's Encrypt、声明式中间件、支持 Go/WASM 插件（含 Coraza WAF）。 | 与 Fast-Https 同为 Go 生态；其面向容器编排，而 Fast-Https 深耕单机/桌面/轻量部署，场景互补。 |
| **HAProxy** [15] | 极致性能 L4/L7 负载均衡器（C） | 事件驱动、极其严格的 HTTP 协议解析防走私、**Stick Tables**（内存级高性能客户端行为追踪与限流/防爆破）。 | 其「协议解析零容忍歧义」与「内存级状态表防爆破/限流」设计对 Fast-Https `runtime/request` 与 `modules/safe` 具直接启发。 |

---

## 9. 多维度横向比较

以下三张对比表综合 Fast-Https 源码实证与各竞品公开资料（核查日期：`2026-12-24`）。

### 9.1 服务器基础能力对比

| 能力维度 | Fast-Https (`1.7.1`) | Nginx 开源版 (`1.30.x`) / Plus | Caddy v2 | 雷池 SafeLine (`v9.4.x` 社区/商业) |
| --- | --- | --- | --- | --- |
| **HTTP/1.1 & HTTP/2** | 支持（自研 H1 + `x/net/http2`） | 支持 | 支持 | 支持（基于 Tengine） |
| **HTTP/3 (QUIC)** | 不支持 | 支持（1.25+ 内置） | 开箱默认支持 | 依赖 Tengine 配置（非主打） |
| **静态文件服务** | 支持（304/Range/gzip/br/防穿越/隐藏路径拦截） | 极强（sendfile/aio/目录索引/多扩展） | 支持（`file_server`、自动浏览/压缩） | 非定位（以反向代理为主） |
| **反向代理与连接池** | 支持单上游 HTTP/HTTPS、连接池、WebSocket、TCP | 极强（多上游、负载均衡、FastCGI/gRPC/UDP） | 强（多上游、负载均衡、健康检查、gRPC） | 支持多站点反向代理与基础负载均衡 |
| **上游健康检查与故障转移** | 不支持（仅连接池复用失败单次重试） | 开源被动检查；Plus 主动健康检查 | 支持被动与主动健康检查 | 支持上游节点管理（商业版集群高可用） |
| **代理响应缓存** | 支持（磁盘缓存、状态码 TTL、容量软上限；缺请求合并/purge） | 极强（`proxy_cache`、lock、stale、Plus purge） | 需第三方插件（如 `souin`） | 非核心能力 |
| **自动 HTTPS (ACME)** | 内置（`certmagic`，HTTP-01 / TLS-ALPN-01，失败回落自签；无 DNS-01） | 需外部工具（如 Certbot / acme.sh） | 业界标杆（全自动、HTTP-01/ALPN-01/DNS-01） | 支持管理台申请与托管 SSL 证书 |
| **热重载与动态配置** | 校验后信号热重载（复原 socket/换证）；进程内 `safe` overlay | 开源 `nginx -s reload`；Plus REST API 动态更新 | JSON Admin API 零中断动态生效 | Web 控制台实时生效（下发至 Tengine） |
| **可观测性与管理入口** | 四路 JSON 日志 + 本机 `GET /runtime` + 独立 Monitor + CLI + Wails 桌面端 | 开源 `stub_status`；Plus 丰富 JSON 指标 API | Prometheus `/metrics` + Admin API | 专业 Web 安全看板、攻击日志与统计 |

### 9.2 安全防护能力对比

| 安全维度 | Fast-Https (`1.7.1` 现状) | Nginx 开源版 / App Protect | Caddy v2 (+ `coraza-caddy`) | 雷池 SafeLine (社区 / 商业) |
| --- | --- | --- | --- | --- |
| **HTTP 协议严格性与防走私** | 已修主体，仍留 S-01a/b/c、S-06a 等遗留项（`runtime/request/parse.go`） | 极成熟，严格遵循 RFC 9112 | 基于 Go `net/http`，严格遵循 RFC 9112 | 基于 Tengine，成熟度高 |
| **真实客户端 IP 还原** | 仅用于反代转发链（`proxy.trusted_proxies`），**未接入安全层** | 原生 `ngx_http_realip_module` | 原生 `trusted_proxies` 贯穿中间件 | 支持配置源 IP 获取方式（代理头/直连） |
| **IP 黑白名单** | 单 IP 与 `a-b` 展开（线性扫描，无 CIDR；`modules/safe/blacklist.go`） | 支持 CIDR（`allow`/`deny`、`geo`） | 支持 CIDR 匹配器 | 支持 IP/网段黑白名单与威胁情报联动（商业） |
| **连接/请求限流与 CC 防护** | 全局 per-IP 令牌桶 + location 计数（存 S-12a/S-12b 缺陷） | `limit_req`（漏桶）+ `limit_conn`（共享内存） | 需第三方限流插件 | 强：多维 CC 限频 + 行为分析 + 高级策略（商业） |
| **WAF 检测机制** | GuardianWAF 分词评分（存 monitor 失效/默认层冲突/串扰） | 开源无内置（需 ModSecurity）；商业 F5 签名+语义 | Coraza + OWASP CRS v4（SecLang 异常评分） | 自研智能语义分析引擎（低误报、抗变形） |
| **攻击覆盖面** | 上游 11 类检测器，但仅 6 类可配置 | 取决于 CRS / F5 签名库（含 API/Data Guard） | OWASP Top 10 + CRS v4 规则全集 | OWASP Top 10、0day 变种、Webshell/爆破等 |
| **观察模式 / 误报调优** | `monitor` 模式失效；缺阈值、灵敏度与排除规则配置 | 完整支持检测/阻断切换、规则排除与调优 | 完整支持 `DetectionOnly`、PL 等级与规则排除 | 完善：观察/拦截模式、误报加白、自定义规则 |
| **Bot / 人机验证** | 不支持 | F5 商业版支持 Bot 防护 | 需第三方插件 | 强：CAPTCHA 人机验证 + 动态防护混淆（`chaos`） |
| **上游 HTTPS 证书校验** | 默认严格校验 + 自定义 CA（`modules/proxy/tls.go`） | 支持 `proxy_ssl_verify` | 默认严格校验 | 支持反代上游 HTTPS 配置 |
| **安全响应头与 Host 校验** | 内置 `security.headers` 与 `host_check`（`off`/`warn`/`enforce`） | 通过 `add_header` 与默认 `server` 块手动配置 | 通过 `header` 指令手动配置 | 管理台支持基础安全头与站点绑定 |
| **安全审计与统计** | `safe.log` JSON 审计；`safe.Snapshot()` 有基础计数，**无 WAF 统计** | 详细日志；F5 提供集中安全事件分析 | Coraza 审计日志（JSON/Serial） | 完整攻击详情、趋势报表与告警 |

### 9.3 工程及产品维度对比

| 工程/产品维度 | Fast-Https | Nginx 开源版 / Plus | Caddy v2 | 雷池 SafeLine |
| --- | --- | --- | --- | --- |
| **语言与内存安全** | Go（内存安全） | C / C++（需关注内存漏洞） | Go（内存安全） | C/Go/前端等混合（Tengine + 检测引擎） |
| **交付形态** | 单二进制 + 归档/Docker/NSIS/deb/rpm/apk + Windows 桌面端 | 系统包 / 容器；模块常需单独编译 | 单二进制（加插件需 `xcaddy` 重编） | Docker 多容器编排部署 |
| **资源占用与运维门槛** | 极低（单进程、低内存、开箱即用） | 低（但配置与模块维护门槛中高） | 低（自动 HTTPS 极省心） | 中高（需 Docker 环境与多容器常驻内存） |
| **配置模型** | JSONC 文件 + CLI 向导 + 桌面 GUI | 领域专用 DSL（`nginx.conf`） | JSON 原生 + Caddyfile + HTTP API | Web 图形管理台 + 数据库 |
| **开源协议** | GPL-2.0 | 2-Clause BSD（Plus 商业闭源） | Apache-2.0 | 社区版部分开源（AGPL/商业双轨，核心引擎闭源） |
| **供应链与社区成熟度** | 早期开源（已入 openEuler 社区）；依赖单维护者 GuardianWAF | 行业基础设施级成熟度 | 成熟活跃（Go 生态标杆） | 国内自托管 WAF 头部社区，商业公司背书 |

---

## 10. 核心技术实现差异

### 10.1 WAF 检测引擎范式差异

行业内主流 WAF 检测技术经历了三代演进，直接决定了误报率、抗绕过能力与维护成本：

1. **第一代：正则特征匹配（ModSecurity 早期 / Fast-Https 旧版手写规则）**
   - 原理：针对已知攻击载荷编写正则表达式。
   - 局限：极易被编码变形、注释插入、等价语法绕过；复杂正则存在 ReDoS 回溯风险；业务正文含技术词汇时误报高。
2. **第二代：规则集 + 异常评分（OWASP CRS v4 + ModSecurity v3 / Coraza）**
   - 原理：将请求拆分为多阶段（请求头/体、响应头/体），每条规则命中不直接拦截，而是累加 `Anomaly Score`，总分超过阈值才阻断，并按偏执等级（PL1–PL4）控制严格度 [10][11]。
   - 局限：规则库庞大（数百条 SecLang 规则），需针对业务做大量排除调优（Tuning），引入 Go 引擎虽消除了 C++ 风险，但配置门槛仍较高。
3. **第三代：词法分词评分与深度语义分析（GuardianWAF / 雷池 SafeLine）**
   - **GuardianWAF（词法分词 + 加权评分）**：将输入切分为类型化 Token（如 SQL 关键字、操作符、字符串字面量、HTML 标签上下文），按语法结构特征打分而非盲目匹配子串 [9]。在零外部依赖的轻量单二进制中取得了检测精度与性能的良好平衡，但其深度仍弱于完整 AST/语法树分析。
   - **雷池 SafeLine（智能语义分析）**：对 SQL、XSS、命令等载荷执行接近编译器前端的完整语法/语义分析，结合上下文还原攻击意图，抗 0day 变种能力最强 [7][8]，但研发门槛极高且核心引擎闭源。

### 10.2 嵌入式库模式 vs 独立反代安全网关

- **独立安全网关（雷池 SafeLine）**：作为独立节点串接在流量入口，利用 Tengine 反代转发给后端业务服务器。优势是与业务服务器解耦、支持集中安全管控与重型分析；劣势是增加一跳网络延迟、多容器运维重，不适合单机轻量或桌面场景。
- **嵌入式库/中间件模式（Fast-Https + GuardianWAF / Caddy + Coraza）**：WAF 在同一进程内直接读取已解析的内存请求对象（如 Fast-Https `adapter.go` 零拷贝引用 `req.Body.Bytes()`），无额外网络跳转、单二进制交付。关键工程挑战在于：**生命周期隔离（热重载不能误关在途请求引擎）**、**职责边界清晰（WAF 库不得隐式开启与宿主冲突的限流/封禁层）**以及**内存上限守卫（防止超大 body 放大内存）**。

### 10.3 配置与控制面模型差异

- **Nginx**：静态文本 DSL，表达力极强但学习曲线陡峭，缺乏原生结构化校验事务与图形界面。
- **Caddy**：以 JSON 为底层原语 + HTTP Admin API 驱动动态变更，适合云原生自动化，但暴露本地管理端口需额外防护 SSRF/本机权限隔离。
- **Fast-Https**：采用「JSONC 文本真源 + 原子事务写盘（`management/txn`）+ 信号热重载 + 只读 `/runtime` + 进程内 `safe/control.go` overlay」的组合架构。其独特之处在于通过 `runtimeOverlay` 为未来外部 AI Agent/插件（如 deepseek harness、workbuddy）预留了受控、可审计（`reason=control`）且不被 `reload` 冲掉的安全控制面，同时严格遵守「不把模型或写 API 放进请求热路径」的安全底线。

---

## 11. Fast-Https 功能缺口分析

以下缺口均经当前源码核实，并剔除已在 [docs/nginx-core-gap.md](file:///home/user/projects/golangproject/Fast-Https/docs/nginx-core-gap.md) 中归类为「明确不做」的项（如多进程 worker、FastCGI、脚本语言、WebDAV）：

1. **真实客户端 IP 尚未贯穿安全与日志层**
   - **源码证据**：`config` 与 `runtime/listener/listener.go:80,389` 已解析 `proxy.trusted_proxies` 并用于代理转发头链校验，但 `modules/safe/safe.go:69-78`（`RemoteIP`）与 `modules/appfirewall/waf.go:152-161`（`remoteIP`）仍直接取 `ev.Conn.RemoteAddr()`。
   - **影响**：一旦 Fast-Https 部署在 CDN、SLB 或前置 Nginx 之后，所有用户会被识别为同一代理 IP，导致 per-IP 限流误杀全站、黑名单封禁上游网关、WAF 审计日志丢失真实攻击者 IP。
2. **代理拨号超时与细粒度超时配置不足**
   - **源码证据**：`modules/proxy/event_proxy.go:86` 使用裸 `net.Dial("tcp", p.ProxyAddr)` 无拨号超时控制，建连后第 99 行才统一设置 `UpstreamTimeoutDuration()`。
   - **影响**：上游主机不可达或丢包时，TCP 建连会受操作系统默认 SYN 重试超时拖累（可达数十秒至两分钟），耗尽协程与客户端等待时间。
3. **缺少多上游负载均衡与故障转移（迭代计划 R8）**
   - **源码证据**：`modules/proxy/event_proxy.go:23` `ProxyAddr string // TODO: upstream`，每个 location 仅支持单个 `proxy_pass`。
   - **影响**：无法承担双活/多实例后端的高可用反向代理场景。
4. **ACME 缺少 `dns-01` 通配符证书支持**
   - **源码证据**：`modules/certmanager/manager.go:46-47` 仅实现 `http01Solver` 与 `tlsalpn01Solver`。
   - **影响**：内网域名或需要 `*.example.com` 通配符证书的用户仍需依赖外部 ACME 客户端。
5. **代理缓存缺少请求合并（cache lock）与主动清理（purge）**
   - **源码证据**：`modules/cache/` 已实现磁盘缓存与软上限，但缓存过期瞬间高并发回源缺乏 singleflight 合并，且无按 key/前缀清理接口。
6. **HTTP/3 (QUIC) 尚未支持**
   - **源码证据**：`runtime/listener/` 仅支持 TCP 与 TLS over TCP，无 UDP/QUIC 监听。在弱网移动端场景下落后于 Nginx 与 Caddy，但当前单机/内网定位下并非刚需。
7. **WAF 缺乏 CLI 与桌面端完整管理入口**
   - **源码证据**：按 `AGENT.md` 硬规则 6，新能力必须覆盖 CLI、桌面端 GUI 与配置文档；当前 `waf` 配置仅支持顶层 `mode` 与 location 级 `appfirewall` 列表，缺少阈值、灵敏度、排除规则及统计状态的三端完整入口。

---

## 12. 安全防护缺口分析

安全缺口按风险严重程度分为四大类，全部对应真实源码证据与标准规范（RFC 9110/9112/9113、OWASP Top 10）：

### 12.1 WAF 引擎集成缺陷（本轮源码审计发现，高危）

| 缺陷编号 | 问题描述 | 源码证据 | 安全/业务影响 |
| --- | --- | --- | --- |
| **WAF-01** | `waf.mode: monitor` 实际仍会阻断请求；`TestWAFMonitorDoesNotBlock` 断言写反固化缺陷 | `modules/appfirewall/waf.go:43-55,120-141`、`waf_test.go` | 默认配置即为 `monitor`，用户以为仅观察，实际线上直接 403 误杀正常业务。 |
| **WAF-02** | `v0.6.0` 上游默认启用 11 检测器，但 `mapping.go` 仅识别 6 个，其余 5 个（`ssti`/`nosqli`/`smuggling`/`openredirect`/`graphql`）隐式启用且不可配 | `modules/appfirewall/mapping.go:11` | 无法按需关闭误报检测器，文档与实际行为严重脱节。 |
| **WAF-03** | 空 `guardianwaf.Config{}` 默认启用上游 IPACL（AutoBan 1h）、RateLimit（1000/min burst 50）、Sanitizer、Response 层 | `modules/appfirewall/waf.go:63` | 与 `modules/safe` 重复冲突，正常压测或高频接口被隐式封禁 1 小时且无 Fast-Https 配置痕迹。 |
| **WAF-04** | location 级策略事后按 finding 过滤，但阻断判定使用全量检测器总分 | `modules/appfirewall/waf.go:98-111` | 跨 location 策略串扰，未启用的检测器分数会叠加导致误阻断。 |
| **WAF-05** | 监控命中仅写 Debug 日志；无 WAF 统计指标；reload 时立即 `Close()` 旧引擎存在在途并发竞态 | `modules/appfirewall/waf.go:69-70,112-119` | 生产观察模式「盲飞」不可见；高并发重载可能触发数据竞态或异常报错。 |
| **WAF-06** | 缺少阈值（block/log）、检测器灵敏度与路径/参数排除规则配置面 | `modules/appfirewall/mapping.go`、`config/` | 遇到业务误报（如富文本、含 SQL 词的搜索）无法精细调优，只能全关 WAF。 |

### 12.2 限流与黑名单数据面缺陷（本轮源码审计发现 + 遗留项）

| 缺陷编号 | 问题描述 | 源码证据 | 安全/性能影响 |
| --- | --- | --- | --- |
| **SAFE-01 (S-12b)** | 连接级黑名单与全局限流仅在建连 `ConnFilter` 执行一次，HTTP/1.1 keep-alive 复用与 HTTP/2 多路复用流不复检 | `runtime/events/events.go:35,40-62`、`events_h2.go:63,124` | 攻击者建一条长连接即可无限发包绕过全局限流；控制面动态拉黑后已建长连接仍持续放行。 |
| **SAFE-02 (S-12a)** | location 计数限流容量满时静默放行（fail-open） | `modules/safe/counts.go:122-124`（`if cl.num > cl.size { return true }`） | 分布式 IP 泛洪填满 map 后，location 限流完全失效。 |
| **SAFE-03** | 全局 per-IP 令牌桶每次 `allow` 均持锁全量扫描整个 map 做过期清扫 | `modules/safe/limit.go:94-116`（`sweepLocked`） | 活跃 IP 数上升时，单请求锁竞争退化为 $O(N)$，成为高并发性能瓶颈甚至自致 DoS。 |
| **SAFE-04** | 黑名单仅支持单 IP 与 `a-b` 展开（上限 65536），不支持标准 CIDR，且匹配为线性扫描 | `modules/safe/blacklist.go:77-88,157-191` | 运维不友好（无法写 `/24`、IPv6 `/64`），大段展开占内存且查找为 $O(N)$。 |

### 12.3 HTTP 协议解析与反向代理安全遗留项（对照 RFC 9110 / 9112 / 9113）

对照 IETF RFC 9112 §6.3（HTTP/1.1 消息帧定界防走私）[16][17][18][19] 与 `docs/develop/plans/security-and-bugfix-followup.md`，以下协议级风险尚未完全闭环：

- **S-01a [Critical]**：多行 `Transfer-Encoding` 未按逗号合并（`runtime/request/parse.go:380-389`），存在 TE 混淆走私风险。
- **S-01b [Critical]**：前导 CRLF 剥除仅作用于 `ParseHeader` 局部切片（`runtime/request/parse.go:415-420`），需确认 `events.go` 中 `byte_row` 与 `ParseBody` 偏移同步，防止请求边界错位。
- **S-01c [Critical]**：无 `Content-Length` 的非安全方法（POST/PUT 等）未统一清空同包后续多读字节（`runtime/events/events.go:289-296` 仅处理 GET/HEAD/OPTIONS/TRACE），存在 pipelining 请求走私隐患。
- **S-06a [High]**：非 `/` 开头的绝对 URI 请求目标未提取 path+query 走统一规范化（`runtime/request/normalize.go:35-49`），可能绕过基于路径的路由与 WAF/鉴权匹配。
- **S-08a [High]**：`multipart/form-data` 缺失 `boundary` 且无 `Content-Length` 时 `RequestBodyValid` 返回 `true`（`runtime/request/parse.go:552-554`），应返回 400。
- **S-09b / S-09c [High]**：`Connection: close` 上游的 chunked 响应未解码即写入缓存/客户端（`modules/proxy/event_proxy.go:308-312`），且上游响应头与 close 分支的内存上限未全覆盖（`modules/proxy/proxy_read.go`）。
- **S-22a [Medium]**：HTTP/2 空正文跳过方法列表遗漏 `DELETE`（`runtime/events/events_h2.go:245-250`）。

### 12.4 管理面、缓存与本地安全遗留项

- **缓存安全**：S-02a 缓存命中仍「读即续期」（`modules/cache/cache_index.go:39-48`）；S-03a 缓存目录受保护路径校验未在 CLI、桌面端与 `config/validate` 三处共用同一函数。
- **锁与文件权限**：S-13a/b 状态目录陈旧锁竞态与同 PID 重入互斥（`management/state/dir.go`）；S-15a/b 配置事务写回 `0o644` 与日志文件 `0o644` 需收紧至 `0o640`。
- **桌面端与本地信任**：S-14a 桌面端 `ImportLocalCA` 未做 PEM/X.509 CA 校验且未用绝对路径调用系统工具（`desktop/internal/view/cert_trust.go`）；S-25a 符号链接扫描遇错放行。

---

## 13. 技术选型及方案论证

### 13.1 为何保留 GuardianWAF（而非退回手写正则或立即切换 Coraza）

| 候选方案 | 优势 | 劣势 / 风险 | 结论 |
| --- | --- | --- | --- |
| **方案 A：保留并加固 GuardianWAF（推荐）** | 1. 纯 Go、**零外部传递依赖**，契合 Fast-Https 单二进制定位；<br>2. 词法分词 + 加权评分显著优于手写正则，原生内置 11 类检测器；<br>3. 已隔离在 `modules/appfirewall` 包内，改造成本低、本轮即可彻底修复全部缺陷。 | 单一维护者项目，上游库模式存在 API 行为瑕疵（如 `Engine.Check` 不读 `cfg.Mode`）。 | **采用（短期/中期主力）** |
| **方案 B：切换至 Coraza WAF v3 + OWASP CRS v4** | OWASP 官方旗舰项目，社区成熟，完全兼容 SecLang 与 CRS v4，合规性强。 | 引入较大依赖树与数百条规则文件管理；配置与调优复杂度显著上升，不符合 Fast-Https 轻量零配置理念。 | **列为长期逃生舱（备选）** |
| **方案 C：退回自研正则** | 零第三方风险。 | 检测能力倒退，极易被编码变形绕过，维护攻击样本与防 ReDoS 成本高。 | **否决** |
| **方案 D：前置/集成雷池 SafeLine** | 语义分析能力最强。 | 需多容器独立部署，核心引擎闭源，无法嵌入单二进制。 | **不适用（用户可自行外挂前置）** |

### 13.2 显式关闭 GuardianWAF 重复层

在 `modules/appfirewall` 构造 `guardianwaf.Config` 时，必须**显式禁用**以下上游默认启用的功能层，确保职责边界与 `modules/safe` 严格正交：

- 禁用 **IPACL**（含 AutoBan 1 小时）：IP 黑名单与动态封禁统一归口 `modules/safe/blacklist.go` 与 `safe/control.go`。
- 禁用 **RateLimit**（默认 1000/min burst 50）：限流统一归口 `modules/safe/limit.go` 与 `counts.go`。
- 禁用 **Sanitizer** 与 **Response** 层：请求规范化由 `runtime/request/normalize.go` 负责，安全响应头由 `security.headers` 负责，避免上游隐式改写或拦截响应。

### 13.3 Per-Policy 策略隔离设计

为根除 `waf.go:98-111` 的 location 策略串扰问题，放弃「全局合并单一引擎 + 事后 finding 过滤」的做法，改为 **Per-Policy 引擎池（按有效策略签名去重缓存）**：

- 每个启用了 WAF 的策略（全局默认策略，或配置了独立 `appfirewall` 规则集的 location 策略）按归一化后的配置签名（启用检测器集合 + 阈值 + 灵敏度 + 排除规则）映射到一个独立的 `*guardianwaf.Engine` 实例；配置相同的多个 location 共享同一实例，兼顾内存效率与策略严格隔离。
- 由此，只开启 `["sqli"]` 的 location 仅运行 `sqli` 检测器，其 `TotalScore` 与阻断判定完全不受其他 location 规则影响。

### 13.4 应用层接管 `monitor` 模式、可观测性与安全热重载

1. **应用层 `monitor` 语义**：不依赖上游 `Engine.Check` 内部是否读取 `cfg.Mode`。在 `modules/appfirewall/waf.go` 封装层显式持有当前有效模式（`enforce` / `monitor` / `disabled`）：
   - 当检测命中（`result.Blocked || result.Logged`）时，统一记录 **Warn** 级别安全日志（`reason=waf`，含 `mode`、`action`、`score`、`detectors`、`path`、`remote_ip`），确保生产默认 `info` 级别下可观测。
   - 仅当应用层模式为 `enforce` 且 `result.Blocked` 为真时执行 403 阻断；`monitor` 模式下**强制放行**并计入 `monitored` 指标。同时修正 `TestWAFMonitorDoesNotBlock` 断言。
2. **配置面扩展（三端同步）**：开放全部 11 个检测器映射（兼容旧名 `sql`→`sqli`），并新增 `waf.threshold`（`block`/`log`）、`waf.sensitivity`（按检测器权重倍数）、`waf.exclusions`（按路径前缀/检测器排除误报），按 `AGENT.md` 硬规则 6 同步落地 CLI、桌面端 GUI 与 `docs/usage.md`。
3. **WAF 统计指标**：在 `modules/appfirewall` 维护原子计数器（`checked`、`blocked`、`monitored`、按检测器命中分布等），通过 `metrics.RegisterSection("waf", ...)` 暴露至本机 `GET /runtime`，供 CLI `runtime`、独立 Monitor 与桌面端消费。
4. **并发安全热重载**：避免 `current.Store(new)` 后立刻同步 `old.Close()` 引发在途请求竞态。通过引用计数（`sync.WaitGroup` 或原子计数 + 延迟关闭）保证只有当所有持有旧引擎的在途 `Check()` 返回后才执行 `old.Close()`。

### 13.5 依赖版本演进与供应链治理框架

- **版本核实结论**：Go 模块代理可见 `v0.6.0`（2026-09-12）、`v0.7.0`（2026-11-08），以及异常的 `v1.0.0`（2026-04-05，go 1.23，上游已无该 tag，严禁引用）。
- **版本策略**：
  1. **初审提案（已被发布结果替代）**：计划钉在 `v0.6.0`，通过应用层封装补齐所有缺陷与 11 检测器配置，避免在修复期叠加未知上游变更风险。
  2. **原升级前评估项（已升级，后续仍适用）**：升级前需独立审查 `v0.6.0..v0.7.0` diff（重点核查 `Engine.Check` 模式语义、新增默认层、内存与延迟基准及 11 类攻击回归集）。
  3. **供应链底线**：保持 `tests/arch` 依赖守卫（禁止 `core`/`runtime` import `guardianwaf`）；如上游出现停维或安全事件，基于 `modules/appfirewall` 单一入口切换至 **Coraza WAF v3**。

---

## 14. 功能建设优先级

### 14.1 决策分类定义（6 类）

- **P0（本轮必做）**：存在明确安全漏洞、功能失效或严重协议缺陷，必须在本轮安全加固分支内闭环。
- **P1（近期实现）**：显著提升安全准确性或生产可用性，安排在下一小版本（v1.8）落地。
- **P2（中期规划）**：拓展核心使用场景，在基础安全稳固后推进（v1.9–v2.0）。
- **P3（长期观察）**：受众特定或生态依赖较重，持续跟踪用户反馈按需评估。
- **暂缓**：已有基本替代手段或当前投入产出比偏低，待明确场景触发再启动。
- **明确不做**：违背 Fast-Https「轻量单二进制」定位，纳入边界清单不再投入。

### 14.2 加权评分模型说明

对 12 项核心分析议题按 5 个维度（1–5 分制）打分：
- **安全收益**（权重 `30%`，5 = 消除高危漏洞/核心防护失效，1 = 无安全影响）
- **用户价值**（权重 `25%`，5 = 高频刚需痛点，1 = 极少数场景）
- **实施成本**（权重 `20%`，1 = 极低成本，5 = 极高工程量；计入综合分时取正向值 `6 - 实施成本`）
- **维护成本**（权重 `15%`，1 = 几乎无额外维护，5 = 长期高维护负担；计入综合分时取正向值 `6 - 维护成本`）
- **兼容风险**（权重 `10%`，1 = 完全向后兼容，5 = 破坏既有配置/行为；计入综合分时取正向值 `6 - 兼容风险`）

$$\text{综合分} = \text{安全收益} \times 0.30 + \text{用户价值} \times 0.25 + (6 - \text{实施成本}) \times 0.20 + (6 - \text{维护成本}) \times 0.15 + (6 - \text{兼容风险}) \times 0.10$$

### 14.3 12 项核心议题加权优先级矩阵

| 序号 | 分析议题 | 安全收益 (30%) | 用户价值 (25%) | 实施成本 (20%↓) | 维护成本 (15%↓) | 兼容风险 (10%↓) | 综合分 | 决策分类 | 评分依据 |
| --- | --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | --- |
| 1 | **WAF 核心缺陷修复与能力完善**（修 monitor/关重复层/per-policy/11检测器/阈值灵敏度排除/统计/三端入口） | 5 | 5 | 2 | 2 | 2 | **4.55** | **P0（本轮必做）** | 默认 monitor 会误阻断属致命缺陷；暴露全部 11 检测器与排除规则直接决定 WAF 能否上线；改动收敛在 `appfirewall`/`config`/CLI/桌面端。 |
| 2 | **HTTP 协议解析与代理安全遗留修复**（S-01a/b/c、S-06a、S-08a、S-09b/c、S-22a） | 5 | 4 | 2 | 1 | 2 | **4.45** | **P0（本轮必做）** | 直接封堵 RFC 9112 请求走私与上游内存耗尽风险；修复点清晰、无额外长期维护负担。 |
| 3 | **`modules/safe` 限流与黑名单数据面加固**（修 S-12b keep-alive/H2 复检、S-12a fail-closed/淘汰、优化令牌桶清扫） | 5 | 4 | 2 | 1 | 1 | **4.55** | **P0（本轮必做）** | 长连接可绕过限流/拉黑、满表静默放行属高危安全绕过；改造成本低且零配置破坏。 |
| 4 | **真实客户端 IP 贯穿安全与日志层**（`proxy.trusted_proxies` 接入 `safe` 与 `appfirewall`） | 5 | 5 | 2 | 1 | 2 | **4.70** | **P1（近期实现）** | 已有 `trusted_proxies` 配置底座；一旦前置 CDN/SLB 即为必选项，实施成本低，仅需谨慎默认信任范围避免 IP 伪造。 |
| 5 | **代理拨号超时补齐与分阶段超时配置**（`net.Dialer{Timeout}` + location 级可配） | 3 | 4 | 1 | 1 | 1 | **4.15** | **P1（近期实现）** | 裸 `net.Dial` 挂死是明确生产隐患；补拨号超时改动极小、收益高。 |
| 6 | **黑名单 CIDR 支持与 Radix 索引替换线性扫描** | 3 | 4 | 2 | 1 | 1 | **3.95** | **P1（近期实现）** | 解决无法写 `/24` 与 IPv6 网段痛点，消除 65536 展开内存浪费与 $O(N)$ 查找瓶颈，完全兼容旧 `a-b` 语法。 |
| 7 | **缓存与管理面遗留安全收口**（S-02a、S-03a、S-13a/b、S-14a、S-15a/b、S-25a） | 4 | 3 | 2 | 1 | 2 | **3.90** | **P1（近期实现）** | 多为纵深防御与本地权限/锁加固，逐项闭环即可将 `security-and-bugfix-followup.md` 归档。 |
| 8 | **多上游负载均衡与被动故障转移（R8）** | 1 | 4 | 3 | 3 | 2 | **2.75** | **P2（中期规划）** | 扩展反向代理高可用场景的核心能力，但涉及配置扩展与连接池/健康状态维护，待安全基线稳固后推进。 |
| 9 | **ACME `dns-01` 通配符证书支持** | 2 | 3 | 3 | 4 | 1 | **2.75** | **P2（中期规划）** | 需对接多家 DNS 厂商凭证与 `libdns` 生态，长期维护成本偏高；可优先评估主流 2–3 家 DNS 提供商。 |
| 10 | **HTTP/3 (QUIC) 支持** | 1 | 3 | 4 | 4 | 2 | **2.15** | **P3（长期观察）** | 需新增 UDP 监听、QUIC 协议栈（如 `quic-go`）与重载语义适配，依赖与维护成本高，单机/内网场景非急需。 |
| 11 | **人机验证（PoW 挑战 / CAPTCHA）** | 3 | 2 | 3 | 3 | 3 | **2.75** | **暂缓** | 易破坏 API 与非浏览器客户端兼容性；待 CC 防护与真实 IP 体系成熟后再以可选开关评估。 |
| 12 | **动态防护（HTML/JS 实时加密混淆）与多进程/FastCGI/脚本语言** | 2 | 1 | 5 | 5 | 4 | **1.40** | **明确不做** | 工程与维护成本极高、易破坏前端页面与透明代理语义，严重背离轻量单二进制定位。 |

---

## 15. 演进路线图

```diagram
路线图：按可复核证据放行
阶段一已合并：依赖和基础门禁
阶段二草稿：日志 / 离线摘要 / 回归
下一门：修复跨模块失败、Windows 实机
后续选择：策略预评估、候选引擎有条件对照
```

---

## 16. 工程落地与验证

基于上述竞品调研与源码级安全审计结论，本轮在独立开发分支 `feat/maxichen-waf-security-hardening`（基线 `origin/develop` `a0183b9`）完成了从依赖演进、WAF 核心引擎重构、限流与黑名单加固、HTTP 协议请求安全修复到 CLI/桌面端全链路同步的工程交付：

### 16.1 GuardianWAF 稳定版升级（工作包 G）
- 经核查上游 `GuardianWAF/GuardianWAF` 发布记录与源码，`v0.7.0`（2026-11-08 发布，零外部依赖、MIT 许可、Go 1.26.10 兼容）修复了 `v0.6.0` 中 `Engine.Check` 忽略 `monitor`/`disabled` 模式、`cfg.RateLimit.Enabled == false` 仍启用隐式限流并调整多项安全控制和脱敏行为，并将检测器扩展至 **13 类**（新增 `crlf`、`ldapi` 并正式开放 `ssti`、`nosqli`、`smuggling`、`openredirect`、`graphql`）。
- 已独立完成 `go.mod` / `go.sum` 升级（`v0.6.0` → `v0.7.0`）并关联已有竞态、端到端回归。此段为历史记录；第二阶段未通过全量测试，见配套 WAF 报告。

### 16.2 WAF 引擎重构、策略治理与可观测性（工作包 A、B、C、D）
- **配置模型与校验**（`config/internal/model/waf.go`、`types.go`、`config/internal/validate/validate.go`、`config/internal/wafconf/write.go`）：新增 `block_threshold`、`log_threshold`、`detectors`、`multipliers`、`exclusions` 完整配置与校验，禁止根路径 `/` 一次性排除全部检测器，校验 `log_threshold < block_threshold` 及 location `appfirewall` 规则名合法性。
- **Per-Location 策略隔离与安全热重载**（`modules/appfirewall/waf.go`、`mapping.go`）：按归一化检测器集合去重构建隔离的 `policyEngines`，彻底消除跨 location 评分串扰；显式关闭与 `modules/safe` / `security.headers` 重复的上游内置层；通过引用计数保护在途请求，reload/shutdown 时等待在途请求结束后再关闭旧引擎；非法配置热重载自动保留旧引擎。
- **检测适配、日志脱敏与统计指标**（`modules/appfirewall/adapter.go`、`stats.go`、`cmd/internal/servicecmd/handlers.go`）：零拷贝只读构造检测请求（不篡改原始请求体）；安全日志新增 `event_type`、`proto`、`method`、`path`（剥离 query 防凭证泄露）、`detectors`、`score`、`mode`、`blocked`、`request_id`，`monitor` 命中升级为 `Info` 级并内置每 IP+事件类型限频防日志洪水；通过 `metrics.RegisterSection("waf", appfirewall.Snapshot)` 在 `/runtime` 暴露无高基数 WAF 运行统计。

### 16.3 限流、黑名单与 HTTP 协议安全修复（工作包 E、F）
- **S-12a**（`modules/safe/counts.go`）：Location 计数限流超容量时强制清扫过期条目并采用 fail-closed 拒绝新 IP，记录 `LocationCapacityRejected`。
- **S-12b**（`runtime/events/events.go`、`events_h2.go`）：keep-alive 与 HTTP/2 复用连接上的第 2 个及后续请求/流复检 `ConnFilter`（黑名单与全局限流）。
- **限流与 IP 一致性**（`modules/safe/limit.go`、`safe.go`、`blacklist.go`）：per-IP 令牌桶改为 30 秒节流清扫并加 100,000 桶上限防 OOM；`net/netip` 归一化统一 IPv4、IPv6 与 IPv4-mapped IPv6。
- **HTTP 协议解析加固**（`runtime/request/parse.go`、`normalize.go`、`runtime/events/events.go`、`events_h2.go`）：闭环修复 `S-01a`（多行 TE 合并与 TE/CL 冲突 400）、`S-01b`（前导 CRLF 计入 `headerLen` 并同步剥除）、`S-01c`（无 CL 非 chunked 统一清空多余 body 防 pipelining 走私）、`S-06a`（绝对 URI 统一规范化与 `*` 限 OPTIONS）、`S-08a`（multipart 缺 boundary 返回 400）、`S-22a`（H2 空正文统一跳过读取）及 `TestKeepAliveRequestIsFullyReset` 基线失败。

### 16.4 CLI、桌面端与文档全链路同步
- 新增 `fast-https config waf` / `config waf show`（支持 `--dry-run`、`--yes`、`--json`）；桌面端 `configops` 与中英双语 i18n（829 键对齐）同步暴露 `waf.block_threshold`、`waf.log_threshold`、`waf.detectors`；更新 `docs/usage.md`、`docs/feature/15-appfirewall.md`、`docs/feature/13-safe.md` 并重新生成 `fast-https.1` 与 `docs/usage.html`。

### 16.5 第一阶段性能结果（13th Gen Intel Core i7-13650HX, 23Gi RAM, Go 1.27.5）
- **微基准（`BenchmarkWAF*`）**：WAF 关闭 `1.76 ns/op`、`0 B/op`、`0 allocs/op`；WAF 开启 6 类检测器 `18.5 µs/op`、`16.5 KB/op`、`96 allocs/op`。
- **端到端 HTTP 并发（16 并发 × 600 请求 = 9,600 请求，0 错误）**：
  - WAF 关闭：`81,299.8 QPS`，平均延迟 `171.2 µs`，P95 `552.3 µs`，P99 `1.14 ms`
  - WAF 开启（6 类检测器）：`67,040.0 QPS`，平均延迟 `222.2 µs`（+51 µs），P95 `642.2 µs`，P99 `1.30 ms`
  - WAF 开启（全部 13 类检测器）：`64,719.0 QPS`，平均延迟 `228.2 µs`（+57 µs），P95 `600.6 µs`，P99 `1.13 ms`

详细设计与逐项验收证据见配套文档 [Fast-Https-WAF安全防护体系设计与建设报告.md](./Fast-Https-WAF安全防护体系设计与建设报告.md) 与 [WAF_TASK_MATRIX.md](./WAF_TASK_MATRIX.md)。

---

### 16.6 第二阶段：哪些能力值得做

**决策：保留 GuardianWAF，先把单机运维证据做成离线健康摘要；暂不启用自动调参，也不引入云服务依赖。** 历史章节保留 2026-12-24 的调研、取舍和测试；当前状态以本节为准。比较基于 2026-12-26 可见的官方资料，不用未同机测量的数据排名 CPU、RSS、吞吐或误报率。“未核实”不表示产品不支持。

**Web Server 与反向代理。** 成本以部署组件与集成复杂度衡量，不是跑分。代理访问控制也不等于应用 WAF。

| 产品及官方证据 | 定位与扩展 | 安全、排障与部署差异 | Fast-Https 取舍 |
| --- | --- | --- | --- |
| [NGINX](https://nginx.org/en/docs/) / [NGINX Plus](https://docs.nginx.com/nginx/) · [公告](https://nginx.org/en/security_advisories.html) | C 系 Web/反代，多 worker、模块；Plus 是商业版本 | ACL、限速、访问日志；WAF 另行集成；Plus 参考仪表盘和健康检查 | 借鉴代理头与文档样例；不引入 C 模块 ABI |
| [Caddy](https://caddyserver.com/docs/) · [公告](https://github.com/caddyserver/caddy/security/advisories) | Go、自动 HTTPS、Caddyfile/JSON Admin API、插件 | 配置易上手、结构化日志；第三方 WAF 需单独集成 | 参考 API 验证和代理信任；保留 JSONC 和桌面入口 |
| [Apache HTTP Server 2.4](https://httpd.apache.org/docs/2.4/) · [公告](https://httpd.apache.org/security/vulnerabilities_24.html) | C 系模块化 Web；MPM、虚拟主机、Rewrite/Proxy | 站点授权和灵活日志；配置/模块组合多 | 比较重写前后授权；不做 .htaccess 兼容 |
| [OpenResty](https://openresty.org/en/) · [发行](https://openresty.org/en/download.html) | NGINX + LuaJIT，脚本式动态治理 | 可脚本扩展策略，排障和误报取决于实现；随发行核捆绑组件 | 保留 Go 钩子；不增加热路径 Lua 运行时 |
| [HAProxy](https://www.haproxy.com/documentation/haproxy-configuration-manual/latest/) · [分支维护状态](https://www.haproxy.org/bugs/) | 负载均衡，ACL、stick table、健康检查；参考手册含 Enterprise | 需明确配置资源预算、作用域和版本差异 | 学习有界限流与健康检查；不做通用表达式引擎 |
| [Traefik Proxy](https://doc.traefik.io/traefik/) · [公告](https://github.com/traefik/traefik/security/advisories) | Go 云原生入口，providers、routers、middleware | 服务发现与标签降低云侧配置成本；云原生非单机必需 | 借鉴中间件顺序与身份头治理；不做 Kubernetes 控制面 |
| [Envoy](https://www.envoyproxy.io/docs/envoy/latest/) · [公告](https://github.com/envoyproxy/envoy/security/advisories) | C++ L4/L7，过滤器、监听器、集群、xDS | 指标和过滤器扩展；跨服务控制面增加部署面；所链接文档为预发行 | 借鉴失效策略、资源预算；不做 xDS 网格 |
| [LiteSpeed](https://docs.litespeedtech.com/lsws/) / [OpenLiteSpeed](https://docs.openlitespeed.org/) | 主机托管、管理界面和缓存生态；不将商用能力外推为开源功能 | 控制台便于站点管理；PHP/LSCache 场景与本轮不同 | 借鉴桌面诊断；不复制 PHP 托管栈 |

**WAF。** 规则库、嵌入式引擎、独立网关和托管平台部署层不同。配置可调不代表误报率低。

| 产品及官方证据 | 架构、部署与扩展 | 处置、可观测性与更新 | Fast-Https 取舍 |
| --- | --- | --- | --- |
| [雷池 SafeLine](https://github.com/chaitin/SafeLine) | 独立自托管 WAF/反代，与 Go 内嵌形态不同 | 站点与事件界面；以目标发行版本为准，不推断闭源算法 | 借鉴短路径运维；不做多容器或页面混淆 |
| [GuardianWAF](https://github.com/guardianwaf/guardianwaf/releases/tag/v0.7.0) · [公告](https://github.com/guardianwaf/guardianwaf/security/advisories) | Go 可嵌入/独立，Fast-Https 固定集成 v0.7.0 | 13 检测器；模式、隔离、日志限频由项目适配；公告空不代表无缺陷 | 保留；先做可观测与真实测试，不按规则数换引擎 |
| [Coraza](https://coraza.io/docs/) · [公告](https://github.com/corazawaf/coraza/security/advisories) | Go + SecLang，可配 CRS，需适配正文及连接器 | 事务、规则、排除与审计；配置成本和运行开销未同机测量 | 保留候选；分别锁定引擎和规则版本 |
| [ModSecurity](https://github.com/owasp-modsecurity/ModSecurity) + [OWASP CRS](https://coreruleset.org/docs/) | 原生引擎、连接器及可独立更新的规则库 | 评分、事务、调优；[引擎](https://github.com/owasp-modsecurity/ModSecurity/security/advisories)与[规则](https://github.com/coreruleset/coreruleset/security/advisories)分别修补 | 借鉴误报治理；不增加必需的 C/C++ 依赖 |
| [NAXSI](https://github.com/wargio/naxsi) | NGINX 模块，按检测和白名单规则配置 | 安装随 NGINX 生命周期；核目标分支及模块匹配 | 借鉴最小排除；不移植模块 |
| [BunkerWeb](https://docs.bunkerweb.io/latest/) · [公告](https://github.com/bunkerity/bunkerweb/security/advisories) | 安全代理，可按部署模式配置插件和管理组件 | 策略和日志按实际部署；对外报告另审隐私 | 借鉴检查提示；不引入共享遥测 |
| [Cloudflare WAF](https://developers.cloudflare.com/waf/) · [Analytics](https://developers.cloudflare.com/waf/analytics/) | 云边缘、托管或自定义规则、套餐差异 | 事件与分析看板；边缘过滤不代表单机能力 | 借鉴事件解释；不承诺全球边缘或多点 DDoS 能力 |
| [AWS WAF](https://docs.aws.amazon.com/waf/latest/developerguide/what-is-aws-waf.html) · [调优](https://docs.aws.amazon.com/waf/latest/developerguide/web-acl-testing.html) | 与云服务关联，Web ACL 和托管/自定义规则 | 观察、日志与采样用于调优；容量及费用取决于云部署 | 借鉴先观察再执行；不需要云凭据或控制面 |
| [F5 Distributed Cloud WAAP](https://docs.f5.com/distributed-cloud/workspaces/web-app-and-api-protection/) | 商业 Web/API 安全平台；不与 NGINX Plus 或 BIG-IP SKU 混用 | 按官方服务文档核实监控、策略和部署 | 借鉴诊断报告；不推断内部检测方法 |

共同问题不是缺少看板，而是如何把判断做成可复核的证据。Cloudflare 的分析和 AWS 的调优依赖对应服务；Coraza/CRS 支持本地，但须同时锁定引擎、规则和连接器。Fast-Https 的可证差异是组合方式：同一 Go 进程内暴露 WAF 快照、提供脱敏审计，配已有 CLI/桌面入口；离线开发工具只抽取固定字段。不声称只有 Fast-Https 能离线诊断。

| 候选 | 用户价值 | 成本和隐私 | 决定 |
| --- | --- | --- | --- |
| 本地安全健康摘要 | 高：用一份快照区分关闭、观察、执行和未知 | 低：Go 标准库，不采请求 | **已交付开发工具**，不新增正式 CLI 或桌面控制项 |
| 可解释性 | 高：区分命中、观察和真正阻断 | 已有得分、检测器、blocked，须防隐私扩散 | **部分支持**；只完善日志与状态，不在 403 暴露规则 |
| 配置影响预评估 | 高：降低切换误报 | 中高：需锁定版本和合成语料 | 计划；不默认存生产样本 |
| 内置安全自检 | 中：减少排障 | 中：需要清晰责任与安全运行边界 | 延后；只考虑良性本地不变量，不对外扫描 |
| 轻量资源保护 | 高：预算清晰 | 高：须按协议和组件分别控制 | 计划；不允许静默降级 |
| 策略治理 | 中高：可审计和回退 | 高：三端一致、权限与事务 | 计划；不由离线摘要替代 |

### 16.7 技术演进与 GuardianWAF 决策

- **已核**：产品常量 V1.7.1；GuardianWAF v0.7.0 最新公开 Release 发布于 2026-11-08。公告页未列公告，Issues 接口查询只见 #6 仪表盘求助，不视作漏洞为零或维护承诺。实际 monitor 由 Fast-Https 的 Allowed 保证，不能以纯上游 Check 推断。
- **落地**：37312d1 修日志路径，0f2f113 提供健康摘要研发工具，f4521e4 增良性语料，d33805d 收紧 Go/x/net 依赖。主程序和桌面入口无新配置。
- **下一评审门**：先与静态、代理、CLI 和 server 的负责人确认全量测试失败，补生产型语料与 Windows 实机；只有覆盖、误报、资源或上游维护触发门槛，才做 Coraza + 固定 CRS 版本的同机验证。保持单二进制；不把历史跑分写成本轮或竞品数据。


```heatchart
```

## 17. 参考文献和证据索引

### 17.1 外部标准、官方文档与开源仓库（统一访问日期：2026-12-24）

1. **NGINX Open Source 官方发布与下载**（Stable `1.30.x` / Mainline `1.31.x`）：https://nginx.org/en/download.html （访问日期：2026-12-24）
2. **F5 NGINX Plus 产品与版本生命周期**（LTS / CR）：https://docs.nginx.com/nginx/releases/ （访问日期：2026-12-24）
3. **F5 WAF for NGINX（原 NGINX App Protect WAF）官方文档**（V4 / V5）：https://docs.nginx.com/nginx-app-protect-waf/ （访问日期：2026-12-24）
4. **Caddy v2 官方文档**（Automatic HTTPS、JSON Admin API、架构）：https://caddyserver.com/docs/ （访问日期：2026-12-24）
5. **Caddy GitHub 仓库与发布页**（`caddyserver/caddy` v2）：https://github.com/caddyserver/caddy/releases （访问日期：2026-12-24）
6. **Coraza Caddy 插件仓库**（`corazawaf/coraza-caddy` v2）：https://github.com/corazawaf/coraza-caddy （访问日期：2026-12-24）
7. **长亭雷池 SafeLine GitHub 仓库**（`chaitin/SafeLine`，`v9.4.x` 系列）：https://github.com/chaitin/SafeLine （访问日期：2026-12-24）
8. **长亭雷池 SafeLine 社区版官网与帮助文档**：https://waf-ce.chaitin.cn/ 与 https://docs.waf-ce.chaitin.cn/ （访问日期：2026-12-24）
9. **GuardianWAF GitHub 仓库**（`GuardianWAF/GuardianWAF`，初审 v0.6.0，随后升级至 v0.7.0）：https://github.com/GuardianWAF/GuardianWAF （访问日期：2026-12-24）
10. **OWASP Coraza WAF 官网与仓库**（`corazawaf/coraza` v3）：https://coraza.io/ 与 https://github.com/corazawaf/coraza （访问日期：2026-12-24）
11. **OWASP Core Rule Set (CRS) v4 官方文档与仓库**：https://coreruleset.org/ 与 https://github.com/coreruleset/coreruleset （访问日期：2026-12-24）
12. **OWASP ModSecurity v3 (`libmodsecurity`) 仓库**（`owasp-modsecurity/ModSecurity`，近期如 `v3.0.18`）：https://github.com/owasp-modsecurity/ModSecurity （访问日期：2026-12-24）
13. **OpenResty 官方网站**：https://openresty.org/ （访问日期：2026-12-24）
14. **Traefik 官方文档与插件生态**：https://doc.traefik.io/traefik/ （访问日期：2026-12-24）
15. **HAProxy 官方文档**（Stick Tables 与 L4/L7 代理）：https://www.haproxy.org/ （访问日期：2026-12-24）
16. **IETF RFC 9110 — HTTP Semantics**（2022-06）：https://datatracker.ietf.org/doc/html/rfc9110 （访问日期：2026-12-24）
17. **IETF RFC 9112 — HTTP/1.1**（§6.3 消息体长度与防请求走私，2022-06）：https://datatracker.ietf.org/doc/html/rfc9112 （访问日期：2026-12-24）
18. **IETF RFC 9113 — HTTP/2**（2022-06）：https://datatracker.ietf.org/doc/html/rfc9113 （访问日期：2026-12-24）
19. **OWASP Top 10**（A03:2021 Injection / A04:2021 Insecure Design）与 **OWASP HTTP Request Smuggling**：https://owasp.org/www-project-top-ten/ 与 https://owasp.org/www-community/attacks/HTTP_Request_Smuggling （访问日期：2026-12-24）

### 17.2 Fast-Https 仓库内源码与文档证据索引

- 仓库规范与设计：[AGENT.md](file:///home/user/projects/golangproject/Fast-Https/AGENT.md)、[README.md](file:///home/user/projects/golangproject/Fast-Https/README.md)、[docs/architecture-map.md](file:///home/user/projects/golangproject/Fast-Https/docs/architecture-map.md)、[docs/product-design-latest.md](file:///home/user/projects/golangproject/Fast-Https/docs/product-design-latest.md)、[docs/nginx-core-gap.md](file:///home/user/projects/golangproject/Fast-Https/docs/nginx-core-gap.md)
- 安全与 WAF 文档：[docs/feature/13-safe.md](file:///home/user/projects/golangproject/Fast-Https/docs/feature/13-safe.md)、[docs/feature/15-appfirewall.md](file:///home/user/projects/golangproject/Fast-Https/docs/feature/15-appfirewall.md)、[docs/develop/archive/guardianwaf-adoption.md](file:///home/user/projects/golangproject/Fast-Https/docs/develop/archive/guardianwaf-adoption.md)、[docs/develop/plans/security-and-bugfix-followup.md](file:///home/user/projects/golangproject/Fast-Https/docs/develop/plans/security-and-bugfix-followup.md)
- 核心源码证据：
  - 依赖声明：[go.mod](file:///home/user/projects/golangproject/Fast-Https/go.mod)
  - 钩子装配：[cmd/internal/servicecmd/handlers.go](file:///home/user/projects/golangproject/Fast-Https/cmd/internal/servicecmd/handlers.go)
  - 应用防火墙：[modules/appfirewall/waf.go](file:///home/user/projects/golangproject/Fast-Https/modules/appfirewall/waf.go)、[modules/appfirewall/mapping.go](file:///home/user/projects/golangproject/Fast-Https/modules/appfirewall/mapping.go)、[modules/appfirewall/adapter.go](file:///home/user/projects/golangproject/Fast-Https/modules/appfirewall/adapter.go)
  - 限流与黑名单：[modules/safe/safe.go](file:///home/user/projects/golangproject/Fast-Https/modules/safe/safe.go)、[modules/safe/blacklist.go](file:///home/user/projects/golangproject/Fast-Https/modules/safe/blacklist.go)、[modules/safe/limit.go](file:///home/user/projects/golangproject/Fast-Https/modules/safe/limit.go)、[modules/safe/counts.go](file:///home/user/projects/golangproject/Fast-Https/modules/safe/counts.go)
  - 事件循环与解析：[runtime/events/events.go](file:///home/user/projects/golangproject/Fast-Https/runtime/events/events.go)、[runtime/events/events_h2.go](file:///home/user/projects/golangproject/Fast-Https/runtime/events/events_h2.go)、[runtime/request/parse.go](file:///home/user/projects/golangproject/Fast-Https/runtime/request/parse.go)、[runtime/request/normalize.go](file:///home/user/projects/golangproject/Fast-Https/runtime/request/normalize.go)
  - 代理、静态与证书：[modules/proxy/event_proxy.go](file:///home/user/projects/golangproject/Fast-Https/modules/proxy/event_proxy.go)、[modules/proxy/tls.go](file:///home/user/projects/golangproject/Fast-Https/modules/proxy/tls.go)、[modules/static/static.go](file:///home/user/projects/golangproject/Fast-Https/modules/static/static.go)、[modules/certmanager/manager.go](file:///home/user/projects/golangproject/Fast-Https/modules/certmanager/manager.go)
