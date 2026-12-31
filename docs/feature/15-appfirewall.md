# 15. 应用防火墙

状态：✅ 已实现（GuardianWAF v0.7.0 引擎，2026-12-24 安全加固升级）

## 功能

对经过 HTTP/1.1 与 HTTP/2 管线的请求做应用层攻击检测：基于 [GuardianWAF](https://github.com/GuardianWAF/GuardianWAF) v0.7.0（零外部依赖、MIT 许可）的分词评分引擎，支持全部 13 类检测器：`sqli`、`xss`、`lfi`、`cmdi`、`xxe`、`ssrf`、`ssti`、`nosqli`、`smuggling`、`openredirect`、`graphql`、`crlf`、`ldapi`（兼容旧规则名 `sql` → `sqli`）。

## 使用

```json
"appfirewall": ["sqli", "xss", "lfi"]
"waf": {
  "mode": "enforce",
  "block_threshold": 50,
  "log_threshold": 25,
  "detectors": ["sqli", "xss", "lfi", "cmdi", "xxe", "ssrf"],
  "multipliers": { "sqli": 1.2 },
  "exclusions": [
    { "path": "/api/webhook", "detectors": ["sqli"], "reason": "signed webhook" }
  ]
}
```

- CLI 管理：`fast-https config waf --mode monitor --block-threshold 60 --log-threshold 25 --detectors sqli,xss`、`fast-https config waf show`（支持 `--dry-run`、`--yes`、`--json`）。
- 桌面端 GUI：设置页「WAF」分组支持配置模式、阻断/日志阈值与全局检测器。
- 未配置 `appfirewall` 且无 `waf` 块（或 `mode: disabled`）时不构建引擎，请求零开销放行。

## 实现方案（modules/appfirewall/）

- **引擎封装与生命周期**（`waf.go`）：`BuildWAF` 按配置快照构建引擎（AfterListen 钩子，reload 幂等重建），按 location 检测器集合去重构建隔离的 `policyEngines` 防止跨 location 评分串扰；显式关闭与 `modules/safe` / `security.headers` 重复的上游内置层；通过引用计数保护在途请求，reload/shutdown 时待在途请求结束后再关闭旧引擎；非法配置或构建失败保留旧引擎。
- **适配层与脱敏**（`adapter.go`）：把 `core.Event` 合成检测专用 `*http.Request`（body 只读零拷贝引用、绝不修改原始请求、不做破坏性 URL 解码）；安全日志路径移除查询串，替换控制字符、行分隔符和无效 UTF-8，最多保留 256 字节（含截断标记，不切断多字节字符）；路径段内的业务标识仍可能出现，不应把凭据放在 URL 路径中。遵循 `proxy.trusted_proxies` 边界提取客户端 IP。
- **配置映射与校验**（`mapping.go`、`config/internal/model/waf.go`、`config/internal/wafconf/`）：统一校验模式、阈值关系（`log_threshold < block_threshold`）、检测器名、灵敏度倍率 `(0, 5.0]` 及作用域排除规则（禁止根路径 `/` 全量免检）。
- **统计与防日志洪水**（`stats.go`）：无锁原子计数（总检测、阻断、监控命中、审计记录、放行及固定 13 类检测器分布），经 `metrics.RegisterSection("waf", ...)` 暴露于 `/runtime`；内置每 IP+事件类型安全日志限频；满 4,096 槽时每秒窗口至多扫描一次以回收过期槽位，仍满则只抑制新键日志，不改变 WAF 判定。
- **检查点**：`runtime/events/events.go` 中 location 匹配、限流、方法校验与认证之后，handler 分发之前，经 `core.Services.RejectWAF` 注入，HTTP/1.1 与 HTTP/2 共享同一入口。

## 测试

`modules/appfirewall/`、`config/internal/model/waf_test.go`、`cmd/internal/configcmd/waf_test.go`、`desktop/internal/configops/editor_test.go`：覆盖 13 类检测器、enforce/monitor/disabled 模式、per-location 策略隔离、阈值/灵敏度/排除规则、日志脱敏、统计快照、H1/H2 一致性、非法 reload 回退、高并发 reload + 幂等 shutdown（`-race`）与性能基准测试。

## 防护边界说明

- WAF 覆盖应用层 HTTP/1.1 与 HTTP/2 请求（含静态资源、反向代理与 WebSocket 握手请求）。
- 不覆盖网络层抗 DDoS、WebSocket 升级后数据帧检测及纯 TCP 转发流量。

### 纯文本文档的误报复核

仅对 POST 的完整、规范 JSON 数据块示例进行二次检查：媒体类型必须为 text/plain（可选 UTF-8），正文不超过 4096 字节，无附加内容、编码或 disposition，内部为受限字符集的有效 JSON 对象。原检查必须只报告正文中已知的两个固定启发式特征及分数。使用同一策略再次检查数据及其他请求字段；任何额外信号或不确定结果都保留原判。不会改写转发正文，也不对普通 JSON 或 HTML 免检。

复核通过保留原始分数、检测器和 request_id，action=document_rechecked、blocked=false；监控模式写 waf_monitor，强制模式写 waf_log。此处的 score 是原始证据，不是最终裁决。日志仍受限频约束。


### 可选请求追踪与拒绝来源速查（`security.request_id_header`）

在主配置顶层 `security` 段开启 `"request_id_header": true`（默认 `false`，完全兼容既有行为）后：

- 每条进入 HTTP/1.1 或 HTTP/2 管线的请求由服务端独立生成随机 UUID v4 `request_id`（不信任客户端传入的 `X-Request-ID`，不含隐私信息）；
- 响应出口以当前请求的服务端标识大小写无关覆盖写出 `X-Request-ID`，防止上游或缓存响应泄露其他请求的追踪标识；
- 同一请求在 `access.log`、`safe.log`（含 WAF 与路由限频等）中记录同一个 `request_id`，可直接执行 `go run ./tools/wafhealth --request-id "<X-Request-ID>" < logs/safe.log` 定位裁决与检测器归属。

| HTTP 状态码 | 可能来源模块 | 是否写入 `safe.log` | 开启后是否含 `X-Request-ID` | 排查入口 |
| :--- | :--- | :---: | :---: | :--- |
| `403` | 应用防火墙（WAF `enforce`） | 是（`event_type=waf_block`） | 是 | `wafhealth --request-id <ID> < safe.log` |
| `403` | 连接级 IP 黑名单（TCP 建连前） | 是（`reject_reason=blacklist`） | 否（尚未解析 HTTP） | 按客户端 IP 与时间窗查 `safe.log` |
| `405` | 路由方法限制（`allow_methods`） | 否（属路由契约） | 是 | 按 `request_id` 查 `access.log` 与站点配置 |
| `413` / `431` | 请求体/请求头超限（解析阶段） | 是（前置解析拒绝） | 否（尚未进入 `EventHandler`） | 按客户端 IP 与时间窗查 `safe.log` |
| `421` | `security.host_check=enforce` | 否 | 是 | 按 `request_id` 查 `access.log` 与 `server_name` |
| `429` | 路由级限流（`location_limit`） | 是（`reject_reason=location_limit`） | 是 | `wafhealth --request-id <ID> < safe.log` |
| `429` | 连接级全局限流（`rate_limit`） | 是（`reject_reason=rate_limit`） | 否（建连阶段拒连） | 按客户端 IP 与时间窗查 `safe.log` |
