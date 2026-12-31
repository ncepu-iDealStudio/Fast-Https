# Fast-Https 竞品调研报告

> **文档定位**：本文是 Fast-Https 项目的唯一正式竞品调研技术文档，采用长期累计维护模式，围绕“竞品优势 → Fast-Https 现状不足 → 引入方案 → 实际效果”展开。当前对应基线：`ncepu-iDealStudio/Fast-Https` `develop`（2026-12-31）。

## 核心竞品改进案例总览（统一结构）

### 运行时生效配置摘要（`server.config_sha256`）

**参考竞品：** Caddy `v2.11.9`（[Caddy Admin API](https://caddyserver.com/docs/api)）、NGINX `1.31.11`（[Controlling NGINX](https://nginx.org/en/docs/control.html)）。

**竞品优势：** Caddy 提供 `GET /config/` 直接查询进程内存中当前生效的配置，避免磁盘配置与内存运行状态脱节；NGINX 重载失败时保留旧配置继续服务。

**原有不足：** 磁盘配置修改或热重载失败后，Fast-Https `/runtime` 快照仅提供 `config_generation` 与 `waf.mode`，运维人员难以一眼判断内存实际生效的是哪一版完整配置。

**引入方案：** 在 `config/internal/model/digest.go` 实现内存有效配置的脱敏规范化 SHA-256 摘要（排除 Basic Auth 密码、ACME EAB 密钥、证书私钥路径与敏感代理头），经 `runtime/metrics` 暴露只读 `server.config_sha256`；仅在启动就绪与热重载成功时更新，重载失败保留旧摘要，业务请求热路径零开销。

**实际效果：** 基准计算开销 `7,912 ns/op`；在真实 Linux 服务进程两轮四阶段（`A_monitor → B_enforce → C_invalid 保留 B → D_restore`）端到端测试中，合法更新摘要由 `b3e4a011...` 切换为 `c8db7df2...`，非法配置被 CLI 预检与直接 `SIGINT` 双层拒绝且保留 `c8db7df2...`，恢复原配置后精确还原 `b3e4a011...`。

**相关源码：** `config/internal/model/digest.go`、`config/api.go`、`runtime/metrics/state.go`、`runtime/metrics/snapshot.go`、`runtime/server/server.go`、`tests/client_test/waf_reload_e2e_test.go`。

**状态：** 已实现。

### 请求追踪标识与安全事件关联（`security.request_id_header`）

**参考竞品：** 雷池 SafeLine（[chaitin/SafeLine](https://github.com/chaitin/SafeLine)）。

**竞品优势：** 拦截响应与攻击事件日志共享唯一事件编号，便于排查 403 来源与误报复核。

**原有不足：** Fast-Https `safe.log` 虽记录 WAF 内部 `request_id`，但 HTTP 响应头未回传，且 `modules/safe` 路由限流与 `access.log` 未共享同一请求 ID，首次部署用户收到 403/405/429 后需手工按时间窗比对多路日志。

**引入方案：** 在顶层 `security` 段新增可选开关 `request_id_header`（默认 `false` 保持向后兼容）；每条进入 `EventHandler` 的 HTTP/1.1 与 HTTP/2 请求由服务端独立生成 `crypto/rand` UUID v4（不信任客户端伪造头），响应出口经 `response.ReplaceHeaderFold` 大小写无关覆盖 `X-Request-ID` 防止上游或缓存泄露旧标识，并贯通 WAF `safe.log`、`modules/safe` 拒绝日志与 `access.log`，直接复用 `tools/wafhealth --request-id` 离线定位；同时明确建连阶段黑名单/限流与解析阶段 413/431 无法生成 ID 的边界。

**实际效果：** 覆盖开关关闭兼容、H1/H2、防客户端伪造、覆盖上游旧头、405、内部改写、WAF `enforce`/`monitor` 与 16 并发唯一性全部 `-race` 通过；403 响应头 `X-Request-ID` 直接输入 `go run ./tools/wafhealth --request-id <ID> < safe.log` 可秒级输出裁决与检测器归属。

**相关源码：** `config/internal/model/security.go`、`core/event.go`、`runtime/response/security.go`、`runtime/events/events.go`、`runtime/events/events_h2.go`、`modules/appfirewall/waf.go`、`modules/safe/safe.go`、`runtime/dynlog/dynlog.go`、`modules/appfirewall/request_id_correlation_test.go`。

**状态：** 已实现。

### 安全日志限频每窗口单次清理优化

**参考竞品：** 高并发网关安全日志限频与有界内存保护工程实践。

**竞品优势：** 避免安全日志限频表在满槽后随每次请求重复全表扫描导致延迟抖动。

**原有不足：** 原有 4,096 槽限频表满槽后在每次裁决时触发全表扫描。

**引入方案：** 限制同一秒窗口至多执行一次过期槽回收，仍满时仅抑制新键日志而不改变 WAF 裁决。

**实际效果：** 同机微基准满表已有键中位数由 `36,521 ns/op` 降至 `56.17 ns/op`（`0 B/op`），原始逐轮数据见 [`benchmark-data/waf-log-window-20261229.csv`](./benchmark-data/waf-log-window-20261229.csv)。

**相关源码：** `modules/appfirewall/stats.go`、`modules/appfirewall/log_window_test.go`。

**状态：** 已实现。

### 首次部署安全引导与离线事件分类汇总

**参考竞品：** Caddy 默认安全体验、雷池 SafeLine 事件统计面板。

**竞品优势：** 降低新用户首次开启防护的门槛，快速查看各类安全事件汇总。

**原有不足：** 当前缺少 `monitor` 观察期一键模板，且 `tools/wafhealth` 仅支持单快照和单 `request_id` 查询。

**引入方案：** 待评估在 CLI 提供 `monitor` 观察期预设模板，并在 `tools/wafhealth` 扩展 `--summary` 离线分类统计（不侵入服务端热路径）。

**实际效果：** 待评估阶段，尚未编码实现。

**相关源码：** `tools/wafhealth/`、`cmd/internal/configcmd/`。

**状态：** 待评估。

> **关于“雷神”的核实说明**：项目组会指定 WAF 参考对象为“雷池 SafeLine”（`chaitin/SafeLine`）；“雷神”尚未确认唯一官方产品或仓库身份，继续单独保留待核，不与雷池混同。

---

| 文档属性 | 内容 |
| --- | --- |
| 作者 | 马曦晨（GoLang-King） |
| 项目名称 | Fast-Https |
| 文档版本 | v2.0 |
| 更新日期 | 2026-12-29 |
| 调研日期 | 2026-12-29 |
| 代码基线 | `develop` 分支 Commit `91c5397`（Go 1.27.5 / 主程序版本 v1.7.1） |
| 证据分级规范 | `[已通过源码验证]` `[已通过实际测试验证]` `[来自官方资料]` `[尚待验证]` `[未来技术建议]` |

---

## 1. 执行摘要

本报告基于 2026-12-29 的调研基线，将 Fast-Https（`develop` `91c5397`）与 **6 款主流 Web 服务器/反向代理**（Nginx 开源版与 NGINX Plus、Caddy v2、Apache HTTP Server 2.4.x、Traefik v3、HAProxy 3.x、Envoy 1.3x+）以及 **7 款主流 WAF/安全防护产品**（SafeLine 雷池、ModSecurity v3、OWASP CRS v4、Coraza WAF v3、GuardianWAF v0.7.0、CrowdSec、BunkerWeb）进行系统性对比，旨在明确 Fast-Https 的真实能力边界、差异化竞争优势、当前工程缺口以及下一阶段的技术演进优先级。

### 核心调研结论

1. **Fast-Https 的真实工程成熟度已显著超越早期“极简静态服务器”定位**：通过核查 `91c5397` 源码，Fast-Https 已具备单二进制部署、JSONC 配置、HTTP/1.1 自研解析 + `golang.org/x/net/http2`（含静态流式写出）、弱 ETag 与 RFC 9110 条件请求优先级、多上游负载均衡（平滑加权轮询/最少连接/IP Hash）与单探测半开被动熔断、只读主动健康探测、TLS 版本/安全密码套件约束（`ssl_protocols`/`ssl_ciphers`）、受信代理真实客户端 IP 还原（`real_ip_header`/`set_real_ip_from`）、带 Vary 变体隔离与 `singleflight` 防击穿及按区 LRU 淘汰的代理缓存、301/302/307/308 重定向、内置 ACME（`http-01`/`tls-alpn-01`）自动签发与热替换、内嵌零外部依赖 WAF（GuardianWAF v0.7.0，13 类检测器、per-location 策略隔离与 UTF-8 256B 安全日志脱敏）、原生 Fuzz 测试、CLI 配置事务与版本回滚、Wails v3 + Vue 3 桌面管理端、独立 Monitor 进程以及带历史趋势/故障中心/计划维护/受控调节的智能运维 Agent `[已通过源码验证]`。
2. **差异化定位清晰，避免与全功能网关正面内卷**：在轻量单机站点、内网/边缘反向代理、Windows/Linux 混合桌面运维及中小企业“开箱即安全”场景下，Fast-Https 将“单二进制服务器 + 内置 ACME + 嵌入式零依赖 WAF + 配置事务回滚 + 原生桌面 GUI + 独立可观测/智能运维 Agent”整合为单一低门槛交付形态，这是传统 Nginx/Apache/HAProxy/Envoy 以及重容器编排型 WAF（如雷池、BunkerWeb）未直接覆盖的组合生态位 `[已通过源码验证]` `[来自官方资料]`。
3. **关键能力缺口依然客观存在**：与头部竞品相比，Fast-Https 在 **HTTP/3（QUIC）**、**主动健康检查与自动摘除选路的闭环联动**、**ACME DNS-01 通配符证书**、**自定义 WAF 规则语言/Bot 挑战防护**、**上游 HTTPS 证书默认校验与按 location 代理超时配置**、**gRPC/FastCGI 协议支持**以及**Windows 信号级热重载**方面存在明确缺口 `[已通过源码验证]`。
4. **演进策略建议**：不盲目追求复刻 Nginx 全量模块生态或重写多进程模型，而是围绕“**可靠边缘代理 + 内置低误报安全 + 事务化可回滚运维**”三条主线推进。P0 优先补齐主动健康检查联动选路/熔断、ACME DNS-01 插件化、WAF 自定义规则/Bot 防护与上游 HTTPS 严格校验；P1 推进 HTTP/3（QUIC）、按 location 代理超时与更完整的 Prometheus 指标暴露；P2 评估 gRPC 代理与二进制热升级 `[未来技术建议]`。

---

## 2. 项目定位与调研目标

### 2.1 Fast-Https 项目定位

Fast-Https 是一款基于 Go 语言开发的开源（GPL-2.0）轻量级 Web 服务器与反向代理软件，已加入 openEuler 社区（`src-openeuler/fast-https`）`[来自官方资料]` `[已通过源码验证]`。其核心设计哲学可概括为四点：

- **零外部运行时依赖的单二进制交付**：HTTP/1.1 解析与响应写出自研，HTTP/2 复用 `golang.org/x/net/http2`，TLS 复用 Go 标准库，WAF 嵌入纯 Go 的 GuardianWAF v0.7.0，无需 Nginx 动态模块、OpenSSL 外部动态库或容器多组件编排即可运行 `[已通过源码验证]`。
- **结构化 JSONC 配置与受控事务运维**：以 `fast-https.json` + `conf.d/*.json` 描述站点，提供 CLI 事务引擎（校验、候选树克隆、备份、原子切换、reload 强验证、失败补偿、版本 diff 与回滚），降低手工改配置导致线上事故的风险 `[已通过源码验证]`。
- **内置安全默认开启**：出厂默认附带安全响应头、限流/黑名单、受信代理真实 IP 提取、嵌入式 WAF（默认 `monitor` 模式）及 ACME 自动证书签发 `[已通过源码验证]`。
- **全链路本地可观测与桌面化管理**：通过解耦的 `GET 127.0.0.1:9088/runtime` 接口，向上支撑独立 Monitor、独立 SQLite 智能运维 Agent 与 Wails v3 + Vue 3 桌面管理端，且数据面与控制面严格隔离 `[已通过源码验证]`。

### 2.2 本次调研目标

1. **全景摸底**：截至 2026-12-29，核实 6 款主流 Web 服务器与 7 款主流 WAF/安全产品的最新版本、架构特点、开源/商业边界与核心优劣势。
2. **客观对标**：以 Fast-Https `develop` (`91c5397`) 真实源码为准绳（纠正旧文档中已过时的限制描述），从架构、功能、安全、性能边界四个维度建立可复核的对比矩阵。
3. **战略输出**：沉淀 Fast-Https 的真实差异化优势、当前缺口清单、技术选型指引、P0/P1/P2 优先级加权评分矩阵、分阶段演进路线图及实现成本/风险评估。

---

## 3. 调研方法与资料来源

### 3.1 调研方法与验证原则

- **源码优先核验**：对 Fast-Https 的全部能力描述，均通过直接阅读 `91c5397` 仓库源码（`config/`、`runtime/`、`modules/`、`management/`、`monitor/`、`agent/`、`desktop/`、`tools/wafhealth/` 及对应单元测试/Fuzz 测试）确认，避免直接沿用尚未同步的旧版文档结论。
- **官方信源交叉核实**：所有竞品版本、协议支持、许可证与商业特性边界均在 2026-12-29 检索各项目官方文档、GitHub Releases 与安全公告，严格区分开源核心能力、第三方插件能力与商业订阅能力。
- **拒绝失真对比**：不引用未经同环境、同配置、同压测工具复现的第三方“跨产品跑分榜单”；不虚构 GitHub Star 数量或宣称性能全面领先 C/C++ 竞品。

### 3.2 证据分类标签定义

本报告对所有涉及 Fast-Https 的事实与建议统一标注以下五类证据标签：

| 证据标签 | 含义与适用范围 |
| --- | --- |
| `[已通过源码验证]` | 已在 Fast-Https `develop` (`91c5397`) 源码文件、构建配置或测试代码中直接核实的实现事实。 |
| `[已通过实际测试验证]` | 在仓库内已有对应自动化单元测试、E2E 测试、Fuzz 测试或经文档明确记录的实测基线支撑。 |
| `[来自官方资料]` | 来自 Fast-Https 官方仓库文档或各竞品官网、官方文档、GitHub Releases、安全公告的公开信息。 |
| `[尚待验证]` | 存在理论推导或架构预期，但尚未在统一硬件环境下完成受控对比压测或生产级大规模验证的结论。 |
| `[未来技术建议]` | 基于竞品对标与缺口分析提出的演进方向、优先级排序与实施建议，尚未在当前源码中落地。 |

---

## 4. Web 服务器竞品分析

本节调研 6 款具有代表性的 Web 服务器与反向代理产品，统一核查截至 2026-12-29 的版本演进与核心能力边界 `[来自官方资料]`。

### 4.1 Nginx（开源版与 NGINX Plus）

- **版本与许可（2026-12-29 核查）**：Mainline 分支 `nginx-1.31.11`、Stable 分支 `nginx-1.30.9`（2026 年 12 月发布）；开源版采用 BSD 2-Clause 许可，商业版 NGINX Plus 由 F5 提供商业订阅 `[来自官方资料]` [1][2]。
- **核心架构**：C 语言编写，Master + 多 Worker 非阻塞事件驱动（epoll/kqueue）模型，配合共享内存区（Shared Memory Zone）实现跨 Worker 限流、缓存索引与会话状态共享。
- **核心能力与开源/商业边界**：
  - **开源版已具备**：HTTP/1.1、HTTP/2、原生 HTTP/3（QUIC，`listen ... quic reuseport`）、TLS 1.3 与 ECH（Encrypted ClientHello）、反向代理与多上游负载均衡（RR/Weighted/Least Conn/IP Hash）、被动健康检查（`max_fails`/`fail_timeout`）、FastCGI/uWSGI/gRPC/TCP/UDP 代理、丰富的 `rewrite`/`map`/`if` 配置语言及动态模块生态 `[来自官方资料]` [1][2]。
  - **NGINX Plus 专属商业能力**：主动健康检查（Active Health Checks）、零停机动态配置 API（无需 reload）、高级 Sticky 会话保持、原生 JWT 认证、内置实时监控面板（Live Activity Monitoring）与官方企业级 SLA 支持 `[来自官方资料]` [3][4]。
- **短板与痛点**：默认不包含 ACME 自动证书管理（通常依赖 Certbot 或外部脚本）；原生无内嵌 WAF（需编译 `ModSecurity-nginx` 或采购 F5 NGINX App Protect）；复杂配置缺乏事务化回滚与原生桌面 GUI。

### 4.2 Caddy v2

- **版本与许可（2026-12-29 核查）**：`v2.11.x` 稳定系列；Go 语言编写，采用 Apache-2.0 许可 `[来自官方资料]` [5][6]。
- **核心架构**：模块化插件注册架构（`caddy` 核心 + 可裁剪模块），支持 JSON 原生配置与声明式 `Caddyfile` 适配器，内置 REST Admin API 实现零停机动态配置重载。
- **核心能力**：
  - **Automatic HTTPS 标杆**：依托 `certmagic`（Fast-Https 的 ACME 底层亦复用了该库），开箱即自动申请/续期 Let's Encrypt / ZeroSSL 证书，内网域名自动签发本地 CA 证书并自动 HTTP→HTTPS 跳转 `[来自官方资料]` [5]。
  - **默认 HTTP/3**：所有 HTTPS 站点默认同时提供 HTTP/1.1、HTTP/2 与 HTTP/3（QUIC）`[来自官方资料]` [6]。
  - **生态扩展**：通过 `xcaddy` 编译集成丰富插件（如 `coraza-caddy` WAF、各类 DNS-01 提供商、限流、认证等）。
- **短板与痛点**：官方发行版不包含内嵌 WAF（需自行通过 `xcaddy` 构建 Coraza 等第三方插件）；无原生桌面端 GUI 或内置故障诊断/受控运维 Agent；配置变更默认依赖 Admin API 或手工文件，缺少开箱即用的本地多版本配置事务与回滚审计 UI。

### 4.3 Apache HTTP Server（2.4.x）

- **版本与许可（2026-12-29 核查）**：2.4 稳定线最新 GA 版本 `2.4.72`；C 语言编写，Apache-2.0 许可 `[来自官方资料]` [7]。
- **核心架构**：高度模块化的 MPM（Multi-Processing Module）架构（`event` / `worker` / `prefork`），支持通过 `.htaccess` 进行目录级动态配置覆盖。
- **核心能力**：极其成熟的模块生态（`mod_ssl`、`mod_http2`、`mod_proxy`、`mod_rewrite`、`mod_md` 自动 ACME 证书、`mod_security2` 传统集成等），在传统虚拟主机与企业遗留系统（尤其是 PHP/CGI 生态）中兼容性无可替代 `[来自官方资料]` [7][8]。
- **短板与痛点**：核心架构围绕 TCP 设计，官方 2.4 主线至今**无生产级原生 HTTP/3（QUIC）支持**（`mod_http3` 仍处于实验/非主线状态，生产通常需前置 Nginx/Caddy/CDN 终止 QUIC）`[来自官方资料]` [8]；高并发内存占用与配置复杂度相对较高，现代云原生/单二进制轻量化运维体验不及 Go 系产品。

### 4.4 Traefik v3

- **版本与许可（2026-12-29 核查）**：`v3.8.x` 系列；Go 语言编写，社区版采用 MIT 许可，商业版 Traefik Enterprise / Hub 提供企业特性 `[来自官方资料]` [9]。
- **核心架构**：云原生动态边缘路由器（Edge Router），以 Provider（Docker、Kubernetes Ingress/Gateway API、Consul、Etcd 等）自动发现服务并实时刷新路由表，无需手工 `reload`。
- **核心能力**：原生支持 HTTP/1.1、HTTP/2、HTTP/3（QUIC）、TCP/UDP/gRPC 代理、自动 ACME 证书（含海量 DNS-01 提供商）、Kubernetes Gateway API 完整控制器、内置只读 Web Dashboard、Middleware 中间件链与 Yaegi/Wasm 插件系统 `[来自官方资料]` [9][10]。
- **短板与痛点**：定位偏向容器与 K8s 动态网关，**不适合直接作为静态文件服务器**；自带 Dashboard 仅为只读展示而非配置管理界面；原生无深度语义/分词型 WAF 引擎（需依赖外部插件或商业方案）；在传统单机/Windows 静态+代理混合场景下配置心智负担较重。

### 4.5 HAProxy（3.x）

- **版本与许可（2026-12-29 核查）**：`3.0 LTS`（5 年维护）、`3.1` 短期稳定版、`3.2 LTS`；C 语言编写，核心采用 GPL-2.0+（部分头文件 LGPL-2.1），另提供商业版 HAProxy Enterprise `[来自官方资料]` [11][12]。
- **核心架构**：极致优化的单进程多线程事件驱动引擎，面向高吞吐 L4/L7 负载均衡设计。
- **核心能力**：业界顶级的 L4/L7 负载均衡算法、细粒度主动/被动健康检查、Stick Tables（高性能限流、连接跟踪与 DDoS 缓解）、生产级 QUIC/HTTP/3（3.1 增加 QUIC Initial 包 ACL 过滤，3.2 优化 QUIC 性能并引入实验性原生 ACME 支持与自动 CPU 绑定）、内置实时统计页与 Runtime API `[来自官方资料]` [11][12]。
- **短板与痛点**：**定位为纯负载均衡/反向代理，不提供静态文件托管能力**；ACL 与配置语法专业度高，学习曲线陡峭；开源版无内嵌 WAF（需通过 SPOE 协议对接 Coraza-SPOA 或采购企业版 WAF 模块）；Windows 并非其生产目标平台。

### 4.6 Envoy（1.3x+）

- **版本与许可（2026-12-29 核查）**：1.32–1.35 分支已结束生命周期（EOL），当前活跃稳定/扩展维护分支为 `v1.38` / `v1.39` / `v1.40` 系列；C++ 编写，CNCF 毕业项目，Apache-2.0 许可 `[来自官方资料]` [13]。
- **核心架构**：面向云原生与 Service Mesh（Istio、Envoy Gateway）设计的高性能 L4/L7 代理，以 **xDS（Delta xDS / On-Demand xDS）动态控制面协议**为核心，支持 Proxy-Wasm（V8 运行时）与新引入的 Dynamic Modules 扩展机制 `[来自官方资料]` [13][14]。
- **核心能力**：成熟的 HTTP/1.1、HTTP/2、HTTP/3（基于 Google QUICHE）、原生 gRPC 代理与转码、高级熔断/重试/离群点检测（Outlier Detection）、深度分布式追踪（OpenTelemetry）与 Prometheus 指标体系 `[来自官方资料]` [13]。
- **短板与痛点**：静态 YAML 配置极其冗长，设计初衷是由控制面动态下发，**极不适合手工单机运维**；不提供原生静态站点托管、开箱 ACME 向导或桌面端管理界面；WAF 需通过 `coraza-proxy-wasm` 等外部 Wasm 模块集成，部署与调优门槛高。

---

## 5. WAF 产品竞品分析

本节调研 7 款主流开源/商业 WAF 与应用安全防护产品，核查截至 2026-12-29 的检测引擎原理、版本演进与生态集成方式 `[来自官方资料]`。

### 5.1 SafeLine 雷池（社区版 / 专业版 / 企业版）

- **版本与许可（2026-12-29 核查）**：迭代至 `9.x` 系列；由长亭科技开发，采用 Open-Core 模式——GitHub 公开核心代码基于 **GPL-3.0** 许可，提供免费个人/社区版（对防护应用数等有限制），并按 Lite/Pro/Ultimate（专业/企业版）商业订阅解锁高级能力 `[来自官方资料]` [15][16]。
- **核心机制与优势**：以自研**智能语义分析引擎**替代传统脆弱的正则黑名单，对 SQLi、XSS、RCE、SSRF、XXE 等攻击进行上下文词法/语法级还原，显著降低误报率并提升 0-day 检出率；提供审计/均衡/严格多档防护模式、高频 CC/Bot 人机校验（Challenge）、可视化 Web 管理控制台及一键 Docker Compose 部署 `[来自官方资料]` [15]。
- **开源/商业边界与局限**：多节点主从同步、高级 GEO 封禁、商业威胁情报库、多管理员权限与 SIEM 集成属于商业版能力 `[来自官方资料]` [16]；架构依赖 Nginx + 多容器微服务（数据库、检测引擎、管理台等），内存与磁盘占用远高于单二进制服务器；历史上管理台曾曝出如 CVE-2026-92749（旧版会话密钥生成缺陷）等安全公告，提示重管理面架构本身也扩大了攻击面 `[来自官方资料]` [17]。

### 5.2 ModSecurity v3（OWASP libmodsecurity）

- **版本与许可（2026-12-29 核查）**：由 OWASP 基金会接管维护，最新版本 **`v3.0.19`**（2026-12-21 发布）；C++ 编写，Apache-2.0 许可 `[来自官方资料]` [18]。
- **核心机制与优势**：行业事实标准 WAF 引擎，通过 SecLang 规则语言与连接器（`ModSecurity-nginx`、`ModSecurity-apache`）嵌入 Web 服务器；v3.0.19 集中修复了 53 项安全公告，强化了 multipart/XML/JSON 解析一致性以对抗解析差异绕过（Parser Differentials）`[来自官方资料]` [18][19]。
- **局限与维护成本**：C/C++ 内存安全风险持续存在（2025–2026 间仍多次修复缓冲区溢出与大 Cookie 二次复杂度 DoS 问题）；与 Nginx 结合需编译外部动态模块且连接器存在性能损耗；规则调优高度依赖 OWASP CRS 专业知识，运维门槛高 `[来自官方资料]` [18]。

### 5.3 OWASP Core Rule Set（CRS v4）

- **版本与许可（2026-12-29 核查）**：双轨发布——主线最新版 `v4.32.0`，官方 LTS 分支 `v4.25.x`（如 `v4.25.3 LTS`，维护至 2027 Q3）；Apache-2.0 许可 `[来自官方资料]` [20]。
- **核心机制与优势**：全球最权威的通用开源 WAF 规则集（并非独立服务器，需运行在 ModSecurity 或 Coraza 之上）。采用**异常评分机制（Anomaly Scoring）** + **4 级偏执等级（Paranoia Level 1–4）** + **v4 插件架构（Plugin System）**，将特定应用（WordPress、Nextcloud 等）的排除规则和外部威胁情报解耦为独立插件 `[来自官方资料]` [20][21]。
- **局限**：本质仍以正则/签名匹配为主，PL2 及以上容易在富文本、JSON API 业务中产生误报，需要持续的业务白名单调优投入。

### 5.4 Coraza WAF v3

- **版本与许可（2026-12-29 核查）**：最新稳定版 **`v3.8.1`**；纯 Go 语言编写，OWASP 孵化/旗舰级项目，Apache-2.0 许可 `[来自官方资料]` [22]。
- **核心机制与优势**：ModSecurity 的现代 Go 语言替代者，**100% 兼容 SecLang 与 OWASP CRS v4**，彻底消除 C/C++ 内存安全隐患；具备极强的多代理生态集成能力，包括 `coraza-caddy`、`coraza-proxy-wasm`（Envoy/Istio）、`coraza-nginx` 和 `coraza-spoa`（HAProxy）`[来自官方资料]` [22]。
- **局限**：以嵌入式库形态存在，自身不提供独立运维控制台或桌面端；加载完整 OWASP CRS v4 时仍面临规则初始化开销与正则误报治理问题。

### 5.5 GuardianWAF（v0.7.0）

- **版本与许可（2026-12-29 核查）**：`v0.7.0`；纯 Go 编写、**零外部 Go 模块依赖**，采用 **MIT 许可** `[来自官方资料]` [23]。
- **核心机制与优势**：采用**词法分词（Tokenizer）+ 可配置威胁评分管线**而非单纯静态正则，支持独立反向代理、Docker Sidecar 与嵌入式 Go 库三种形态；上游项目内置核心攻击检测器，并提供 Bot 防护（JA3/JA4 TLS 指纹 + SHA-256 JS Proof-of-Work 挑战）、限流、ATO（账号接管）防护、JWT/API 安全、响应脱敏及内置 Prometheus/Web 面板 `[来自官方资料]` [23]。
- **与 Fast-Https 集成现状**：Fast-Https 已直接将 GuardianWAF v0.7.0 以 Go 库形式深度嵌入数据面，封装了全部 **13 类应用层检测器**（`sqli`、`xss`、`lfi`、`cmdi`、`xxe`、`ssrf`、`ssti`、`nosqli`、`smuggling`、`openredirect`、`graphql`、`crlf`、`ldapi`），并主动关闭了与 Fast-Https 自有 `modules/safe` / `security.headers` 重叠的上游层，实现 per-location 策略隔离 `[已通过源码验证]`。需要客观指出：GuardianWAF 社区生态与实战历史积淀目前仍显著年轻于 OWASP CRS 与雷池，且不支持 SecLang 自定义规则语法 `[来自官方资料]` `[已通过源码验证]`。

### 5.6 CrowdSec

- **版本与许可（2026-12-29 核查）**：主引擎最新版本 **`v1.8.3`**；Go 语言编写，核心引擎、Bouncer 与 Hub 规则采用 **MIT 许可**，SaaS 集中管理控制台与高级威胁情报订阅为商业增值服务 `[来自官方资料]` [24]。
- **核心机制与优势**：创新的**“检测与处置解耦 + 众包协作式威胁情报（CTI）”**架构。Security Engine 解析日志或实时流量，将恶意 IP 匿名共享至全球社区黑名单；轻量级 Bouncer 部署在防火墙（nftables/iptables）或代理层（Nginx/Traefik/HAProxy/Apache）执行封禁或 JS 挑战。其内置的 **AppSec 组件基于 Coraza 构建**，同时覆盖虚拟补丁、OWASP CRS 规则、自定义 YAML 规则与行为级暴力破解/爬虫防护 `[来自官方资料]` [24][25]。
- **局限**：需要独立部署 Security Engine + Bouncer 协作链路，并非单二进制内嵌方案；众包黑名单强依赖联网同步，在纯离线内网环境下其核心协作优势会大幅弱化。

### 5.7 BunkerWeb

- **版本与许可（2026-12-29 核查）**：`1.6.x` 系列（如 `1.6.17` / `1.6.20`）；采用 **AGPL-3.0 许可**（另提供企业支持与商业插件）`[来自官方资料]` [26]。
- **核心机制与优势**：以 **“安全优先（Security by Default）”** 为定位，在底层封装了 **Nginx + ModSecurity（OWASP CRS v4）+ CrowdSec + 自动 Let's Encrypt + Bot/黑名单防护**，并通过统一的 Web UI / CLI / Docker / K8s / Linux 包屏蔽原始 Nginx 与 ModSecurity 的复杂配置 `[来自官方资料]` [26][27]。
- **局限**：强耦合 Nginx 与多组件栈，架构体量远重于纯 Go 单二进制服务器；AGPL-3.0 许可证对商业二次开发与 SaaS 闭源集成具有强传染性约束；不支持 Windows 原生桌面端部署。

---

## 6. 技术架构对比

### 6.1 核心架构差异解析

从系统架构维度看，13 款竞品与 Fast-Https 可划分为四类典型范式：

1. **C/C++ 多进程/多线程事件驱动引擎（Nginx、Apache、HAProxy、Envoy）**：以极致的系统调用控制与内存池管理换取高并发吞吐，但扩展依赖 C/C++ 模块或 Wasm，配置面、证书面与安全面往往割裂。
2. **Go 单进程协程并发模型（Fast-Https、Caddy、Traefik）**：以 Goroutine-per-connection/stream 模型大幅降低并发编程与内存安全风险，单二进制跨平台交付优势突出。Fast-Https 在此基础上进一步采用**“数据面与控制面/监控面彻底进程解耦”**设计：主进程（`fast-https`）只负责请求处理与本机回环 `/runtime`（`127.0.0.1:9088`）、受控令牌端口（`127.0.0.1:9089`）；`monitor`、`agent`、`desktop` 均作为独立进程运行，通过只读文件、本地 HTTP 快照与 CLI JSON 契约协作，任何管理/AI 组件崩溃均不影响线上业务端口 `[已通过源码验证]`。
3. **重容器编排一体化安全网关（SafeLine 雷池、BunkerWeb）**：将代理层、WAF 引擎、数据库与 Web 控制台打包为多服务集群，防护全面但资源开销大、部署链路长。
4. **旁路/插件化安全引擎（ModSecurity、Coraza、CrowdSec）**：作为库、动态模块或独立 Bouncer 挂载至现有 Web 服务器，灵活但需要运维方自行承担全栈集成与版本匹配成本。

### 6.2 请求处理与控制面架构对比图

```mermaid
flowchart TB
    subgraph FH["Fast-Https 架构 (Go 单二进制 + 进程解耦控制面)"]
        direction TB
        F_IN["客户端 TCP/TLS (H1.1 / H2)"] --> F_SAFE["限流 / 黑名单 / RealIP 还原 (modules/safe)"]
        F_SAFE --> F_ROUTE["虚拟主机 & Location 路由 (runtime/filters)"]
        F_ROUTE --> F_AUTH["方法白名单 & Basic 认证"]
        F_AUTH --> F_WAF["内嵌 GuardianWAF v0.7.0 (13类检测器 / per-location隔离)"]
        F_WAF --> F_HAND["Static(弱ETag/H2流式) / Proxy(LB+熔断+Vary/singleflight缓存) / WS / TCP"]
        F_HAND -.->|"127.0.0.1:9088 /runtime"| F_MON["独立 Monitor 进程"]
        F_MON -->|"events.jsonl / latest.json"| F_AGT["独立智能运维 Agent (SQLite + 可选LLM)"]
        F_GUI["Wails v3 + Vue 3 桌面端"] -->|"CLI JSON 事务 + 回滚"| F_CLI["fast-https CLI"]
    end

    subgraph NGX["Nginx + ModSecurity/CRS 架构 (C 多Worker + 外部模块)"]
        direction TB
        N_IN["客户端 TCP/UDP (H1.1 / H2 / H3)"] --> N_M["Master 进程 (配置重载/信号)"]
        N_M --> N_W["多 Worker 进程 (epoll/kqueue + 共享内存)"]
        N_W --> N_MOD["ModSecurity-nginx 连接器 (C++ libmodsecurity)"]
        N_MOD --> N_CRS["OWASP CRS v4 规则集 (SecLang)"]
        N_CRS --> N_UP["静态 / 反向代理 / FastCGI / gRPC"]
    end

    subgraph SL["SafeLine / BunkerWeb 架构 (多容器安全网关)"]
        direction TB
        S_IN["客户端 HTTP/HTTPS"] --> S_NGX["定制 Nginx 接入层"]
        S_NGX --> S_ENG["独立检测引擎 (语义分析 / ModSecurity + CrowdSec)"]
        S_ENG --> S_DB["后端数据库 & Web 管理控制台"]
        S_ENG --> S_UP["上游业务服务"]
    end
```

---

## 7. 功能对比矩阵

以下矩阵基于 **2026-12-29** 各产品公开版本与 Fast-Https `develop` (`91c5397`) 源码核查整理。标注说明：`开源` 表示社区开源版自带，`商业` 表示需商业订阅，`插件` 表示需编译或挂载第三方扩展。

| 对比维度 | Fast-Https (`91c5397`) `[已通过源码验证]` | Nginx (1.30/1.31) `[来自官方资料]` | Caddy v2 (v2.11.x) `[来自官方资料]` | Apache (2.4.72) `[来自官方资料]` | Traefik v3 (v3.8.x) `[来自官方资料]` | HAProxy (3.0/3.2) `[来自官方资料]` | Envoy (1.38+) `[来自官方资料]` |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **产品定位** | 轻量单二进制 Web 服务器 + 反代 + 内置安全/桌面运维 | 通用高性能 Web 服务器与反向代理 | 自动 HTTPS 优先的现代模块化 Web 服务器 | 经典模块化通用 Web 服务器 | 云原生动态边缘路由与 K8s Gateway | 专业 L4/L7 高性能负载均衡器 | 云原生 Service Mesh 与边缘代理 |
| **核心语言** | Go (1.27.5) | C | Go | C | Go | C | C++ |
| **HTTP/1.1 & HTTP/2** | 支持（自研 H1.1 + `x/net/http2` 流式写出） | 完整支持（含 H2 上游） | 完整支持 | 支持（`mod_http2`） | 完整支持 | 完整支持 | 完整支持 |
| **HTTP/3 (QUIC)** | 不支持 | 支持（开源内置） | 默认开启（开源内置） | 实验性/非主线 | 支持（开源内置） | 支持（开源内置，3.2 优化） | 支持（QUICHE 内置） |
| **TLS 与自动证书** | TLS 1.2/1.3 + `ssl_protocols`/`ssl_ciphers`；内置 ACME（`http-01`/`tls-alpn-01`，无 `dns-01`）+ 失败回落自签 | TLS 1.3 + ECH；原生无 ACME（需外部 Certbot） | 行业标杆 Automatic HTTPS（ACME + DNS-01 插件 + 本地 CA） | `mod_ssl` + `mod_md`（支持 ACME） | 内置 ACME（含海量 DNS-01 提供商） | TLS 1.3 + `crt-store`；3.2 新增实验性 ACME | 依赖 SDS/控制面下发，无内置 ACME 向导 |
| **反向代理协议** | HTTP/HTTPS、WebSocket、TCP 字节转发（无 gRPC/FastCGI/UDP） | HTTP/HTTPS、WS、gRPC、FastCGI、uWSGI、TCP/UDP | HTTP/HTTPS、WS、gRPC、FastCGI（插件支持 TCP） | HTTP/HTTPS、WS、FastCGI、AJP | HTTP/HTTPS、WS、gRPC、TCP/UDP | HTTP/HTTPS、WS、gRPC、TCP、FastCGI | HTTP/HTTPS、WS、gRPC、TCP/UDP |
| **负载均衡与健康检查** | RR、平滑加权轮询、最少连接、IP Hash；被动熔断（单探测半开）；只读主动探测（未联动自动摘除） | 开源：RR/Weighted/LC/IP Hash + 被动检查；Plus：主动健康检查 | RR/Weighted/LC/IP Hash/Random；支持主动与被动健康检查 | `mod_proxy_balancer` + `mod_proxy_hcheck` 主动检查 | WRR、HRW；支持主动健康检查与熔断 | 极丰富的 L4/L7 算法 + 细粒度主动/被动检查 | 丰富算法 + 主动健康检查 + 离群点检测 |
| **代理缓存与静态能力** | 静态：弱 ETag + 条件请求优先级 + Range + gzip/br；代理缓存：磁盘+内存 LRU + Vary 变体 + `singleflight` | 极成熟的静态零拷贝与 `proxy_cache`（支持 lock/stale/purge） | 静态服务完善；代理缓存需第三方插件 | 静态与 `mod_cache` 成熟 | 不主打静态托管；无内置磁盘代理缓存 | 专注转发，仅有轻量内存小对象缓存，无静态站点托管 | 无静态托管与传统磁盘代理缓存 |
| **配置管理与事务回滚** | JSONC + `include`；内置 CLI 配置事务、候选树校验、版本 diff 与一键回滚 | DSL 文本配置；无原生事务回滚 | Caddyfile/JSON + REST Admin API；无内置多版本回滚 | 类 XML 指令 + `.htaccess`；无事务回滚 | YAML/TOML + 动态 Provider 自动发现 | 专业 DSL + Runtime API；无内置版本回滚 | 复杂 YAML / xDS 控制面下发 |
| **热重载能力** | Unix 信号热重载（含证书热替换、reload 强验证）；Windows 自动降级重启 | 成熟信号热重载 + 二进制热升级 | Admin API 无缝热重载 | `graceful` 优雅重载 | 动态 Provider 实时无感热更新 | 无缝热重载（hitless reload） | xDS 动态无感更新 + Hot Restart |
| **跨平台与 Windows 支持** | Linux / macOS / Windows 一等公民（含 NSIS 安装包、守护进程防崩溃、托盘） | Linux/Unix 为主；Windows 版为实验/受限模式 | Linux / macOS / Windows 良好支持 | Linux / Windows 均支持 | Linux / macOS / Windows（偏容器） | Linux/BSD 为主，无原生 Windows 生产版 | Linux 为主，Windows 支持有限 |
| **桌面端及管理体验** | 内置 Wails v3 + Vue 3 桌面 GUI + 独立 Monitor + 智能运维 Agent | 开源无 GUI；Plus 提供 Web 监控页 | 无官方 GUI | 无官方 GUI | 内置只读 Web Dashboard | 内置统计页，无完整配置 GUI | 内置 Admin 调试页，无配置 GUI |
| **扩展性** | 编译期模块分层注册，不支持运行时动态模块 | C 动态模块、Lua（OpenResty）、njs | 极佳（`xcaddy` 编译期 Go 模块生态） | 极佳（动态 `.so` 模块） | Middleware + Yaegi / Wasm 插件 | Lua、SPOE 外部过滤协议 | Proxy-Wasm、Dynamic Modules、C++ 过滤器 |
| **开源许可证** | GPL-2.0 | BSD-2-Clause（开源）/ 商业（Plus） | Apache-2.0 | Apache-2.0 | MIT（社区）/ 商业（Enterprise） | GPL-2.0+ / LGPL-2.1 | Apache-2.0 |
| **社区生态** | 成长中（openEuler 社区成员） | 行业绝对霸主，资料与第三方模块海量 | 现代 Go Web 服务器头部生态 | 历史最悠久，企业存量庞大 | 云原生/Docker/K8s 头部生态 | 企业级负载均衡事实标准 | CNCF 毕业，Service Mesh 事实标准 |

---

## 8. 安全能力对比矩阵

以下矩阵聚焦应用层防护与安全运维维度，将 Fast-Https 与 7 款 WAF/安全竞品进行横向对比（核查日期：2026-12-29）。

| 安全维度 | Fast-Https (`91c5397`) `[已通过源码验证]` | SafeLine 雷池 (9.x) `[来自官方资料]` | ModSecurity v3 (3.0.19) + CRS v4 `[来自官方资料]` | Coraza WAF v3 (3.8.1) + CRS v4 `[来自官方资料]` | GuardianWAF (v0.7.0 独立版) `[来自官方资料]` | CrowdSec (v1.8.3) `[来自官方资料]` | BunkerWeb (1.6.x) `[来自官方资料]` |
| --- | --- | --- | --- | --- | --- | --- | --- |
| **交付与集成形态** | 单二进制原生内嵌，零外部依赖 | 多容器独立网关（Nginx + 语义引擎 + DB + UI） | C++ 库 + 服务器连接器（需编译集成） | Go 库 / 插件（Caddy、Envoy Wasm、HAProxy SPOA） | 单二进制反代 / Docker Sidecar / Go 嵌入库 | 独立 Security Engine + 各层 Bouncer | 封装 Nginx + ModSecurity + CrowdSec 的安全 Web 服务器 |
| **WAF 攻击检测机制** | 分词评分引擎（GuardianWAF v0.7.0），13 类检测器、阈值与灵敏度倍率、per-location 隔离 | 智能语义分析引擎（低误报、强 0-day 能力）+ 审计/均衡/严格模式 | SecLang 正则/签名 + CRS v4 异常评分 + PL 1–4 + 插件系统 | 100% 兼容 SecLang 与 OWASP CRS v4 | 词法分词 + 威胁评分管线 | 基于 Coraza 的 AppSec WAF（CRS + YAML 虚拟补丁）+ 行为场景引擎 | 复用 ModSecurity + OWASP CRS v4 + CrowdSec 行为封禁 |
| **自定义规则能力** | 支持检测器开关、阈值、倍率与路径排除（无自定义规则语言） | Web UI 自定义黑/白名单与规则策略 | 极强（完整 SecLang 规则语言） | 极强（完整 SecLang 规则语言） | 配置化阈值/规则调优（无 SecLang） | 支持 YAML 自定义 Scenario 与 AppSec 规则 | 支持 ModSecurity 自定义规则与 UI 策略编排 |
| **Bot / CC / 人机挑战** | 仅支持全局/per-location 令牌桶限流，**无 JS 挑战或指纹识别** | 内置高频 CC 防护与人机验证（Challenge） | 需借助 CRS 插件或外部模块 | 需借助外部插件 | 内置 JA3/JA4 TLS 指纹 + SHA-256 JS PoW 挑战 + ATO 防护 | 支持 JS PoW 挑战与合法爬虫识别 | 内置 Anti-Bot（Cookie/JS/Captcha 挑战） |
| **访问控制与 RealIP** | IP/IPv6 网段黑名单、方法白名单、Basic 认证、受信代理 `real_ip_header`/`set_real_ip_from`（防 XFF 左侧伪造） | IP/GEO 封禁（高级 GEO 为商业版）、认证访问控制 | 依赖宿主 Web 服务器或 SecLang 规则 | 依赖宿主代理或 SecLang 规则 | IP 封禁、自动 Ban、JWT/API Key 鉴权、CORS 控制 | 全球众包 CTI 社区黑名单 + 本地决策封禁 | 内置 DNSBL、黑/白名单、国家封禁、认证集成 |
| **安全日志与脱敏** | 四路结构化 JSON 日志；WAF 路径剥离查询串、控制字符/无效 UTF-8 清理、256B 安全截断；按 IP+事件限频防磁盘打爆 | Web 控制台实时攻击审计与可视化报表 | 详细 Audit Log（支持 JSON），需自行配置脱敏与轮转 | 兼容 ModSecurity 审计日志格式 | 结构化事件日志 + 响应体敏感数据脱敏 | 告警事件流 + SaaS 控制台集中展示 | 集中式 Web UI 安全日志与报表 |
| **可观测与健康自检** | `/runtime` 暴露 WAF 原子统计；离线 `tools/wafhealth` 工具；独立 Monitor + Agent | 内置实时大屏与节点状态监控（多节点同步为商业版） | 依赖外部日志采集与 Prometheus 导出 | 支持 Prometheus 指标集成 | 内置实时 Web 面板与 Prometheus 指标 | 内置 Metrics 与 Prometheus 导出 | 内置 Web UI 监控面板与告警通知 |
| **长期维护成本与安全风险** | 低：纯 Go 内存安全、零外部 C 依赖、Fuzz 覆盖解析层；但上游 GuardianWAF 生态仍年轻 | 中：容器栈升级维护成本中等，重管理台存在额外攻击面（如历史会话缺陷 CVE-2026-92749） | 高：C/C++ 内存安全补丁频繁（v3.0.19 集中修复 53 项公告），规则误报调优人力高 | 中低：Go 内存安全，但 CRS 规则误报治理仍需安全工程投入 | 低：单二进制零依赖，但需跟踪上游新版本演进 | 中：需维护 Engine + Bouncer 链路及 Hub 规则更新 | 中：多组件耦合且受 AGPL-3.0 协议强约束 |

---

## 9. 性能与资源消耗分析

> **边界声明**：本节严格遵守真实性原则，**不引用或构造任何未经同硬件、同 OS、同 TLS 套件、同压测客户端复现的跨产品 QPS/延迟排行榜**。以下分析均基于各产品底层并发模型、源码实现机制与公开架构特征。

### 9.1 并发模型与内存特征对比

- **C/C++ 事件循环阵营（Nginx、HAProxy、Envoy）**：单线程 epoll/kqueue 事件循环配合零拷贝 `sendfile` 与手工内存池，在极高并发长连接（如十万级空闲连接）和纯转发场景下，单连接内存占用与尾部延迟（P99）通常具备理论优势，且无 GC 停顿 `[来自官方资料]` `[尚待验证]`。
- **Go 协程并发阵营（Fast-Https、Caddy、Traefik）**：采用 Goroutine-per-connection（HTTP/1.1）与 Goroutine-per-stream（HTTP/2）模型。在 Go 1.27 运行时下，Goroutine 初始栈极小、调度均衡且具备极高的多核利用率；但在极端高并发短连接或大对象分配场景下，仍受 Go GC 周期与内存分配率影响 `[已通过源码验证]` `[尚待验证]`。

### 9.2 Fast-Https 当前性能工程现状（`91c5397` 源码核实）

通过核查最新源码，Fast-Https 在性能路径上已完成多项务实优化：

1. **静态文件零拷贝与流式写出**：HTTP/1.1 静态响应通过 `io.Copy(ev.Conn, file)` 在 Linux 上自动触发 `sendfile` 零拷贝 `[已通过源码验证]`；HTTP/2 静态响应已实现流式 `BodyReader` 写出（`modules/static/h2_stream_test.go`、`runtime/events/h2_stream_test.go`），避免大文件全量读入内存导致 OOM `[已通过源码验证]` `[已通过实际测试验证]`。
2. **反向代理连接池与防缓存击穿**：按协议、TLS 策略与归一化地址复用上游连接（每地址空闲上限 8、30s 回收）`[已通过源码验证]`；代理缓存具备双层架构（磁盘持久化 + 4096 条/64MB 内存热层 LRU）与 `golang.org/x/sync/singleflight` 请求合并（`modules/proxy/cache_lock.go`），高并发缓存穿透时自动保护上游，且对含 `Vary`/`Set-Cookie`/`private` 的不可共享响应自动旁路防串数据 `[已通过源码验证]` `[已通过实际测试验证]`。
3. **WAF 零开销短路与无锁统计**：未配置 `appfirewall`/`waf` 或 `mode: disabled` 时不构建引擎、零开销放行；启用后统计指标走无锁原子计数（`modules/appfirewall/stats.go`），不阻塞请求主链 `[已通过源码验证]`。
4. **性能瘦身与真实二进制 PGO 基线工具**：`91c5397` 之前的近期提交已合入 `performance-slimming` P0 修复（`ce1143a`）以及真实二进制性能基线与 PGO（Profile-Guided Optimization）对照工具（`d0764b6`），为后续受控同环境压测奠定了工程基础 `[已通过源码验证]`。
5. **已知性能约束**：
   - 静态压缩路径（gzip/brotli）在线全量读入内存后压缩，暂不支持直接发送预压缩静态文件（`.gz`/`.br`）`[已通过源码验证]`。
   - 代理缓存磁盘过期清扫协程每秒全量扫描索引，在数十万级缓存条目下会增加 CPU 占用（尽管 PR #49 已补充按区主动 LRU 淘汰，仍需在大条目规模下实测验证）`[已通过源码验证]` `[尚待验证]`。
   - 开启 WAF 检测器时，词法分词对请求头/体带来额外 CPU 与内存分配开销，具体延迟增量需结合 `d0764b6` 工具在目标硬件上建立基线 `[尚待验证]`。

---

## 10. Fast-Https 差异化优势

对照 13 款竞品，Fast-Https 并非在单点吞吐量上与 Nginx/HAProxy 竞争，而是构建了**“中小规模生产与混合环境开箱即用的一体化安全运维闭环”**。以下 6 项核心能力组合，在主流竞品中往往缺失或需要拼装多套系统才能实现：

1. **单二进制内嵌零依赖 WAF + 按 Location 策略隔离** `[已通过源码验证]`
   - Nginx 开源版、Caddy 默认发行版、Traefik、HAProxy、Envoy 均不内置应用层 WAF；而雷池、BunkerWeb 又高度依赖多容器编排。
   - Fast-Https 将纯 Go 零外部依赖的 GuardianWAF v0.7.0 直接编入主二进制，提供 13 类检测器、按 `location` 去重隔离的 `policyEngines`（避免不同业务路由间评分串扰）、灵活阈值/倍率/路径排除，以及防日志注入与防磁盘打爆的 UTF-8 256B 脱敏限频日志。
2. **CLI 受控配置事务与版本回滚机制** `[已通过源码验证]`
   - 主流开源 Web 服务器（Nginx、Apache、Caddy、HAProxy）在执行配置变更时通常缺乏原生的多版本快照、变更前候选目录克隆校验、操作审计（`operation list`）、reload 后生成号强验证（`WaitRuntime`）以及失败自动补偿回滚。
   - Fast-Https 将 `site` / `cache` / `config apply` / `config rollback` 统一纳入管理核心事务引擎，显著降低中小团队人工运维的误操作风险。
3. **原生跨平台桌面管理端（Wails v3 + Vue 3）与 CLI 契约同源** `[已通过源码验证]`
   - 绝大多数 Web 服务器没有官方桌面管理端，尤其在 Windows 服务器/开发/边缘节点场景下运维体验较差。
   - Fast-Https 提供独立的 `fast-https-desktop`（Wails v3 + Vue 3 + Pinia + Reka UI），完全复用主程序 CLI JSON 契约，覆盖监控中心、站点管理、缓存区、证书/ACME、四路日志查询、配置版本对比回滚与审计；且不给主服务器增加任何远程暴露端口，避免引入类似重型 Web 控制台的远程攻击面。
4. **进程解耦的 Monitor + 智能运维 Agent（含历史趋势与受控调节）** `[已通过源码验证]`
   - 通过只读的本机 `/runtime` 快照与独立 `monitor`、`agent` 进程，Fast-Https 在不污染数据面的前提下，提供了多粒度 SQLite 历史趋势（`raw`/`1m`/`1h`）、多站点 QPS/P95/5xx 排行、规则优先的故障定性（10+ 运维分类）、可选脱敏 LLM 辅助分析、计划维护窗口（`agent maintenance`）、紧急停用开关（`emergency_paused`）以及带前后对照与人工撤销护栏的受控临时限流调节。这是传统单机 Web 服务器普遍不具备的“轻量化 AIOps 闭环”。
5. **零准备 HTTPS 与失败兜底机制** `[已通过源码验证]`
   - 写上 `443 ssl h2` 即可启动：无证书时自动生成本地自签名证书；启用 ACME（`fast-https acme` 交互向导）后自动向 Let's Encrypt / ZeroSSL 申请并在原端口热替换；内网或限速导致签发失败时自动回落自签并告警，确保站点始终可用。
6. **面向安全与边界加固的工程基线** `[已通过源码验证]` `[已通过实际测试验证]`
   - 近期已补齐 `ParseHeader`/`ReadChunked`/`NormalizePath`/`StripComments` 原生 Go Fuzz 测试、Windows 保留设备名/尾点尾空格路径拦截（`5fb54ce`）、受信代理从右向左剥离 XFF 的真实 IP 提取（`modules/safe/realip.go`）、TLS 最低 1.2 与不安全密码套件拦截、进程内日志大小轮转与 FHS `logrotate` 支持，工程严谨度远超一般轻量级开源项目。

---

## 11. 当前能力缺口

基于 `develop` (`91c5397`) 源码核查，客观列出 Fast-Https 与头部竞品之间的 9 项真实能力缺口：

| 编号 | 能力缺口 | 当前源码现状 `[已通过源码验证]` | 与头部竞品的差距 |
| --- | --- | --- | --- |
| **G1** | **HTTP/3（QUIC）缺失** | 仅支持 HTTP/1.1 与 HTTP/2（`golang.org/x/net/http2`），无 QUIC/UDP 监听与 `Alt-Svc` 协商。 | Nginx、Caddy、Traefik、HAProxy、Envoy 均已原生支持生产级 HTTP/3。 |
| **G2** | **主动健康检查未联动选路摘除** | `modules/proxy/health_probe.go` 已实现后台定时主动探测与 `ProbeOnce` 只读手测，但明确限定“不改变选路或摘除名单”；流量摘除仅依赖 `lb.go` 的被动熔断或人工 `upstream drain`。 | Caddy、Traefik、HAProxy、Envoy 及 NGINX Plus 均支持主动探测失败自动踢出后端并在恢复后自动回流。 |
| **G3** | **ACME 缺少 DNS-01 通配符支持** | `modules/certmanager` 仅实现 `http-01` 与 `tls-alpn-01`，通配符证书（`*.example.com`）与无公网 80/443 端口的内网域名仍需外部客户端。 | Caddy、Traefik 均原生支持丰富的 DNS-01 提供商插件。 |
| **G4** | **WAF 缺少自定义规则与 Bot 防护** | 仅支持 GuardianWAF 内置 13 类检测器的开关、阈值、倍率与路径排除；未接入上游 Bot（JA3/JA4、JS PoW 挑战）、ATO 防护，也不支持自定义规则语言（如 SecLang/DSL）。 | 雷池、BunkerWeb、CrowdSec 具备完善的人机挑战/Bot 缓解；ModSecurity/Coraza 支持完整 SecLang 与 OWASP CRS v4。 |
| **G5** | **上游 HTTPS 证书校验与代理超时粒度不足** | 反向代理 HTTPS 上游存在默认宽松校验风险（需显式配置 `ProxySSL`），且代理读写超时为顶层 `proxy.upstream_timeout`（默认 20s），难以按 location 精细区分连接/读/写超时（如 SSE/长轮询接口）。 | Nginx、HAProxy、Envoy、Caddy 均支持按上游/路由配置独立连接、响应头、读写超时与 mTLS。 |
| **G6** | **后端应用协议覆盖较窄** | 仅支持 HTTP/1.1、HTTPS、WebSocket 与纯 TCP 转发；不支持 gRPC（HTTP/2 上游转发）、FastCGI、uWSGI、UDP 代理。 | Nginx、Caddy、Traefik、HAProxy、Envoy 普遍支持 gRPC 与更丰富的后端协议。 |
| **G7** | **标准生态监控导出能力有限** | 指标暴露于本机 `127.0.0.1:9088/runtime` 自有 JSON 格式（端口写死、无远程鉴权），未原生提供标准 Prometheus `/metrics` 端点与 OpenTelemetry 链路追踪。 | Traefik、Envoy、Caddy、HAProxy、CrowdSec 等均原生支持 Prometheus 指标采集与云原生可观测栈对接。 |
| **G8** | **Windows 信号热重载与二进制热升级缺失** | Unix 支持配置与证书热重载但不支持不停机二进制热升级；Windows 因信号机制限制，`reload` 需降级为 `stop` + `start`，会短暂中断连接。 | Nginx/Envoy 支持二进制热升级；Caddy 通过 Admin API 在跨平台下均可实现平滑重载。 |
| **G9** | **静态预压缩与重写能力受限** | 静态压缩仅支持在线实时压缩，不支持直发预压缩 `.gz`/`.br` 文件；`rewrite` 仅支持 301/302/307/308 固定跳转，不支持正则路径重写（内部 rewrite）。 | Nginx、Caddy 均支持预压缩文件直发与灵活的正则路由重写。 |

---

## 12. 技术选型建议

针对不同业务场景，结合调研结果给出客观、不偏袒的选型建议：

| 典型业务场景 | 推荐方案 | 选型理由 |
| --- | --- | --- |
| **中小团队单机/边缘站点、内网管理后台、Windows/Linux 混合环境（需快速上线 HTTPS + 基础 WAF + 可视化与回滚运维）** | **优先选型：Fast-Https** `[已通过源码验证]` | 单二进制零依赖、开箱自动 HTTPS、内嵌零依赖 WAF、自带 CLI 配置事务回滚、Wails 桌面端与独立智能运维 Agent，综合交付与运维成本最低。 |
| **追求极简配置、开箱 HTTP/3 与海量 DNS-01 通配符证书的现代 Web 站点** | **优先选型：Caddy v2** `[来自官方资料]` | Automatic HTTPS 与 HTTP/3 成熟度最高，需要 WAF 时可通过 `xcaddy` 集成 `coraza-caddy`。 |
| **超大规模高并发流量入口、复杂正则重写/Lua 脚本、PHP FastCGI 或极致成熟生态** | **优先选型：Nginx（开源版 / Plus）** `[来自官方资料]` | 行业事实标准，C 事件驱动性能与模块生态最全；需 WAF 时可配合 ModSecurity/Coraza 或前置专业 WAF 网关。 |
| **Docker / Kubernetes 动态微服务网关与 Gateway API** | **优先选型：Traefik v3 或 Envoy** `[来自官方资料]` | 原生服务发现与动态路由下发（xDS / Gateway API），天然契合容器编排。 |
| **核心 L4/L7 专业负载均衡与极致连接治理** | **优先选型：HAProxy 3.x LTS** `[来自官方资料]` | 负载均衡算法、主动健康检查、Stick Tables 限流与 QUIC 控制能力业界顶尖。 |
| **强安全合规、高对抗防爬虫/Bot/0-day 攻击防护（且可接受多容器独立部署）** | **优先选型：SafeLine 雷池 / BunkerWeb / CrowdSec + Nginx** `[来自官方资料]` | 雷池语义分析低误报与人机校验能力强；BunkerWeb 开箱整合 ModSecurity + CrowdSec；CrowdSec 提供全球众包威胁情报联动。 |

---

### 12.1 本轮取舍：有界日志限频维护（2026-12-29）

| 官方版本/观察 | 实现与边界 | 对 Fast-Https 的决策 |
| --- | --- | --- |
| [NGINX 1.31.11](https://github.com/nginx/nginx/releases/tag/release-1.31.11)，34,745 Stars | [源码](https://github.com/nginx/nginx/blob/release-1.31.11/src/http/modules/ngx_http_limit_req_module.c)中的 ngx_http_limit_req_expire 从队列尾清理少数条目，不遍历整张表；它限制的是请求，不是 WAF 日志 | 借鉴有界维护；不移植共享内存、红黑树或丢弃旧配额的策略 |
| [Caddy v2.11.9](https://github.com/caddyserver/caddy/releases/tag/v2.11.9)，80,603 Stars | [日志源码](https://github.com/caddyserver/caddy/blob/v2.11.9/logging.go)在显式配置采样时使用 Zap 采样核心；通用抽样不能视为逐 IP 安全审计 | 不引入通用采样器，不改变现有每 IP/事件类型的配额 |
| [SafeLine CE v9.5.0-beta.2](https://github.com/chaitin/SafeLine/releases/tag/v9.5.0-beta.2)，23,756 Stars | 2026-12-28 发布的 beta 标签；[公开仓库](https://github.com/chaitin/SafeLine)证实独立自托管 WAF 形态，未从公开材料核实日志限频内部算法 | 只对照事件排障体验；不假设闭源实现，不引入独立服务 |

Star 为当日 GitHub API 快照，只作热度参考。**值得增强**：基线 6566639 已有 4,096 个日志限频槽和 20 条/秒/键的预算，但满表维护此前随每次裁决扫描。当前系列只把清理限制到每秒窗口一次，不扩张运行依赖、配置或 CLI 接口。用原生 Go 实现，无竞品源码移植。验收看 [LOG-003 交接用例](./Fast-Https-Web防火墙安全防护报告.md)，不以单点微基准比较竞品性能。

## 13. P0/P1/P2 功能优先级

为避免盲目扩张导致核心代码膨胀，本节建立**加权评分模型**，从 5 个维度对候选演进需求进行量化评估（单项满分 10 分）：

- **用户价值与场景刚需（权重 30%）**：对 Fast-Https 目标用户（单机/边缘/中小企业/混合桌面运维）的直接痛点解决程度。
- **差异化竞争力贡献（权重 25%）**：是否强化“单二进制 + 内置安全 + 事务运维”核心壁垒，而非陷入低收益同质化竞争。
- **架构契合度（权重 20%）**：是否符合 Fast-Https 现有分层约束（`core`/`runtime`/`modules`/`management` 解耦）与轻量化定位。
- **实现复杂度倒数（权重 15%）**：分值越高代表研发与测试成本越可控、周期越短。
- **长期维护与安全风险倒数（权重 10%）**：分值越高代表引入的外部依赖、内存安全或兼容负担越低。

### 13.1 加权评分矩阵 `[未来技术建议]`

| 优先级 | 需求项 | 用户价值 (30%) | 差异化贡献 (25%) | 架构契合度 (20%) | 复杂度倒数 (15%) | 维护风险倒数 (10%) | 加权总分 | 核心评分依据 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **P0** | **主动健康检查联动自动摘除/恢复** | 9.0 | 8.0 | 9.0 | 8.5 | 8.5 | **8.63** | `health_probe.go` 与 `lb.go` 基础已就绪，仅需安全桥接状态机与配置开关，投入产出比极高。 |
| **P0** | **ACME DNS-01 通配符证书支持** | 9.0 | 8.5 | 8.5 | 7.5 | 8.0 | **8.45** | 内网域名与泛域名是企业级 HTTPS 最大刚需，可复用 `certmagic`/`libdns` 生态（`go.mod` 已间接引入 `libdns`）。 |
| **P0** | **按 Location 代理超时配置 + 上游 HTTPS 严格校验** | 8.5 | 7.0 | 9.0 | 9.0 | 9.0 | **8.35** | 生产反向代理（SSE、慢接口、安全合规内网加密）的基础可靠性补齐，改动可控。 |
| **P0** | **WAF 自定义轻量规则与 Bot/JS 挑战评估接入** | 8.5 | 9.5 | 8.0 | 6.5 | 7.5 | **8.25** | 补齐内置 WAF 面对定制业务误报与基础爬虫/CC 的短板，直接巩固“安全一体化”差异化护城河。 |
| **P1** | **原生 Prometheus `/metrics` 指标端点（可选开关）** | 8.0 | 7.0 | 9.0 | 9.0 | 9.0 | **8.20** | 复用现有 `runtime/metrics` 原子快照直接转译文本格式，低成本打通企业 Grafana/Prometheus 体系。 |
| **P1** | **HTTP/3（QUIC）支持** | 8.0 | 7.5 | 7.5 | 5.5 | 6.5 | **7.25** | 弱网/移动端体验与现代协议标杆能力，但引入 `quic-go` 会增加依赖体积与 UDP 运维复杂度，适合 P1 推进。 |
| **P1** | **静态预压缩文件（`.gz`/`.br`）直发 + 简单正则重写** | 7.5 | 6.5 | 8.5 | 8.0 | 8.5 | **7.63** | 显著降低静态站高并发 CPU 开销并覆盖 SPA/SEO 常见路径重写需求，不引入完整脚本语言。 |
| **P1** | **Windows 跨进程平滑重载（复用本机鉴权控制通道）** | 7.5 | 8.5 | 8.0 | 7.0 | 7.5 | **7.80** | 消除 Windows 端修改配置需重启断连的痛点，强化 Windows 一等公民桌面体验。 |
| **P2** | **gRPC 反向代理支持（HTTP/2 上游）** | 6.5 | 6.0 | 6.5 | 5.5 | 7.0 | **6.28** | 扩展微服务场景适用面，但需扩展代理池支持 H2C/H2 上游复用，优先级低于核心边缘能力。 |
| **P2** | **Unix 二进制热升级（Socket 继承）** | 6.0 | 5.5 | 6.0 | 5.0 | 6.0 | **5.73** | 单机零中断升级有一定价值，但实现复杂且容器/多实例滚动发布已大幅缓解该痛点。 |
| **不做** | **多进程 Worker 模型 / FastCGI / 完整 `if`/`map` 脚本语言 / 完整 SecLang 兼容** | — | — | — | — | — | **不纳入** | 与 Go 协程轻量化定位冲突，会导致架构失焦与维护成本失控 `[已通过源码验证]` `[未来技术建议]`。 |

---

## 14. 技术演进路线图

基于上述 P0/P1/P2 优先级，规划三个阶段的渐进式技术演进路线（建议周期 2027 Q1 – 2027 Q4），每个阶段均坚持“不破坏 JSONC 向后兼容、不破坏数据面/控制面分层隔离、配套自动化测试与压测基线”三项工程底线 `[未来技术建议]`。

```mermaid
flowchart LR
    subgraph P0["Phase 1: P0 核心可靠与安全闭环 (2027 Q1-Q2)"]
        direction TB
        A1["主动健康检查联动 LB 自动摘除与恢复"]
        A2["ACME DNS-01 通配符证书 (复用 libdns)"]
        A3["按 Location 代理超时 + 上游 TLS 严格校验"]
        A4["WAF 轻量自定义规则 + 基础 Bot/JS 挑战"]
        A1 --> A2 --> A3 --> A4
    end

    subgraph P1["Phase 2: P1 现代协议与体验跃升 (2027 Q2-Q3)"]
        direction TB
        B1["原生 Prometheus /metrics 导出"]
        B2["Windows 环回控制通道平滑重载"]
        B3["静态预压缩直发 + 有限正则重写"]
        B4["HTTP/3 (QUIC) 可选监听与 Alt-Svc"]
        B1 --> B2 --> B3 --> B4
    end

    subgraph P2["Phase 3: P2 生态拓展与极致韧性 (2027 Q4+)"]
        direction TB
        C1["HTTP/2 上游与 gRPC 反向代理"]
        C2["Unix 二进制热升级评估与试点"]
        C3["基于 PGO 工具的跨版本持续性能回归体系"]
        C1 --> C2 --> C3
    end

    P0 --> P1 --> P2
```

---

## 15. 实现成本及风险

对路线图中核心演进项的工程成本、潜在风险与缓解策略进行前置评估 `[未来技术建议]`：

| 演进方向 | 预估研发与验证成本 | 主要技术与业务风险 | 缓解措施 |
| --- | --- | --- | --- |
| **主动健康检查联动选路** | **低（1–2 人周）** | 探测路径配置错误或瞬时抖动导致全部后端被误摘除（“雪崩黑洞”）。 | 沿用 `lb.go` 现有兜底策略（全摘除时降级放行全部活跃节点）；默认关闭联动，显式配置开启；要求连续阈值与最小冷却期。 |
| **ACME DNS-01 通配符** | **中（2–4 人周）** | 外部 DNS API 密钥管理不当引发凭据泄漏；引入过多 `libdns` 供应商驱动导致二进制体积膨胀。 | 首批精选主流 DNS 提供商（Cloudflare、阿里云、腾讯云等），支持环境变量注入密钥并纳入 `management/redact` 脱敏；CLI 表单与桌面端禁止明文回显。 |
| **WAF 自定义规则与 Bot 挑战** | **中高（4–6 人周）** | 自定义规则复杂度失控引发性能退化或正则回溯（ReDoS）；JS 挑战误伤合法 API 客户端或移动端 App。 | 采用非回溯线性时间匹配（Go 标准库 `regexp` RE2 引擎）与声明式 JSON 规则；Bot 挑战严格按 `location` 开启，默认仅作用于浏览器页面路由。 |
| **HTTP/3（QUIC）支持** | **高（4–8 人周）** | 引入 `quic-go` 增加外部依赖与二进制体积；UDP 443 防火墙放行、UDP 缓冲区调优与热重载连接迁移存在边缘 Bug。 | 将 `h3` 设为显式监听选项（如 `443 ssl h2 h3`），默认不强开；补齐 Linux/Windows UDP 套接字复用与重载 E2E 测试。 |
| **Windows 平滑重载** | **低中（2–3 人周）** | 本机控制端口（`127.0.0.1:9089`）新增重载指令若鉴权不严可能被本机低权限进程滥用。 | 严格复用 `0600` 权限 `renew.token` Bearer 鉴权 + 候选配置前置校验 + 复用 `WaitRuntime` 生成号强验证。 |
| **GPL-2.0 许可证与依赖合规** | **持续治理** | 引入新第三方 Go 依赖时若包含与 GPL-2.0 不兼容的许可证（如部分 Apache-2.0 与纯 GPL-2.0 的兼容性争议、或 AGPL 传染风险）。 | 在引入任何新依赖（如 `quic-go`、DNS 插件、WAF 组件）前执行 SPDX 许可证合规审查；长期可评估将项目许可证明确为 `GPL-2.0-or-later` 或 `Apache-2.0` 以降低企业采用顾虑。 |

---

## 16. 参考资料索引

所有外部参考资料均于 **2026-12-29** 核查访问；Fast-Https 内部源码与文档均基于本地仓库 `develop` 分支 Commit `91c5397`。

1. **NGINX Open Source Releases & News**（Mainline 1.31.11 / Stable 1.30.9，HTTP/3 & ECH 演进）：https://nginx.org/en/ （访问日期：2026-12-29）
2. **NGINX Documentation (HTTP/3 & QUIC)**：https://nginx.org/en/docs/http/ngx_http_v3_module.html （访问日期：2026-12-29）
3. **F5 NGINX Open Source vs. NGINX Plus Feature Comparison**：https://www.f5.com/products/nginx/nginx-plus （访问日期：2026-12-29）
4. **NGINX Open Source License (BSD 2-Clause)**：https://github.com/nginx/nginx/blob/master/LICENSE （访问日期：2026-12-29）
5. **Caddy v2 Official Repository & Releases**（v2.11.x，Apache-2.0）：https://github.com/caddyserver/caddy （访问日期：2026-12-29）
6. **Caddy Official Documentation (Automatic HTTPS & HTTP/3)**：https://caddyserver.com/docs/automatic-https （访问日期：2026-12-29）
7. **Apache HTTP Server 2.4 Official Site**（2.4.72 GA，Apache-2.0）：https://httpd.apache.org/ （访问日期：2026-12-29）
8. **Apache `mod_http2` & `mod_ssl` / `mod_md` Documentation**：https://httpd.apache.org/docs/2.4/mod/mod_http2.html （访问日期：2026-12-29）
9. **Traefik v3 Official Repository & Releases**（v3.8.x，MIT）：https://github.com/traefik/traefik （访问日期：2026-12-29）
10. **Traefik Official Documentation (HTTP/3 & Kubernetes Gateway API)**：https://doc.traefik.io/traefik/ （访问日期：2026-12-29）
11. **HAProxy Official Site & 3.0 / 3.2 LTS Announcements**（GPL-2.0+ / LGPL-2.1）：https://www.haproxy.org/ （访问日期：2026-12-29）
12. **HAProxy Technologies Blog (HAProxy 3.0 / 3.1 / 3.2 Feature Highlights)**：https://www.haproxy.com/blog/ （访问日期：2026-12-29）
13. **Envoy Proxy Official Documentation & Release Lifecycle**（v1.38–1.40 活跃分支，Apache-2.0）：https://www.envoyproxy.io/docs/envoy/latest/ （访问日期：2026-12-29）
14. **Envoy Proxy GitHub Repository (Dynamic Modules / xDS / Wasm)**：https://github.com/envoyproxy/envoy （访问日期：2026-12-29）
15. **SafeLine WAF (雷池) GitHub Repository**（9.x 系列，GPL-3.0 开源核心 + 商业分级）：https://github.com/chaitin/SafeLine （访问日期：2026-12-29）
16. **SafeLine Official Documentation (Community / Pro / Enterprise)**：https://docs.waf.chaitin.com/ （访问日期：2026-12-29）
17. **SafeLine Security Advisory Context (CVE-2026-92749)**：https://nvd.nist.gov/ （访问日期：2026-12-29）
18. **OWASP ModSecurity v3 (`libmodsecurity`) Official Repository**（v3.0.19，2026-12-21 发布，Apache-2.0）：https://github.com/owasp-modsecurity/ModSecurity （访问日期：2026-12-29）
19. **ModSecurity Official Website**：https://modsecurity.org/ （访问日期：2026-12-29）
20. **OWASP Core Rule Set (CRS v4) Official Site & Releases**（v4.32.0 / v4.25.3 LTS，Apache-2.0）：https://coreruleset.org/ （访问日期：2026-12-29）
21. **OWASP CRS GitHub Repository (Paranoia Levels & Plugin System)**：https://github.com/coreruleset/coreruleset （访问日期：2026-12-29）
22. **OWASP Coraza WAF v3 GitHub Repository**（v3.8.1，Apache-2.0）：https://github.com/corazawaf/coraza （访问日期：2026-12-29）
23. **GuardianWAF GitHub Repository**（v0.7.0，纯 Go 零外部依赖，MIT）：https://github.com/GuardianWAF/GuardianWAF （访问日期：2026-12-29）
24. **CrowdSec Official GitHub Repository**（v1.8.3，MIT）：https://github.com/crowdsecurity/crowdsec （访问日期：2026-12-29）
25. **CrowdSec Official Documentation (AppSec WAF & Bouncers)**：https://docs.crowdsec.net/ （访问日期：2026-12-29）
26. **BunkerWeb Official GitHub Repository**（1.6.x，AGPL-3.0）：https://github.com/bunkerity/bunkerweb （访问日期：2026-12-29）
27. **BunkerWeb Official Documentation (Nginx + ModSecurity + CrowdSec)**：https://docs.bunkerweb.io/ （访问日期：2026-12-29）
28. **Fast-Https 仓库源码与内部文档基线（Commit `91c5397`，访问日期：2026-12-29）**：`README.md`、`go.mod`、`docs/architecture-map.md`、`docs/nginx-core-gap.md`、`docs/feature/`（`6-static.md`、`7-proxy.md`、`11-cache.md`、`15-appfirewall.md`、`18-cli-service.md`、`19-desktop-console.md`、`22-ai-agent.md`）、`modules/proxy/lb.go`、`modules/proxy/health_probe.go`、`modules/proxy/cache.go`、`modules/proxy/cache_lock.go`、`modules/safe/realip.go`、`modules/static/static.go`、`modules/static/etag.go`、`runtime/request/fuzz_test.go`、`infra/jsonc/fuzz_test.go`、`modules/appfirewall/log_path_test.go`、`tools/wafhealth/README.md`、`desktop/go.mod`、`desktop/frontend/package.json`。


---

## V8.0 增量更新：同场景配置可靠性实机对照与安全事件分析体验（2026-12-30）

> **基线声明**：本节在 V7 既有调研基础上累计维护，源码基线更新至 `ncepu-iDealStudio/Fast-Https` `develop` Commit `78fe905ae0f3d3fedb5e8ab9c68acb397d9927e6`（已合入 V8.0 PR #84 产品设计文档勘误）。**竞品调研新增建议全部保持待决状态，提交马曦晨与 Leader 决策，未擅自实施非安全业务功能。**

### V8.1 产品事实勘误落地（PR #84）

针对 `docs/product-design-latest.md` 第 25–36 行及第 101、206 行三处落后于当前源码的能力边界表述，已完成交叉核对与勘误并合入 `develop`（作者提交 `dbbef15`，合并提交 `48a6e56`，PR #84）：

| 能力项 | 勘误前描述 | 当前源码事实与边界 | 源码/测试依据 |
| :--- | :--- | :--- | :--- |
| Rewrite | `type: rewrite` 只返回 301 | 已支持外部重定向（301/302/307/308）与内部改写（`rewrite_mode: "internal"`，最多 10 次并重跑目标路由限流、方法校验、认证与 WAF）；仍不支持通用 `if`/`map` 引擎与正则捕获组 | `runtime/events/events.go#L145-L200`、`config/rewrite_status_test.go` |
| 可信代理 / 真实 IP | 限流和黑名单只用连接地址 | 默认仍取连接对端 IP；仅显式配置 `set_real_ip_from`（或 `real_ip_header` + `trusted_proxies`）且直连对端命中受信网段时解析真实来源（`X-Forwarded-For` 自右向左剥离受信代理） | `modules/safe/realip.go#L10-L47` |
| 运行计数出口 | `status` 只答存活，无对外计数接口 | 已提供本机只读快照 `GET http://127.0.0.1:9088/runtime`（含 `config_generation`、`reload_failed_total`、`waf` 分段等）；限制为仅绑定 IPv4 回环固定端口 9088、无认证无 TLS，无对外 Push/Prometheus 端口 | `docs/feature/20-runtime.md`、`cmd/internal/servicecmd/runtime_endpoint.go` |

### V8.2 任务一实机对照：配置更新失败后如何判断当前生效策略（NGINX vs Caddy vs Fast-Https）

2026-12-30 在同一台 Linux 宿主机上通过官方容器镜像与本地编译二进制完成同场景实测（阶段 A 初始 → 阶段 B 合法切换 → 阶段 C 无效配置拒绝并保留 B → 查询当前生效配置）：

| 对比维度 | NGINX `1.31.11`（开源主线，实机） | Caddy `v2.11.9`（Apache-2.0，实机） | Fast-Https `V1.7.1`（`78fe905`，实机） |
| :--- | :--- | :--- | :--- |
| **配置预检** | `nginx -t` 独立离线校验，退出码 0/1 | `caddy validate` 或 `POST /load` 原子校验 | `fast-https reload` 内置校验，无独立 `check` 子命令 |
| **错误定位** | 精确到文件路径与行号（`/etc/nginx/nginx.conf:5`） | HTTP 400 + 完整 JSON 模块路径（`server srv0 -> route 0 -> unknown module`） | 明确字段与合法枚举（`waf.mode is invalid: bad-mode (want enforce, monitor or disabled)`） |
| **合法热切换耗时** | `nginx -t && nginx -s reload` 实测 `457 ms` | `POST /load` 实测 `8 ms`（HTTP 200） | `fast-https reload` + `/runtime` 轮询约 `100 ms` 内完成 |
| **失败后保留旧配置** | 实测保留 `NGINX_STAGE_B_V2`（`reload` 退出码 1） | 实测保留 `CADDY_STAGE_B_V2`（HTTP 400） | 实测双层保护：CLI 预检退出码 1；直接 `SIGINT` 服务端亦拒载并保留阶段 B（`enforce`） |
| **内存生效配置可见性** | **弱**：磁盘破坏后 `nginx -T` 退出码 1，无法从进程读出内存正在服务的旧策略 | **强**：`GET /config/...` 直接返回内存正在服务的完整配置（`CADDY_STAGE_B_V2`） | **中**：`GET 127.0.0.1:9088/runtime` 直接返回 `config_generation`、`last_reload_ok`、`reload_failed_total` 与 `waf.mode`，但尚无生效配置摘要（SHA-256）或 location 级 WAF 明细 |
| **新手排错风险** | 易误以为磁盘文件即当前生效策略 | API 语义清晰但需理解 JSON 配置树 | 可通过 `/runtime` 快速核对 `waf.mode`，但定位哪份文件被加载仍需人工比对 |

> 实机原始输出见证据图 `v8_p1a_competitor_reload.png`（本地路径见交付索引）。

### V8.3 任务二体验对照：收到拒绝后如何归因与复核误报（雷池 SafeLine vs Fast-Https）

- **雷池 SafeLine（组会指定 WAF 参考对象，文档依据，2026-12-30）**：在管理控制台“攻击日志/事件”视图中将客户端 IP、URL、攻击类型（SQLi/XSS 等语义引擎命中）与触发参数集中展示，并支持在“防护策略 → 自定义规则”中按精确路径/参数创建局部放行白名单，避免全局关闭防护；同时官方建议先以日志/观察模式验证放行规则再切换拦截。
- **“雷神”状态**：继续单独保留为**产品身份待核**，待团队确认唯一官网/仓库后再纳入对比。
- **Fast-Https 现状（实机验证 `tools/wafhealth`）**：
  - 已具备 `go run ./tools/wafhealth --request-id "$ID" < safe.log`（实测对 `a3fa9759-b6d4-7f1d-c3c8-b9906813faee` 返回 `{"decision":"blocked","score":140,"detectors":["xss","cmdi"],"document_rechecked":false,"suppressed_prev_sec":0}`），能区分 `blocked`/`monitored`/`audit_allowed` 及 `pre_waf:*` 前置拒绝。
  - **关键新手痛点**：HTTP 403 响应当前未回传 `request_id`；`405 Method Not Allowed` 等路由契约拒绝不进 `safe.log`；部分前置拒绝（黑名单/限流）缺少 `request_id`。第一次部署的同学仅凭客户端收到的 403/405/429，需先人工比对 `access.log` 与 `safe.log` 时间窗才能找到 `request_id` 再调用 `wafhealth`。

### V8.4 新手试点任务卡（待与王静配合执行）

- **当前状态**：本轮仅完成作者自测，尚未召集 3 名未用过项目的同学执行试点，**不代填用户反馈**。
- **交接任务卡（每题目标：3 分钟内独立判断正确并指出依据）**：
  1. **题 1（配置状态判断）**：在触发一次非法配置重载后，仅凭 `fast-https` CLI 与 `GET 127.0.0.1:9088/runtime`，判断当前生效 WAF 模式、重载代次及失败原因；记录耗时、操作步数、误判点与求助次数。
  2. **题 2（拒绝来源归因）**：给出一条 403/405/429 响应及对应时间窗日志，使用 `safe.log`、`access.log` 与 `tools/wafhealth` 判断拒绝来自 WAF 规则、限流还是方法限制；记录耗时、误判点与求助次数。

### V8.5 Leader 决策卡（沿用原建议编号 001、002，保持待决）

| 建议编号 | 用户问题 | 竞品优势 | Fast-Https 现状 | 最小改动方案（待决） | 保持现状影响 | 维护成本 / 兼容风险 | 可复测指标 | 当前状态 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **001（扩充）** | 无效重载后如何一眼确认内存中跑的是哪份策略 | Caddy `/config/` 直接暴露内存生效配置 | `/runtime` 已有 `config_generation`、`last_reload_ok`、`reload_failed_total`、`waf.mode` | 在 `/runtime` 的 `server` 或 `waf` 分段增加只读 `config_sha256`（脱敏摘要，不暴露敏感明文） | 需人工比对时间戳与日志确认生效文件 | 低 / 零破坏（schema v1 仅增字段） | 新手 3 分钟内核对生效配置准确率 | **待 Leader 决策** |
| **002（沿用）** | 收到 403/405/429 后如何快速定位拒绝原因并辅助误报复核 | SafeLine 拦截事件自带关联 ID 与一键局部加白 | `wafhealth --request-id` 已支持离线归因，但 403 响应未带 `request_id`、部分前置拒绝无 ID | 可选配置在 403 响应头回传脱敏 `X-Request-ID`（默认关或仅回传随机 UUID），并在文档补充拒绝来源速查表 | 需人工按时间窗对齐 `access.log` 与 `safe.log` | 低 / 需评审响应头暴露边界 | 新手 3 分钟内拒绝归因准确率 | **待 Leader 决策** |


---

## V9.0 增量更新：两项竞品能力正式落地与主流开源项目生态追踪（2026-12-31）

> **基线声明**：本节在 V7/V8.0 累计内容基础上增量维护，对应 `ncepu-iDealStudio/Fast-Https` `develop` Commit `06ce3f1b94b6e1f71cd24eebb954edb74c4d262d`。V8.0 两项待决建议（001、002）已获正式批准并于本轮全部完成编码、测试与合并；本轮新调研的候选方向继续保持**待决状态**，待马曦晨与 Leader 决策。

### V9.1 主流开源竞品 GitHub 实时生态快照（2026-12-31 实查）

| 开源项目 | 官方仓库 | GitHub Stars（2026-12-31） | 最近代码推送（UTC） | 开源许可证 | 产品定位与 Fast-Https 边界对比 |
| :--- | :--- | :---: | :---: | :--- | :--- |
| **Caddy** | `caddyserver/caddy` | `80,641` | `2026-12-31` | `Apache-2.0` | Go 单二进制 + 自动 HTTPS + Admin API 运行配置可见性（P0-01 借鉴对象） |
| **Traefik** | `traefik/traefik` | `66,274` | `2026-12-30` | `MIT` | 云原生边缘路由器，重动态服务发现与 K8s Ingress（超出 Fast-Https 单机轻量化定位） |
| **NGINX** | `nginx/nginx` | `34,762` | `2026-12-29` | `BSD-2-Clause` | C 语言高性能 Web 服务器与反向代理，`nginx -t` 预检标杆 |
| **雷池 SafeLine** | `chaitin/SafeLine` | `23,776` | `2026-12-28` | `GPL-3.0` | 语义分析独立 WAF 网关，安全事件单号归因与精细加白体验标杆（P0-02 借鉴对象） |
| **Apache APISIX** | `apache/apisix` | `17,498` | `2026-12-30` | `Apache-2.0` | 基于 OpenResty + etcd 的分布式 API 网关（重依赖外部存储，不符合 Fast-Https 单二进制定位） |
| **HAProxy** | `haproxy/haproxy` | `7,088` | `2026-12-30` | `GPL-2.0 / LGPL-2.1` | 极高吞吐 L4/L7 负载均衡器（配置表达偏底层，无嵌入式 Web WAF 定位） |
| **GuardianWAF** | `GuardianWAF/GuardianWAF` | `43` | `2026-12-22` | `MIT` | 纯 Go 零外部依赖嵌入式 WAF 引擎（Fast-Https 当前依赖 `v0.7.0`，需持续关注上游维护与自建回归） |

> **说明**：“雷神”尚未确认唯一官方项目身份，继续与“雷池 SafeLine”严格区分并单独保留待核。

### V9.2 两项已批准竞品改进的落地总结

1. **P0-01 运行时生效配置摘要（借鉴 Caddy 运行配置可见性，取消待决 → 已落地）**
   - **解决了什么问题**：配置文件在磁盘被修改或热重载失败后，用户无法一眼确认服务内存中实际运行的策略版本。
   - **落地方案与代码**：在 `config/internal/model/digest.go` 实现脱敏规范化有效配置摘要 `EffectiveConfigSHA256`（排除 Basic Auth 密码、ACME EAB 密钥、证书私钥路径与敏感代理头），在 `runtime/metrics` 暴露只读 `server.config_sha256`，仅在 `ServerInit` 与 `reload` 成功时更新（`7,912 ns/op`，请求热路径零开销），重载失败保留旧摘要。
   - **真实效果与 PR**：PR [#91](https://github.com/ncepu-iDealStudio/Fast-Https/pull/91)（`85767b3` → 合并 `2bf2291`）、PR [#92](https://github.com/ncepu-iDealStudio/Fast-Https/pull/92)（`8c047ce` → 合并 `3c5f091`），真实 Linux 进程两轮四阶段实测验证 `A(b3e4a011...) → B(c8db7df2...) → C失败保留(c8db7df2...) → D恢复(b3e4a011...)`。
2. **P0-02 请求追踪与安全事件关联（借鉴雷池 SafeLine 事件单号归因，取消待决 → 已落地）**
   - **解决了什么问题**：客户端收到 403/405/429 后难以快速定位对应 `safe.log`、`access.log` 与 `tools/wafhealth` 裁决。
   - **落地方案与代码**：在 `security` 段新增可选开关 `request_id_header`（默认 `false` 兼容存量）；服务端在 `EventHandler` 入口独立生成 `crypto/rand` UUID v4（绝不信任客户端传入头），在 H1/H2 响应出口通过 `response.ReplaceHeaderFold` 大小写无关覆盖写入 `X-Request-ID` 防止上游或缓存泄露旧标识，并贯通 WAF `safe.log`、`modules/safe` 拒绝日志与 `access.log`。
   - **真实效果与 PR**：PR [#93](https://github.com/ncepu-iDealStudio/Fast-Https/pull/93)（`d72b1c8` → 合并 `d4b0dc3`）、PR [#95](https://github.com/ncepu-iDealStudio/Fast-Https/pull/95)（`dce800f` → 合并 `06ce3f1`）；实测客户端 403 响应头 `X-Request-ID` 直接传入 `go run ./tools/wafhealth --request-id <ID> < safe.log` 精确输出 `{"decision":"blocked","score":55,"detectors":["sqli"]}`。

### V9.3 下一阶段新竞品候选建议（待 Leader 决策）

| 建议编号 | 候选方向 | 竞品参考 | 最小可行方案（待决） | 维护成本 / 定位契合度 | 当前状态 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **003** | 首次部署安全配置引导（`config waf init` / 预设模板） | Caddy 零配置默认安全、SafeLine 向导 | CLI 提供 `monitor` 观察期推荐模板与拒绝速查提示，不引入常驻 Web 控制台 | 低 / 高契合单二进制定位 | **待 Leader 决策** |
| **004** | 安全事件按检测器/路由的轻量离线汇总 | SafeLine 攻击统计面板 | 扩展 `tools/wafhealth --summary < safe.log` 离线统计各检测器命中与前窗抑制，不侵入服务端热路径 | 低 / 高契合轻量化定位 | **待 Leader 决策** |


---

## V10.0 阶段完成度评估与全量源码审计（2026-12-31）

> **审计基线**：`ncepu-iDealStudio/Fast-Https` `develop` Commit `fa71a8d5f1118c0c466b552787752db272ed09a8`（已合入 PR #99 静态直写 `X-Request-ID` 与 H2 回落 H1 协议标记修复、PR #100 其余 10 类检测器 H1/H2 服务级回归）。

### 一、基于全量源码的产品定位复核

- **核心定位**：单二进制、零外部运行依赖、内置基础反向代理与嵌入式 WAF（GuardianWAF `v0.7.0`）的轻量级 Go Web 服务器，辅以独立 Wails 桌面管理端与本机只读 `/runtime` 快照。
- **差异化优势**：相比 NGINX（C 生态模块编译与配置排错门槛较高）与雷池 SafeLine（需 Docker 独立网关集群部署），Fast-Https 面向单机/中小型站点与高校/开发团队，提供开箱即用的单可执行文件部署、JSONC 配置校验与本机只读状态查询。
- **明确不追赶的边界**：不引入 K8s 动态控制面（Traefik 方向）、不引入 etcd/OpenResty 分布式插件网关（APISIX 方向）、不内嵌重型 Web 管理控制台或数据库。

### 二、竞品调研完成度客观评估（百分制：**79 / 100**）

| 评估维度 | 满分 | 实得分 | 扣分原因与源码/证据依据 | 下一步改进方法 |
| :--- | :---: | :---: | :--- | :--- |
| 产品定位与源码理解 | 20 | **18** | 扣 2 分：已完成主程序全分层源码审计与设计边界校准（PR #84），但对桌面端 Wails 前端交互细节与多站点热迁移的定位分析尚浅 | 结合 `desktop/` 源码补充桌面端与 CLI 配置体验对比 |
| 竞品研究深度与来源质量 | 20 | **17** | 扣 3 分：已实查 7 个主流仓库 2026-12-31 GitHub 指标与官方文档，但“雷神”唯一产品身份仍未核实，且雷池 SafeLine 尚缺本地实机部署体验 | 核实“雷神”唯一官方来源；条件允许时本地容器实测雷池事件页 |
| 同场景真实对照实验 | 20 | **14** | 扣 6 分：已完成同宿主机 NGINX `1.31.11` / Caddy `v2.11.9` / Fast-Https 配置重载实机对照，但缺少同等并发条件的吞吐/P99 延迟实机对照及 3 名新同学首次部署排错试点 | 补齐同机 `wrk`/`hey` 混合负载对照实验，协同推进新手排错试点 |
| 优秀设计引入与实际收益 | 25 | **20** | 扣 5 分：已落地 `server.config_sha256`（PR #91/#92）、`security.request_id_header` 与静态直写补齐（PR #93/#99）、日志限频单次清理（PR #63）；扣分因 `request_id_header` 尚未同步 CLI/桌面端配置入口，且建议 003/004 待决 | 补齐 CLI/桌面端 `request_id_header` 配置入口；待 Leader 决策后推进建议 003/004 |
| 文档质量与证据完整性 | 15 | **10** | 扣 5 分：已收敛为唯一竞品调研报告并清理冗余（PR #98），但此前部分配图为脚本日志可视化而非原始终端窗口截屏 | 在后续独立复测中逐步替换为真实终端与客户端窗口截屏 |
| **合计** | **100** | **79** | — | — |
