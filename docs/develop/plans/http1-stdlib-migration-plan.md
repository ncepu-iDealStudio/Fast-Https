# Fast-Https HTTP/1.1 协议栈替换为标准库 `net/http` 评估方案

> 修订日期：2026-12-26。状态：**待评审**。

## 一、核心结论（先看结论）

1. **实测结论**：所谓“自研 H1 比官方库快”**只在纯内存解析微基准成立**（每请求快 ~0.8 µs）；放到**真实端到端 TCP 服务**里，**原生 `net/http` 在最小 GET 略快（54 万 vs 50 万 QPS，P99 更稳），在静态文件（+30%）和反向代理（+165%）上大幅领先自研 H1**。
2. **为什么“接官方库会变慢”**：慢的不是 `net/http` 本身，而是**项目数据面目前用的是自研结构体（`core.Event` / `request.Request` / `response.Response`），不是标准库结构体**；如果只在入口硬套一层翻译适配器（把 `*http.Request` 拷贝进 `core.Event` 再转回 `http.ResponseWriter`），二次拷贝税会让吞吐下降 40%~60%。
3. **结构体与功能影响结论**：自研结构体中**没有任何标准库做不到的特别字段**；替换为标准库结构体**不会丢失任何现有功能**（静态、反代、多上游/健康检查、缓存、压缩、WAF、限流、黑名单、Basic 认证、WebSocket、TCP 代理、ACME、热重载、指标与日志均可 100% 保留，且静态/反代/WAF 还能直接减开销）。
4. **最终建议**：**分阶段将核心管线原生化为 `http.Handler`（直接消费 `*http.Request` / `http.ResponseWriter`，去掉自研 H1 解析器与翻译层）**；**坚决不要**做“保留 `core.Event`、只把 H1 入口套上适配层”的半吊子替换。

---

## 二、为什么目前接入官方库需要“适配”？（代码事实核对）

Fast-Https 当前数据面**没有使用标准库结构体**，而是全链路流转项目自定义结构体：

| 角色 | Go 标准库 | Fast-Https 当前代码 | 源码位置 |
|---|---|---|---|
| 请求对象 | `*http.Request` | 自定义 `*request.Request` | `runtime/request/parse.go` |
| 响应对象 | `http.ResponseWriter` | 自定义 `*response.Response` | `runtime/response/response.go` |
| 流程载体 | 无（直接传 `w, r`） | 自定义 `*core.Event` | `core/event.go` |

**现成证据就在仓库的 HTTP/2 实现里**（`runtime/events/events_h2.go:124-265`）：
- HTTP/2 入口已接入官方 `x/net/http2`，但因为下游路由/WAF/静态/反代只认 `*core.Event`，`h2Handler.ServeHTTP` 必须先用 `fillRequest` 把 `*http.Request` 的 Method、Path、Query、全部 Header 和 Body **复制翻译**进 `*request.Request`，处理完再由 `h2ResponseWriter` 把 `*response.Response` 翻译回 `http.ResponseWriter`。
- 如果只换 H1 入口、不改内部结构体，就会触发同样的二次拷贝，导致吞吐暴跌。

---

## 三、当初为什么自研结构体？有特别字段吗？（逐字段盘点）

当初自研结构体是**历史路径依赖**：项目最早从裸 `net.Listen("tcp", ...)` 手写 HTTP/1.1 解析器起家，需要自定义结构体承载解析结果。对照当前源码逐字段核对：

- **`request.Request`**（`runtime/request/parse.go:47-64`）：仅含 `Method`、`Path`、`Query`、`Protocol`、`Headers`、`Body`、`H2`、`multipartScanned`。**0 个不可替代字段**；且因 `Headers` 为单值 `map[string]string`（而非标准库 `map[string][]string`），表达能力反而弱于 `*http.Request`（重复 Header、重复 Query 天然丢值）。
- **`response.Response`**（`runtime/response/response.go:40-45`）：仅含 `FirstLine`、`Headers`、`SetCookies`、`Body`。**0 个不可替代字段**（`SetCookies []string` 也是因为单值 `Headers` 装不下多条 `Set-Cookie` 后来追加的补丁）。
- **`core.Event` / `RRcircle`**（`core/event.go:32-72`）：
  - 自研事件循环胶水字段（`Reuse`、`ReqBuf`、`EventWrite`、`Upgrade`、`CircleData`）：切到 `net/http` 后直接消失；
  - 仅剩 3 个业务上下文附带信息：`LisInfo`（端口配置，闭包/中间件传）、`OriginPath`/`PathLocation`（正则匹配位置，放请求 `context` 里的轻量 `routeCtx`）、`CircleCommandVal`（`$host`/`$request_uri` 等模板变量，直接从 `*http.Request` 读取）。

---

## 四、替换为标准库结构体，是否影响现有功能？

**所有现有功能均可 100% 保留，且多项能力直接受益**：

| 功能模块 | 是否受影响 | 标准库下的对应实现 |
|---|---|---|
| **静态文件**（`modules/static`） | 不受影响，性能更好 | 保留隐藏文件/软链接/安全头逻辑，写出改用 `http.ResponseWriter` / `http.ServeContent`（天然支持 `sendfile` 零拷贝与流式大文件） |
| **反向代理 / 多上游 / 健康检查 / 上游 TLS** | 不受影响，性能大涨 | `UpstreamGroup`、`Selector`、`HealthCheck`、`ProxySSL` 与 `Event` 无耦合可直接复用；传输层换 `http.Transport` / `httputil.ReverseProxy` 还能获得**流式转发（大响应不爆内存）** |
| **WAF**（`modules/appfirewall`） | 不受影响，反而减开销 | GuardianWAF 底层本身面向 `*http.Request`，省去当前从 `core.Event` 反向构造请求对象的额外分配 |
| **黑名单 / 限流 / Basic 认证** | 不受影响 | 连接级黑名单与全局限流下沉到 `net.Listener` 包装层（`Accept` 后立即拦截，仍在解析 HTTP 之前）；请求级复检、单 location 限流与认证作前置中间件 |
| **WebSocket 代理** | 不受影响 | Go 标准库 `httputil.ReverseProxy` 原生支持 `101 Switching Protocols` 双向转发，也可通过 `http.Hijacker` 取出底层 `net.Conn` |
| **纯 TCP 代理**（`modules/proxy_tcp`） | 不受影响 | 4 层端口本来就不进 HTTP 协议栈，直接 `Accept()` 转发 |
| **ACME 证书 / 热重载 / 指标与动态日志** | 不受影响 | ACME HTTP-01 拦截固定路径、TLS-ALPN 在 `tls.Config` 层；热重载快照机制不变；指标与日志在最外层包一层轻量 `statusResponseWriter` 记录状态码与字节数 |
| **CLI / Monitor / Desktop / 配置格式** | 零影响 | 外部配置、命令行、监控和桌面端全部不变 |

**唯一代价（坦诚说明）**：不是功能缺失，而是**代码与内部测试改造工作量**——`runtime/events`、`modules/static`、`modules/proxy` 等包中直接构造 `core.Event` 的实现与单元测试需随迁移改写为基于 `httptest.NewRequest` / `httptest.NewRecorder`。

---

## 五、实测数据论证

**测试环境**：AMD Ryzen 9 7940HX（32 核），Linux amd64，Go 1.27.4，关闭所有日志 I/O，同机回环。

### 5.1 纯内存解析微基准（仓库自带 `runtime/request/parse_bench_test.go`）

| 用例 | 自研 `runtime/request` | 官方 `net/http.ReadRequest` | 对比 |
|---|---:|---:|---|
| GET（9 Headers） | **867 ns/op** / 312 B | 1,645 ns/op / 1,306 B | 纯解析自研快 1.9x（省 0.78 µs） |
| POST（64B Body） | **441 ns/op** / 64 B | 1,128 ns/op / 1,175 B | 纯解析自研快 2.5x（省 0.69 µs） |

### 5.2 真实端到端 TCP 压测（5 个场景 × 3 种实现）

| 场景 | Fast-Https 自研 H1 | `net/http` 套 `Event` 适配层 | 原生 `net/http` |
|---|---:|---:|---:|
| 1. 最小 GET（keep-alive, c=64） | 503,019 QPS（P99 1.60ms） | 297,653 QPS（P99 1.77ms） | **540,148 QPS**（P99 **1.14ms**） |
| 2. POST 1KB（keep-alive, c=64） | **511,060 QPS**（P99 1.42ms） | 158,682 QPS（P99 3.04ms） | 506,438 QPS（P99 **1.19ms**） |
| 3. 短连接 GET（close, c=32） | **36,871 QPS** | 33,227 QPS | 35,475 QPS（P99 **2.42ms**） |
| 4. 静态 4KB（keep-alive, c=64） | 216,708 QPS（P99 3.03ms） | —（`static` 直写裸 `Conn`） | **282,058 QPS**（P99 **1.65ms**） |
| 5. 反向代理（keep-alive, c=16） | 14,118 QPS（高并发有错误） | 14,260 QPS（0 错误） | **37,495 QPS**（P99 **1.06ms**, 0 错误） |

---

## 六、继续维护自研 H1 的长期成本

1. **安全走私债**：近期 Critical/P0 安全漏洞几乎全部出在自研解析器（chunked 整数溢出 RT-001、多行 TE 走私 S-01a、前导 CRLF 绕过 S-01b、无 CL 非安全方法走私 S-01c、绝对 URI 绕过 S-06a、无 boundary multipart S-08a）。使用标准库后由 Go 官方团队持续兜底 CVE。
2. **H1 / H2 双入口行为漂移债**：同一校验（Body 上限、方法白名单、重复头/Query、超时）必须在自研 H1 和 H2 适配层写两遍，极易漏改一边。
3. **协议演进壁垒**：后续接入 **HTTP/3（`quic-go`）** 与 **gRPC / H2C** 均基于标准 `http.Handler`；管线原生化后，H1 / H2 / H3 / gRPC 共用唯一一套入口与中间件。

---

## 七、分阶段迁移路线（低风险、可灰度回滚）

| 阶段 | 核心工作 | 风险控制 |
|---|---|---|
| **阶段 1：公共管线标准接口化** | 路由、认证、限流、WAF、日志封装为标准 `http.Handler` 中间件；连接级黑名单与全局限流下沉到 `net.Listener` 包装层（保留解析前踢人性能） | 不影响现有 H1 引擎运行 |
| **阶段 2：业务模块原生化 + 双引擎灰度** | 静态与反代模块直接消费 `http.ResponseWriter` / `http.Transport`（保留现有配置、缓存区、多上游负载均衡、健康检查与上游 TLS 校验） | 通过开关支持新旧 H1 引擎同环境压测与 E2E 对照 |
| **阶段 3：下线自研 H1 & 接入 H3/gRPC** | 确认性能与全量测试无回归后移除自研解析器与 `Event` 翻译层；直接接入 `quic-go`（HTTP/3）与 `h2c`（gRPC） | 架构彻底收敛为单一协议入口 |
