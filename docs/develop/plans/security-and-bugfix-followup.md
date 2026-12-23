# 安全漏洞与程序缺陷修复：遗留项

修订日期：2026-12-23。状态：**待实施**。

原计划 [security-and-bugfix-plan.md](../archive/security-and-bugfix-plan.md) 的 30 项（S-01 ~ S-30）主体已随提交 `1635e72`「完成全量安全漏洞与程序缺陷修复」与 `ce14248`（上游 HTTPS 证书校验）落地，原文已移入 `archive/` 留档。本文只收 2026-12-23 逐项对照代码后**仍未闭环**的子项；修复思路沿用原计划第 2 节对应小节，这里不再重复。

## 1. 已确认修复（仅列结论，便于追溯）

| 编号 | 结论 | 主要证据 |
| --- | --- | --- |
| S-04 | 已修复 | `runtime/events/events_h2.go:51-62` 连接级拒绝设置非空 `EventWrite` 并关闭连接；`modules/safe` 已不再直接 `Conn.Read` |
| S-05 | 已修复 | H2 反代请求行降为 `HTTP/1.1`（`runtime/request/parse.go:280-283`）；`Connection` token 解析（`runtime/filters/filters.go:32-40`）；`wss` 走 TLS 连接（`modules/websocket/websocket.go:25-26`）；EOF 双端关闭；TCP 分支 `LisType`（`cmd/internal/servicecmd/handlers.go:97`） |
| S-07 | 已修复 | `runtime/request/parse.go:118-136`、`runtime/events/events_h2.go:230-232`、`runtime/response/response.go:160-162` |
| S-09（TLS 部分） | 已修复 | `ce14248`：`modules/proxy/tls.go:54-61` 默认校验证书、带 SNI、支持自定义 CA |
| S-10 | 已修复 | `modules/static/static.go:659-686` |
| S-16 | 已修复 | `cmd/internal/cli/txn.go:97-101` |
| S-17 | 热重载路径已修复 | `runtime/listener/reload.go:81-101` 使用返回错误的 `tryOpenListener` 并恢复旧监听；启动期 `Fatal`（`listener.go:126,519,543`）保留，见技术债 RT-060 |
| S-18 | 已修复 | `core/commands.go:30-47` 排序后单遍 `strings.Replacer` |
| S-19 | 已修复 | `management/operation/operation.go` 的 `read` 经 `isValidOperationID` 校验，`write` 只用内部生成的 ID |
| S-20 | 已修复 | `modules/appfirewall/waf.go:94-108` |
| S-21 | 已修复 | `infra/jsonc/path.go:215-217` |
| S-23 | 已修复 | `runtime/server/server.go:72-77` |
| S-24 | 已修复 | `runtime/request/parse.go:497-505` |
| S-26 | 已修复 | `modules/cache/cache.go:136-158` 临时文件 + `Rename` |
| S-27 | 已修复 | `modules/proxy/event_proxy.go:354-377` |
| S-29 | 已修复 | `modules/static/static.go:96,116,341-350,390-398`、`modules/rewrite/rewrite.go:24`、`modules/dev_mod/dev_mod.go:21-23` |

## 2. 遗留项

- [ ] **S-01a** [Critical] 多行 `Transfer-Encoding` 未按逗号合并 — `runtime/request/parse.go:380-389` 只处理重复 `Content-Length`（且相同值仍接受）— 按原计划 1.1 第 1 条合并或拒绝。
- [ ] **S-01b** [Critical] 前导 CRLF 剥除只作用于 `ParseHeader` 的局部切片 — `runtime/request/parse.go:415-420`；`runtime/events/events.go` 未见同步推进 `byte_row` — 确认 `headerLen`/`ParseBody` 的边界计算，并补“前导空行 + 超长头”用例。
- [ ] **S-01c** [Critical] 无 `Content-Length` 的非安全方法（POST/PUT 等）是否会把同包后续字节当正文转发未证实 — `runtime/events/events.go:282-292` 只对 GET/HEAD/OPTIONS/TRACE 清空 body — 补 pipelining 走私用例并统一处理。
- [ ] **S-02a** [Critical] 缓存命中仍“读即续期” — `modules/cache/cache_index.go:39-48` — 改为写入时确定的绝对过期（与技术债 CACHE-004 同一项）。
- [ ] **S-03a** [Critical] 缓存目录边界校验只确认了 CLI 侧 — `cmd/internal/cachecmd/cache.go:304-319,355-361` 已有受保护目录检查；`desktop/internal/cacheops/editor.go:107-115` 与 `config/internal/validate/validate.go:189-208` 是否共用同一组边界未确认 — 抽成共享校验函数，三处统一调用并补用例。
- [ ] **S-06a** [High] 非 `/` 开头的请求目标（绝对 URI）未统一规范化 — `runtime/request/normalize.go:35-48` 有限校验后原样返回 — 按原计划 1.2：提取 path+query 后走同一规范化，其余形式 400。
- [ ] **S-08a** [High] multipart 缺失 `boundary` 时 `RequestBodyValid` 返回 `true` — `runtime/request/parse.go:552-554` — 无 `Content-Length` 且 boundary 为空时返回 400。
- [ ] **S-09a** [High] `tryToParse` 仍以单个 `int` 同时表示待读字节与状态码 — `modules/proxy/proxy_read.go:47,269` — 拆成 `(need int, state parseState)`。
- [ ] **S-09b** [High] `Connection: close` 上游的 chunked 响应未解码 — `modules/proxy/event_proxy.go:308-312` 进入 `ReadConnectionClose.proxyReadAll()` — 解码后再写缓存与客户端。
- [ ] **S-09c** [High] 上游读取的内存上限未覆盖所有分支 — `modules/proxy/proxy_read.go:105,165,218,299,329` 已有部分检查 — 对头部读取与 close 分支补上限并加用例。
- [ ] **S-11a** [High] ACME 证书路径与自定义 `ssl_certificate` 的对齐未确认 — `modules/certmanager/sync.go:24-56` — 补“自定义证书路径 + 多域名 + ACME”组合用例。
- [ ] **S-12a** [High] Location 限流超容量时直接放行 — `modules/safe/counts.go:122-124` `if cl.num > cl.size { return true }` — 改为淘汰最旧条目或拒绝（fail-closed），并计数。
- [ ] **S-12b** [High] keep-alive 与 H2 流上是否按请求复检限流/黑名单未确认 — 调用链 `runtime/filters` → `modules/safe` — 补“同一连接多请求被封禁后仍放行”用例。
- [ ] **S-13a** [High] 陈旧锁仍会被直接删除，存在接管竞态 — `management/state/dir.go:168-170` — 改用 OS 文件锁（与技术债 MGT-001 同一项）。
- [ ] **S-13b** [High] 同 PID 直接重入，进程内多协程不互斥 — `management/state/dir.go:173-176` — 增加进程内互斥（与 MGT-003 同一项）。
- [ ] **S-14a** [High] `ImportLocalCA` 未做 PEM/X.509 校验，也未用绝对路径定位 `powershell`/`certutil` — `desktop/internal/view/cert_trust.go:88-107` — 导入前解析证书并确认是 CA；用 `%SystemRoot%` 下绝对路径（与 DSK-001 合并处理）。
- [ ] **S-15a** [High] 配置事务写回仍为 `0o644` — `management/txn/files.go:97` — 继承源文件权限，新建默认 `0o640`（与 MGT-011 同一项）。
- [ ] **S-15b** [Medium] 日志文件由 `0o666` 收紧到 `0o644`，未达原计划的 `0o640` — `infra/logging/logger.go:205`（与 INF-023 同一项）。
- [ ] **S-22a** [Medium] H2 空正文跳过读取的方法列表不含 `DELETE` — `runtime/events/events_h2.go:242-250` — 按原计划补齐，或以 `ContentLength == 0 && Body == http.NoBody` 判断。
- [ ] **S-25a** [Medium] 符号链接扫描遇错仍被当作“无链接”放行 — `config/internal/paths/symlink.go:20-31`、`config/internal/validate/symlink.go:31-33`、`config/internal/loader/convert.go:70-72` — 扫描失败按 `check-at-load` 策略报错（与 CFG-010 同一项）。
- [ ] **S-28a** [Medium] 托盘“退出”只调用 `app.Quit()`，不停止服务与 Monitor — `desktop/tray.go:66-70` — 与 `QuitApp`（`desktop/service.go:68-79`）走同一条停止路径。
- [ ] **S-30a** [Low-Medium] PID 文件只存整数 PID，无 `StartKey` 校验 — `cmd/internal/procctl/pid.go:46-47,75-86` — 写入并校验进程启动标识（与 CLI-014 同一项）。
- [ ] **S-30b** [Low-Medium] 配置快照去重只看配置树哈希，证书原位更新不产生新版本 — `management/cfgver/cfgver.go:153-165` — 把证书清单哈希纳入去重键。

## 3. 验收

每修一项：补能在修复前失败的用例，`go build ./... && go vet ./...`、`go vet -tags=rpm ./...`、`go test -race ./...` 全绿；涉及桌面端再跑 `cd desktop && go test ./internal/...`。全部勾完后本文移入 `archive/`。
