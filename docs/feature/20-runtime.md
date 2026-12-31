# 20. 本机运行快照 `/runtime`

状态：✅ 已实现

## 功能

进程内提供一份只读运行快照，供 CLI 与独立 Monitor 采集。只绑定 IPv4 回环 `127.0.0.1:9088`，路径 `GET /runtime`，无认证、无 TLS。响应不含黑名单、证书路径、Cookie、`Authorization` 或请求 URI；`upstream.upstreams` 仅输出去敏的 `host:port`（去掉协议、路径与用户信息）。

回环地址只在同一个网络命名空间内可达。Monitor 与 Server 需同机同命名空间（容器里放在同一容器或共享网络命名空间）。

## 使用

```powershell
Invoke-RestMethod http://127.0.0.1:9088/runtime | ConvertTo-Json -Depth 5
```

启动早期（写完 PID、证书初始化完成之前）即可访问，此时 `server.state` 为 `starting`。业务端口绑定完成后变为 `running`。9088 被占用时业务端口仍会起来，本接口不可用。

其它路径返回 404。`schema_version` 目前为 `"1"`：只新增字段不升版本；改变已有字段含义或删除字段才升。调用方对不认识的字段忽略，对不认识的版本拒绝。

`request_duration` 始终出现，桶计数和 `count` 为 0 表示还没有请求。`upstream` 由组合根挂入；未装配代理时该对象省略，装配后即使没有代理流量也输出 0（真实的零）。

`listeners[]` 每项含 `port`、`ssl`、`h2` 与 `in_flight_requests`（该端口正在处理的 HTTP 请求数）。前三个字段来自 reload 时整体替换的端口表副本，`in_flight_requests` 在快照时经注册的实时来源读取，见下。

`traffic` 提供业务 TCP 连接的累计入站/出站字节数（`incoming_bytes_total`、`outgoing_bytes_total`）。

`go_runtime` 提供当前 goroutine 数 `goroutines`、堆在用字节 `heap_inuse_bytes`、进程启动以来的 GC 次数 `gc_cycles_total` 和累计暂停纳秒 `gc_pause_ns_total`。堆在用量包含已分配给堆对象但尚未使用的空间，与进程驻留内存的统计范围不同。窗口变化见 [Agent 指标](22-ai-agent.md)。

## 实现方案

- 计数与状态在 `runtime/metrics`：生命周期、连接、请求、状态码、耗时直方图、reload 生成号、监听端口原子副本。Go 指标来自 `runtime`、`runtime/metrics` 和 `runtime/debug`。快照不持 `Server.mu`，也不读无锁的 `Server.Listens`。
- `listeners[].in_flight_requests` 由组合根注册的实时来源填充（`metrics.SetListenerInFlightSource`）：来源读取监听器快照与每个端口的原子计数，`metrics` 不反向 import `runtime/listener`。
- 状态码按最终写出的响应行归入 2xx/3xx/4xx/5xx。502 与 504 在进入 `responses_5xx_total` 的同时分别计入 `responses_502_total`、`responses_504_total`。500、503 和其他 5xx 只进合计。`schema_version` 仍是 `"1"`。
- HTTP 出口在组合根 `cmd/internal/servicecmd/runtime_endpoint.go`。`StartHandler` 在写 PID 之后、`InitSystem` 之前启动监听；`RegisterServices` 把关闭挂到 `core.Services.AfterStop`，并把 `modules/proxy` 的上游计数挂为 `upstream` 分段。
- 分段注册：`metrics.RegisterSection` 供组合根挂入功能包数据，`runtime` 不 import `modules`。
- `request_duration` 口径是进入 `EventHandler` 到返回，不含读请求头；HTTP/2 在 `EventHandler` 返回后才写响应的那部分不在内。桶为累积 `le`（1/5/10/25/50/100/250/500/1000/5000 ms 与 `+Inf`）。
- 上游失败只在错误产生处计数：`dialUpstream` 的拨号失败、`sendToUpstreamServer` 的写超时、`proxy_read.go` 两处读超时。四个总和保留，同时按 `host:port` 写入 `upstreams`（附带被动健康状态 `health`/`healthy`、摘除标记 `drained`、最近状态码 `last_http_status` 与所属 `location_ids`），最多 64 个地址；再多的失败只进总和。地址去掉协议、路径和用户信息。websocket 的 `CircleData` 类型转换失败不算拨号失败。
- `requests.total` 只含进入 `EventHandler` 的请求；解析失败与被拒绝连接单独计，不进入 `responses_*_total`。TCP / WebSocket 会话计入 `connections.active`，升级握手那一次请求计入 `requests.total`。

## 测试

`runtime/metrics/snapshot_test.go`、`runtime/metrics/go_test.go`、`runtime/events/duration_test.go`、`modules/proxy/metrics_test.go`、`cmd/cli_s11_test.go`、`runtime/server/reload_state_test.go`。进程重启与 `stop` 后 `/runtime` 不可达见 `tests/client_test/runtime_e2e_test.go`（`FASTHTTPS_E2E_RUNTIME=1`）。

## 性能

2026-11-08 按 [Monitor 改造开发计划](fast-https-Monitor改造开发计划.md) 2.2 第 5 条做的前后对比。三个版本用同一份配置、同一静态文件（1KB）、同一并发数，每版跑 4 轮取中位数；32 个 keep-alive 连接，每轮 2s 预热 + 8s 采样，访问日志保持默认开启。

| 版本 | 代码状态 | rps（4 轮） | 中位 rps | p50 | p99 |
| --- | --- | --- | --- | --- | --- |
| a | 第 1 步后：只有连接计数 | 3758 / 3333 / 3832 / 3493 | 3626 | 7.8–8.9 ms | 14.6–18.1 ms |
| b | 第 3 步后：加上请求与状态码计数（第 2 步） | 4322 / 4296 / 3023 / 3245 | 3771 | 7.2–9.8 ms | 11.2–21.9 ms |
| c | 第 4 步后：加上耗时直方图与上游计数（HEAD） | 3679 / 3654 / 3622 / 3787 | 3667 | 7.9–8.2 ms | 14.9–16.5 ms |

中位数差异：第 2 步 +4.0%，第 4 步 +1.1%；而 b 自身 4 轮的极差就有 30%（3023–4322），差异落在测量噪声内。p50/p99 没有系统性偏移。

环境是 Windows 本机回环，单请求约 8 ms 主要由访问日志落盘决定，原子加减的开销在这个量级测不出来。因此不设「退化不超过 N%」的门槛——没有测到退化就不编一个阈值。Linux 上的对照留到隔离环境核对时补测。

## 已知限制

- 端口写死 9088，没有配置项。
- Windows 的 `stop` 走 Kill，不会跑 `AfterStop`，监听由系统回收。
- 第一阶段不探测业务端口是否仍能服务；`/runtime` 能响应不代表站点端口可用。


## 运行时生效配置摘要（`server.config_sha256`）

- 快照 `server` 对象包含可选字段 `config_sha256`（64 位小写 SHA-256 十六进制串），对应当前进程内存中已成功生效配置的脱敏规范化表示，**绝不直接读取磁盘文件计算**。
- **更新时机**：仅在初始启动就绪（`ServerInit`）及热重载完全成功后更新，业务请求热路径零计算开销；热重载失败时保留旧摘要不变，恢复等价配置时摘要精确还原。
- **脱敏边界**：计算前排除 Basic Auth 用户名/密码、ACME 邮箱与 EAB 密钥、证书与私钥文件内容及路径细节，并对 `proxy_set_header` 中的敏感认证/凭据头值统一替换为 `[REDACTED]`；不包含进程内控制面内存 overlay（如运行时临时黑名单）。
- **可识别变更范围**：监听端口、虚拟主机、location 路由/类型/代理/改写/缓存/限流/方法限制/WAF 规则集，以及全局 WAF、安全响应头与 `security.request_id_header`、代理受信网段、TLS 协议与套件等有效配置变更。
