# 7. 反向代理

状态：✅ 已实现

## 功能

HTTP/HTTPS 反向代理：转发到 `proxy_pass` 上游、请求头改写、上游连接池复用、响应缓存接入、chunked 响应解码、SSE（`text/event-stream`）与无缓冲（`proxy_buffering: false` / `X-Accel-Buffering: no`）增量流式透传、按 location 可配置的连接/发送/读取超时（`proxy_connect_timeout` / `proxy_send_timeout` / `proxy_read_timeout`），以及上游故障的 500/错误页。`proxy_pass` 仍可以写单个字符串。数组中的地址须使用相同协议和 URI 路径，桌面端用空格分隔完整地址。多节点默认按轮询选路，拨号失败且尚未发送请求时可以尝试下一个地址。请求开始发送后，只允许 GET、HEAD、OPTIONS、TRACE、PUT、DELETE 重试。POST、PATCH 等请求超时后不会重放。`upstream drain` 把地址放进摘除名单而不改 `proxy_pass`；某个 location 因此不再剩下地址时命令失败，名单和配置都不改。

## 配置多节点选路

在站点的 location 中填写 `proxy_upstream`。例如，下面两个节点的目标权重为 2∶1。

```json
{
  "url": "/api",
  "type": "proxy",
  "proxy_pass": ["http://127.0.0.1:8101", "http://127.0.0.1:8102"],
  "proxy_upstream": {
    "policy": "weighted_rr",
    "weights": [2, 1],
    "max_fails": 2,
    "fail_timeout": 10
  }
}
```

- `round_robin` 轮询，`weighted_rr` 按权重平滑轮询。权重按地址顺序填写，缺省为 1。不同路由独立计算轮询进度。
- `least_conn` 优先选择在途请求较少的节点。`ip_hash` 按连接对端 IP 选路，节点集合变化时映射可能改变。
- `max_fails` 默认为 0，关闭被动熔断。上例中连续两次网络失败后进入 10 秒冷却。冷却结束后允许单次试探，成功后恢复。所有节点都在冷却时可兜底尝试，正在试探的节点不会被重复选用。
- `health_check.enabled` 可单独开启主动探测。探测结果供观测使用，选路时另行检查手动摘除和被动熔断状态。
- 可重试的 GET 即使在缓存未命中、并发请求合并回源时，也能在首节点超时后尝试其他节点。

## 使用

```json
{
  "url": "/api", "type": "proxy", "proxy_pass": "http://127.0.0.1:9000",
  "proxy_set_header": [ { "HeaderKey": "X-Real-IP", "HeaderValue": "$remote_addr" } ],
  "proxy_connect_timeout": 5,
  "proxy_send_timeout": 30,
  "proxy_read_timeout": 120,
  "proxy_buffering": true,
  "proxy_cache": "edge"
}
```

`proxy_cache` 只写主配置 `cache` 段里的缓存区名（目录、容量、有效期都在那里定义）。`proxy_connect_timeout`、`proxy_send_timeout`、`proxy_read_timeout` 单位为秒，`0` 或省略时回落到顶层 `proxy.upstream_timeout`（默认 20 秒）。`proxy_buffering` 默认 `true`；显式设为 `false`，或上游响应 `Content-Type` 为 `text/event-stream`（以及带 `X-Accel-Buffering: no`）时，自动启用无缓冲流式透传，跳过落盘缓存与整包在线压缩，在 HTTP/1.1（`chunked` / 定长）与 HTTP/2（`DATA` 帧逐块 Flush）下实时推送给客户端。

一个站点可以同时有静态主 location 和若干代理路径，按最长前缀匹配：

```json
"location": [
  { "url": "/", "type": "local", "root": "./httpdoc/root" },
  { "url": "/api", "type": "proxy", "proxy_pass": "http://127.0.0.1:9000" }
]
```

主 location `/` 由 `site update` 管理，额外路径用 `site location add/update/delete`
（桌面端在站点弹窗的「路径代理」里编辑）。`proxy_pass` 带路径时按 nginx 规则
替换命中的前缀：`http://backend/` 会把 `/api/users` 转成 `/users`，不带路径则
原样转发。

## 实现方案（modules/proxy/）

- **转发**：请求经 `ByteRow` 重建后发往上游；`X-Forwarded-For` 由 `core.DefaultParseCommandHandler` 追加真实 IP；`proxy_set_header` 支持 `$remote_addr`/`$request_uri` 等变量插值。
- **上游连接池**（pool.go，2026-10）：按协议、TLS 校验策略和归一化地址（自动补 :80/:443）分组复用空闲连接，省掉每请求 TCP/TLS 握手；每地址空闲上限 8、空闲 30s 惰性+周期回收；复用连接 deadline 借出刷新/归还清除；复用连接发送失败时，仅幂等请求可换新连接重试一次。websocket 会话整条持有不进池。建连（含 TLS 握手）、发送请求与读取响应分别按 location 的 `proxy_connect_timeout`、`proxy_send_timeout`、`proxy_read_timeout` 独立设置截止时间（未配置时回落顶层 `proxy.upstream_timeout`，默认 20s）；`proxy_read_timeout` 按两次相邻读操作之间的空闲时长刷新，长耗时持续输出的 SSE / 大文件流不会被固定总时长误杀。
- **响应读取与流式透传**：缓冲路径走 ReadKeepAlive（Content-Length 精确读 / Transfer-Encoding chunked 解码）与 ReadConnectionClose（读到 EOF）；SSE（`text/event-stream`）、`X-Accel-Buffering: no` 或 `proxy_buffering: false` 走增量 `BodyReader`（`chunkedStreamReader` / `fixedLenStreamReader` / `eofStreamReader`），以 O(1) 内存边读边写并在分帧正常结束时安全归还连接池，中途超时或客户端断连时立即销毁上游连接且不向 HTTP/1.1 客户端发送伪终止块 `0\r\n\r\n`（HTTP/2 单流触发 `RST_STREAM`）。
- **缓存**（cache.go）：键为 `区名|$host$request_uri` 的 MD5；命中直接回放（跳过上游）；方法固定 GET/HEAD、`no-cache/no-store` 尊重客户端。
- **websocket**：升级请求由握手代理后整条连接交给 WebSocket 模块（见 [9-websocket.md](9-websocket.md)）。

## 测试

`modules/proxy/`（pool_test 连接池语义、proxy_read_test chunked 解码、cache_test 缓存语义）、`tests/client_test/proxy_e2e_test.go`。

## 已知限制

- 名单损坏、读取出错或没有可用地址时返回代理错误。名单由直接命令和审批共用跨进程写锁。摘除名单不改 `proxy_pass`。`health` 是最近一分钟的网络健康：拨号、发送或读取失败是 `unhealthy`，成功读到响应（含 HTTP 4xx/5xx）是 `healthy`，没有样本或已过窗口是 `unknown`。最近一次响应码记录在 `last_http_status`，Agent 不会把最近返回 5xx 的节点当作健康备用。`healthy` 只在 `health` 为 `healthy` 时为 true。累计失败次数仍然保留。
- HTTPS 上游默认校验证书链和主机名。可通过 `proxy_ssl.ca` 指定信任的 CA。
- 上游未压缩时，可配置 `zip` 按客户端支持的编码压缩响应。缓存保留压缩前的正文。
