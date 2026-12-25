# 7. 反向代理

状态：✅ 已实现

## 功能

HTTP/HTTPS 反向代理：转发到 `proxy_pass` 上游、请求头改写、上游连接池复用、响应缓存接入、chunked 响应解码、上游故障的 500/错误页。`proxy_pass` 仍可以写单个字符串。数组中的地址须使用相同协议和 URI 路径，桌面端用空格分隔完整地址。多节点按轮询选路，拨号失败且尚未发送请求时可以尝试下一个地址。请求开始发送后，只允许 GET、HEAD、OPTIONS、TRACE、PUT、DELETE 重试。POST、PATCH 等请求超时后不会重放。不做权重、会话保持和主动探测。`upstream drain` 把地址放进摘除名单而不改 `proxy_pass`；某个 location 因此不再剩下地址时命令失败，名单和配置都不改。

## 使用

```json
{
  "url": "/api", "type": "proxy", "proxy_pass": "http://127.0.0.1:9000",
  "proxy_set_header": [ { "HeaderKey": "X-Real-IP", "HeaderValue": "$remote_addr" } ],
  "proxy_cache": "edge"
}
```

`proxy_cache` 只写主配置 `cache` 段里的缓存区名（目录、容量、有效期都在那里定义）。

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
- **上游连接池**（pool.go，2026-10）：按协议、TLS 校验策略和归一化地址（自动补 :80/:443）分组复用空闲连接，省掉每请求 TCP/TLS 握手；每地址空闲上限 8、空闲 30s 惰性+周期回收；复用连接 deadline 借出刷新/归还清除；复用连接发送失败时，仅幂等请求可换新连接重试一次。websocket 会话整条持有不进池。到上游的整体超时由顶层 `proxy.upstream_timeout`（秒，默认 20）配置。
- **响应读取**：ReadKeepAlive（Content-Length 精确读/Transfer-Encoding chunked 解码）与 ReadConnectionClose（读到 EOF）；上游错误回 500（可配 `error_page.proxy`），超时关闭。
- **缓存**（cache.go）：键为 `区名|$host$request_uri` 的 MD5；命中直接回放（跳过上游）；方法固定 GET/HEAD、`no-cache/no-store` 尊重客户端。
- **websocket**：升级请求由握手代理后整条连接交给 WebSocket 模块（见 [9-websocket.md](9-websocket.md)）。

## 测试

`modules/proxy/`（pool_test 连接池语义、proxy_read_test chunked 解码、cache_test 缓存语义）、`tests/client_test/proxy_e2e_test.go`。

## 已知限制

- 多地址按轮询选择。名单损坏、读取出错或没有可用地址时返回代理错误。名单由直接命令和审批共用跨进程写锁。没有权重、会话保持和主动探测。摘除名单不改 `proxy_pass`。`health` 是最近一分钟的网络健康：拨号、发送或读取失败是 `unhealthy`，成功读到响应（含 HTTP 4xx/5xx）是 `healthy`，没有样本或已过窗口是 `unknown`。最近一次响应码记录在 `last_http_status`，Agent 不会把最近返回 5xx 的节点当作健康备用。`healthy` 只在 `health` 为 `healthy` 时为 true。累计失败次数仍然保留。
- HTTPS 上游 `InsecureSkipVerify: true`（不校验上游证书）。
- 响应不做压缩（客户端接受压缩而上游未压时透传原文）。
