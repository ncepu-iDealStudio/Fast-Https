# 精简与性能优化：遗留项

修订日期：2026-12-23。状态：**待实施**。

原计划 [performance-slimming-plan.md](../archive/performance-slimming-plan.md) 的精简部分与 P0 稳定性已落地，原文已移入 `archive/` 留档。本文只收 2026-12-23 对照代码后**仍未完成或未验证**的项；背景、度量方法与原则沿用原计划第 1、7、8 节。

## 1. 已确认完成（仅列结论）

| 原计划条目 | 结论 | 证据 |
| --- | --- | --- |
| 3.1 依赖：`ants`、`collection`、`chanx`、`Jxck/*`、`viper`、`assertion`、`systray`、`logrus`、`bluemonday`、`gods`、`kardianos/service` | 已不在 `go.mod` | `go.mod` 直接依赖列表 |
| 3.1 `brotli` | **决策已变更**：不再删除，br 已接入响应协商 | `modules/compress/compress.go:32-36`、`modules/static/static.go:268-272`、`modules/proxy/compress.go:57-62` |
| 3.2 死包 / 死函数 | 已删除（2026-10-24 记录） | 原计划 3.2 执行状态 |
| P0 非法 `Content-Length` panic | 已修复 | `runtime/request/parse.go:538` |
| P0 `Authorization` 越界 | 已修复 | `modules/auth/auth.go:33-35`、`modules/auth/auth_test.go:22` |
| P0 请求协程内 `Fatal` | 已修复 | `modules/proxy/proxy_read.go:312` |
| P0 TCP `LisType` 取值不一致 | 已修复 | `runtime/listener/listener.go:282,306`、`cmd/internal/servicecmd/handlers.go:97` |
| P0 非 h2 的 ssl 端口通告 `h2` | 已修复 | `runtime/listener/listener.go:136,564` |
| P0 `TryFixHeader` 空实现 | 函数已删除 | 3.2 死函数清单 |
| P1 删除 `infra/console` 与 `runtime.Caller` | 已完成 | 目录已不存在 |
| P1 / P3 自研 `runtime/h2` 的帧日志、零窗口自旋、O(n²) 复制、`time.After` 清理、`StreamsLock` | 随自研 H2 栈整体替换为 `golang.org/x/net/http2` 而消失 | `runtime/h2/` 已不存在，H2 由 `runtime/events/events_h2.go` 接管 |
| P4 上游 keep-alive 连接池 | 已完成 | `modules/proxy/pool.go:11-71`、`pool_test.go:46` |
| P4 上游 TLS 校验可配置 | 已完成 | `ce14248`，`modules/proxy/tls.go:54-61` |
| P4 热路径 `fmt.Println` | 已移除（注释残留） | `modules/proxy/proxy_read.go:54`、`event_proxy.go:527,530` — 注释可顺手删除 |
| P5 services 原子发布 | 已完成 | `core/services.go:47` `atomic.Pointer` |
| P5 配置快照发布（架构收敛 4b） | 已完成 | `config/internal/model/snapshot.go:9-20` `atomic.Pointer[Fast_Https]`，`config.Current()` 读快照 |

## 2. 遗留项

### M0 基线（先做，后续优化以此归因）

- [ ] **PERF-001** 建立微基准：Header 解析、响应生成、gzip/br、`ByteRow` — `go test -bench`；与技术债 QA-003 同一项。
- [ ] **PERF-002** 建立 `wrk`/`hey` 静态与代理端到端基线，记录 QPS、P50/P99、allocs/op、GC，结果存档到 `docs/develop/`。

### P0 遗留

- [ ] **PERF-010** `LogRegister` 是否已彻底消除 reload 后字段重复未验证 — `runtime/dynlog/dynlog.go:53-55` — 补“多次 reload 后访问日志字段数不变”的用例。

### P1 日志降本

- [ ] **PERF-020** 日志写入改固定 worker / 有界队列，`dynlog` 字符串累加改 `strings.Builder` — `runtime/dynlog/dynlog.go:72`、`infra/logging`。
- [ ] **PERF-021** 事件热路径按日志级别短路昂贵参数求值 — `runtime/events/events.go` — 确认 `Debug()` 调用前不做字符串格式化。

### P2 HTTP/1 热路径

- [ ] **PERF-030** 响应生成改 `bytes.Buffer` + `strconv.AppendInt`，去掉仅为测试稳定输出的 `sortedHeaderKeys` — `runtime/response/response.go:77,182`。
- [ ] **PERF-031** 请求解析去掉整块 `string()` + `strings.Split` — `runtime/request/parse.go:100`；`byteRow` 的头部循环拼接 — `runtime/request/parse.go:284-290`（技术债 RT-007）。
- [ ] **PERF-032** 连接读缓冲使用 `sync.Pool` — `runtime/events`（当前 runtime 包内未见池化读缓冲）。
- [ ] **PERF-033** 静态 `getContentType` 预建扩展名表 — `modules/static/static.go:591`（技术债 STA-009）。
- [ ] **PERF-034** location 匹配精确前缀优先、正则兜底 — 未验证现状，先基准再改。

### P4 代理 I/O

- [ ] **PERF-040** 减少 `ChangeHeader`/`ReadBytes` 的全量 `string()` 拷贝 — `modules/proxy`。
- [ ] **PERF-041** 连接池容量与空闲时间可配置 — `modules/proxy/pool.go:17` 写死 `newConnPool(8, 30*time.Second)`（技术债 PRX-009）。

### P5 并发与全局配置

- [ ] **PERF-050** accept 路径的 `stopping` 改原子量，去掉每次 accept 加锁 — `runtime/server/server.go:39`。
- [ ] **PERF-051** `modules/safe` 计数分片或原子化 — 每请求写锁；与技术债 SAFE-001 一并评估。

### 结构收敛（按需）

- [ ] **PERF-060** websocket / proxy_tcp 抽取共享的上游拨号与双向转发 — `modules/websocket/websocket.go`、`modules/proxy_tcp/event_proxy_tcp.go`（技术债 PRX-026）。
- [ ] **PERF-061** `runtime/request` 只接收 Host/Port 最小接口，不再传 `*listener.Listener` — `core/event.go:60,76`。
- [ ] **PERF-062** `modules/static`、`modules/proxy` 对 `appfirewall` 的调用改为 `core.Services` 钩子注入。
- [ ] **PERF-063** 阶段 5 目录 / 入口搬迁 — 仅当发行或多入口需要时再做。

## 3. 验收

沿用原计划第 6 节：每项先有 M0 基线，再改；`go build ./...`、`go vet ./...`、`go test -race ./...`、代理 E2E 全绿；配置 JSON / CLI / 部署目录零破坏。全部勾完后本文移入 `archive/`。
