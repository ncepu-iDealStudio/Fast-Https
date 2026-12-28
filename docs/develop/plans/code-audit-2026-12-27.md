# Fast-Https 全项目代码审计报告（Bug 与优化点）

扫描日期：2026-12-27。状态：**已落地全部 Critical（C-1 ~ C-8）、绝大部分 High（含核心并发/协议/缓存/事务/Windows/Agent/Monitor/桌面/打包与 H-32 同步卸载）与 P0/P1 关键性能优化，并完成第三批 Medium/Low 缺陷集中收敛（2026-12-28）**，剩余少量长尾架构项按需推进。

## 1. 审计范围与自动化基线

本次扫描覆盖全仓库 5 大子系统全部非测试源码：
- **核心数据面**：`runtime/`、`core/`、`init/`、`fast-https.go`
- **功能模块**：`modules/` 全部 13 个模块（遵守 `AGENT.md` 规则 5，未将 `modules/safe/control.go` 控制面协议误报为死代码，仅报告其真实的并发竞态）
- **配置、管理面与 CLI**：`config/`、`management/`、`infra/`、`cmd/`
- **监控与 AI Agent**：`monitor/`、`agent/`、`agent/model/`
- **桌面端、打包构建与工具**：`desktop/`（Go + Vue3/TS）、`build/`、`tools/`、`.workflow/`

与既有文档关系：此前 2026-12-23 的横向清单见 [tech-debt-master-plan.md](tech-debt-master-plan.md)；本文基于当前最新提交（含 Agent 任务 9A–9F 与近期修复）重新全量扫描并逐行复核源码，新增并聚焦高危安全、并发、协议、Agent/Monitor 闭环、桌面端及 Windows/Linux 打包缺陷。

### 自动化验证基线（全部通过，说明下列缺陷均绕过了现有单测/静态检查）

| 检查项 | 结果 |
| --- | --- |
| `go vet ./...` / `go vet -tags=rpm ./...` / `desktop` `go vet ./...` | 全部通过 |
| 主仓全量测试 `go test -p 1 -count=1 ./...` + `-tags=rpm` 布局测试 | 全部通过 |
| 核心并发包竞态检测 `go test -race -p 1 ./core/... ./runtime/... ./modules/... ./monitor/... ./agent/... ./management/...` | 全部通过 |
| 桌面端 Go 测试 + `npm run typecheck` + `npm run i18n:check`（1439 键） | 全部通过 |
| Python 工具测试 `tools/alertlab`、`tools/loadlab` | 全部通过 |

> 说明：报告中已去重合并跨子系统重复命中的根因（如 WebSocket 未校验升级、`/..` 路径逃逸、HTTP/2 静态读错返 200 等），关键问题均已直接在源码中逐行复核确认。

---

## 2. 严重缺陷（Critical）— 建议立即修复

### C-1. [已修复] 未校验上游 `101` 即进入 WebSocket 原始隧道，导致任意反代路由全面绕过安全防护
- **位置**：[`runtime/filters/filters.go:31-38`](../../../runtime/filters/filters.go#L31-L38)、[`modules/proxy/proxy_read.go:81-84`](../../../modules/proxy/proxy_read.go#L81-L84)、[`modules/proxy/event_proxy.go:539-551`](../../../modules/proxy/event_proxy.go#L539-L551)、[`modules/websocket/websocket.go:15-120`](../../../modules/websocket/websocket.go#L15-L120)
- **根因**：`GHttpParseFilter` 仅根据客户端请求头 `Connection: Upgrade` + `Upgrade: websocket` 就设置 `ev.Upgrade = "websocket"` 与 `ev.Reuse = true`。反代读响应时 `proxy_read.go:81` 判断 `if code == 101 || rka.isUpgradeRequest()` 直接在 `\r\n\r\n` 处结束读取，且 `proxyNoCache` 从未校验上游响应状态码是否为 `101`。即便上游是普通 HTTP 接口返回 `200`/`401`/`403`/`404`，`ev.RR.CircleData` 仍保留活跃上游连接且 `ev.Reuse = true`，下一轮 `HandleEvent` 直接进入 `WebSocketHandler` 将客户端与上游 TCP/TLS 套接字原始透传。
- **影响**：攻击者可在**任意**反代路由上拿到直通上游的原始 Keep-Alive 隧道，完全绕过 WAF、Basic Auth、`allow_methods`、黑名单/限流复查、`X-Forwarded-For` 清洗、`proxy_pass` 路径前缀隔离与访问日志；对 `static` 路由发该头则会误进 `WebSocketHandler` 导致空指针保护断开连接。
- **修复**：`proxy_read.go:81` 改为仅 `if code == 101`；仅在上游明确返回 `101` 且响应头确认 `Upgrade: websocket` 时才置位专门的 `ev.Upgraded = true` 保留 `CircleData`，否则清空 `ev.Upgrade` 并正常按响应帧读取与归还/关闭连接；`ev.Upgrade != ""` 时跳过代理缓存。

### C-2. [已修复] 非标准无 `Content-Length` 的 `multipart/form-data` 读取引发 HTTP 请求走私/连接失步
- **位置**：[`runtime/events/events.go:334`](../../../runtime/events/events.go#L334)、[`runtime/request/parse.go:453-458`](../../../runtime/request/parse.go#L453-L458)、[`runtime/request/parse.go:635-662`](../../../runtime/request/parse.go#L635-L662)
- **根因**：违反 RFC 9112 §6.3（无 `Content-Length` 且无 `Transfer-Encoding` 时请求体长度必须为 0）。当请求携带 `Content-Type: multipart/form-data; boundary=X` 且无长度头时，`RequestBodyValid` 会持续从套接字读取直到出现 `X--`（且未带前缀 `--`），随后 `FixRequestFraming` 补写 `Content-Length`。
- **影响**：部署在任何合规前置代理/CDN 后方且复用 Keep-Alive 连接时，前置认为请求体为 0 并立即发送下一用户请求，而 `fast-https` 会把后续请求吞并进前一个请求体（走私/跨用户数据泄露）；合法的无体请求则会一直卡到 `body_timeout`。
- **修复**：删除无 `Content-Length`/`Transfer-Encoding` 时的 multipart 探测分支，严格遵循 RFC 9112 §6.3。

### C-3. [已修复] 站点文档根目录守卫未拦截敏感目录的“祖先目录”，可致私钥/配置/Token 泄露
- **位置**：[`management/pathguard/pathguard.go:17-79`](../../../management/pathguard/pathguard.go#L17-L79)、[`cmd/internal/cli/txn.go:57-64`](../../../cmd/internal/cli/txn.go#L57-L64)
- **根因**：`CheckRoot` 仅检查 `sameOrInside(bAbs, abs)`（拒绝 `--root` 落在禁止目录内），**漏检 `sameOrInside(abs, bAbs)`（`--root` 是禁止目录的父/祖先目录）**；`containsDotDot` 漏检末尾 `/..`；`BannedRoots` 未包含自定义 `log_root`；禁止目录尚不存在时 `EvalSymlinks` 静默失败导致符号链接/短路径下匹配失效。
- **影响**：执行 `site add --domain x --root .`（归档布局）或 `--root /etc`（RPM 布局）可通过静态服务直接对外暴露 `config/cert/root.key`、`fast-https.json`、`state/renew.token`、SQLite 库与日志。
- **修复**：同时拒绝 `sameOrInside(bAbs, abs) || sameOrInside(abs, bAbs)`，对不存在的禁止目录逐级展开已有祖先符号链接，严格拒绝路径任意段出现 `..`，并将配置的 `log_root` 加入 `BannedRoots`。

### C-4. [已修复] 配置事务在重载导致服务崩溃时，健康检查误判成功并跳过回滚
- **位置**：[`cmd/internal/cli/txn.go:68-138`](../../../cmd/internal/cli/txn.go#L68-L138)
- **根因**：`Health` 回调看到 `procctl.InspectProcess(pidPath)` 返回非 `ProcessRunning` 时无条件返回 `nil`（假设服务本来没跑），没有记录 `Reloader` 触发前服务是否在运行。
- **影响**：服务正在运行时执行 `config apply` / `site update`，若新配置导致重载/重启期间进程崩溃退出，事务不会回滚而是标记 `succeeded` 并保存坏配置快照，服务永久宕机。
- **修复**：在闭包中记录 `wasRunning`；当 `wasRunning && st != procctl.ProcessRunning` 时返回 `svcctl.ErrNotRunning` 触发自动回滚。

### C-5. [已修复] Agent `metrics.db` 在达到 32 MiB 上限后永久陷入 `SQLITE_FULL` 死循环
- **位置**：[`agent/resource_history.go:16-24`](../../../agent/resource_history.go#L16-L24)、[`agent/resource_history.go:293-419`](../../../agent/resource_history.go#L293-L419)
- **根因**：
  1. `openHistory` 硬限制 `page_size=4096; max_page_count=8192`（仅 **32 MiB**），但 6 张表允许最多 84,528 行 JSON（满载约 65–85 MiB）。
  2. `historyBudget.remaining` 每次写入只减 1，完全忽略 `len(record.sites)`（最多 256 个站点），多站点下几分钟即写爆 32 MiB。
  3. 同一事务中所有 `INSERT`/`UPSERT` 都在裁剪 `DELETE` 之前执行；一旦 `INSERT` 报 `SQLITE_FULL`，`defer tx.Rollback()` 回滚所有删除并关闭重开 DB，下次写入再次先 `INSERT` 再次失败，永久锁死。
- **影响**：多站点或长期运行实例永久丧失资源与逐站点监控历史，需手动删库恢复。
- **修复**：先裁剪再插入；捕获 `SQLITE_FULL` 时先提交独立清理事务释放页面；站点表裁剪预算按 `len(record.sites)` 扣减；合理提高 `max_page_count` 或降低保留行数/改用紧凑数值列。

### C-6. [已修复] `latest.json` 超过 64 KiB 导致 Agent 静默失明（清观测、停历史、停告警升级、停假死恢复）
- **位置**：[`agent/observation.go:21-65`](../../../agent/observation.go#L21-L65)、[`agent/observation.go:132-148`](../../../agent/observation.go#L132-L148)、[`monitor/evidence.go:57-101`](../../../monitor/evidence.go#L57-L101)
- **根因**：`monitor/evidence.go` 把完整的 `l.Upstream`（含全量 `ActiveProbes`）和 `l.Rates`（含直方图桶）拷贝进 3 条 `Evidence.History`，令 `latest.json` 体积膨胀 4 倍（约 35–40 个探针或 70–80 个站点即可超 64 KiB）。`loadObservation` 遇到 `len(raw) > maxObservation` 时无任何错误或日志直接返回 `(nil, 1s, nil)`，`refreshObservation` 随即锁死活跃恢复模拟并执行 `DELETE FROM agent_observation WHERE id=1`。
- **影响**：较大规模部署下 Agent 全链路静默失效且无日志告警。
- **修复**：`monitor/evidence.go` 的 `Signal` 裁剪掉 `ActiveProbes` 与直方图桶数组（`agent/triage.go` 仅消费汇总字段）；调大 `maxObservation`（如 512 KiB–1 MiB）并在超限时限频告警而非静默清空。

### C-7. [已修复] Windows 安装程序勾选自定义项会破坏 `$INSTDIR`、确认非空目录直接崩溃
- **位置**：[`build/installer/windows/wizard.ps1:776-787`](../../../build/installer/windows/wizard.ps1#L776-L787)、[`build/installer/windows/wizard.ps1:1085-1105`](../../../build/installer/windows/wizard.ps1#L1085-L1105)、[`build/installer/windows/fast-https.nsi:140-150`](../../../build/installer/windows/fast-https.nsi#L140-L150)、[`build/installer/windows/fast-https.nsi:203-239`](../../../build/installer/windows/fast-https.nsi#L203-L239)
- **根因**：
  1. `fast-https.nsi` 把 `SC_DESKTOP`/`SC_STARTMENU`/`SC_PATH` 定义为编译期 `!define`，运行时 `/DSC_*=0` 完全无效；且 `New-EngineProcess` 将 `$extra` 拼在 `/D=$dest` 之后，NSIS 要求 `/D=` 必须在最后并把后续全部参数吞作安装路径，导致装入 `C:\Program Files\Fast-Https /DSC_DESKTOP=0`。
  2. `wizard.ps1:1091` 判断 `[System.Windows.Forms.MessageBoxResult]::Yes`，但 .NET WinForms 中不存在该类型（应为 `[System.Windows.Forms.DialogResult]::Yes`），点击确认非空目录直接抛异常中断安装。
- **修复**：改为 `DialogResult::Yes`；在 NSIS 中用 `FileFunc.nsh` 的 `${GetParameters}`/`${GetOptions}` 解析运行期开关（如 `/NO_DESKTOP`），并在 `New-EngineProcess` 中置于 `/D=` 之前。

### C-8. [已修复] 桌面端编辑 `http.include` 丢弃全部站点文件、单改 `waf.detectors` 被误删、`OpenPath` 存在任意命令/URL 执行风险
- **位置**：[`desktop/internal/configops/editor.go:217`](../../../desktop/internal/configops/editor.go#L217)、[`desktop/internal/configops/editor.go:349-377`](../../../desktop/internal/configops/editor.go#L349-L377)、[`desktop/internal/cli/cli.go:154-157`](../../../desktop/internal/cli/cli.go#L154-L157)、[`desktop/frontend/src/views/settings/index.vue:135-145`](../../../desktop/frontend/src/views/settings/index.vue#L135-L145)、[`desktop/internal/view/state.go:774-790`](../../../desktop/internal/view/state.go#L774-L790)
- **根因**：
  1. `parseFieldValue` 对列表字段写入 `[]string`，但 `cli.AsSlice` 只断言 `[]any`；编辑 `http.include` 时 `buildCandidate` 得到空切片，不拷贝任何站点文件；编辑 `waf.detectors` 时 `pruneEmptyWAF` 误判为空并删除整个 `waf` 块；前端 `ConfigField` 的 `pathlist` 浏览按钮未传行号，选择一次即覆盖全部条目。
  2. `OpenPath(path)` 未校验入参直接传给 `rundll32 url.dll,FileProtocolHandler`，违背 `desktop/service.go:96-99`（`OpenRepo`）中明确声明的「禁止前端打开任意链接/程序」安全边界。
- **修复**：新增兼容 `[]string` 与 `[]any` 的切片读取工具并保留子目录与非 `conf.d` include 路径；为 `pathlist` 浏览事件传递行索引；将 `OpenPath` 拆分为严格校验本地已存在目录的 `OpenDir` 与校验 `http/https` 白名单的 `OpenSiteURL`。

---

## 3. 高危缺陷（High）

### 安全与认证授权
1. **[已修复] 控制面 `/control/rate-limit` 在 401/403 响应中泄露全部实时运行状态**（[`cmd/control_endpoint.go:154-162`](../../../cmd/control_endpoint.go#L154-L162)）：鉴权/回环校验失败时仍调用 `currentControlResponse(...)`，把 `Server` 身份、限流值、`owner`、连接数与能力清单直接返回给未认证本机进程。应返回最小错误结构体。
2. **[已修复] `cfgdiff` 与操作审计日志明文泄露 `proxy_set_header` 凭据**（[`management/cfgdiff/diff.go:96-165`](../../../management/cfgdiff/diff.go#L96-L165)、[`management/redact/redact.go:72-93`](../../../management/redact/redact.go#L72-L93)）：修改 `Authorization`/`Cookie`/`X-Api-Key` 的 `HeaderValue` 时，`diffMap` 递归到 `HeaderValue` 键名不再匹配敏感键，导致终端、JSON 与 `state/operations/op_*.json` 落盘明文密钥；此外 `redact.go` 漏掉敏感键下的切片/嵌套容器值及 `x-goog-api-key`、`model_key`、`model_external_key`。
3. **[已修复] 未校验站点名导致的路径穿越与 `site show` 明文泄密**（[`cmd/internal/sitecmd/site.go:534-556`](../../../cmd/internal/sitecmd/site.go#L534-L556)、[`config/internal/sitefile/site.go:268-281`](../../../config/internal/sitefile/site.go#L268-L281)、[`management/siteops/location.go:183-429`](../../../management/siteops/location.go#L183-L429)、[`modules/site/site.go:56-64`](../../../modules/site/site.go#L56-L64)）：`site.Find`、`SnapshotServer`、`RunShow`、`location list/delete/set` 均未调用 `ValidateName`，允许 `site show ../fast-https` 越界读取并原样打印未脱敏的密码与请求头。
4. **[已修复] `NormalizePath` 保留前导 `/..` 导致 `proxy_pass` 带 URI 前缀时可路径穿越逃逸**（[`runtime/request/normalize.go:100-150`](../../../runtime/request/normalize.go#L100-L150)、[`modules/proxy/upstream_path.go:13-36`](../../../modules/proxy/upstream_path.go#L13-L36)）：`location /` 配 `proxy_pass http://backend/app/` 时，请求 `/../admin` 会被拼为 `/app/../admin` 发往上游，逃逸 `/app/` 前缀限制。
5. **[已修复] 共享代理缓存投毒与跨用户泄露（`206`/`304`/`Vary`/`Set-Cookie`/重复上游头）**（[`modules/proxy/cache.go:49-199`](../../../modules/proxy/cache.go#L49-L199)、[`runtime/response/response.go:159-169`](../../../runtime/response/response.go#L159-L169)）：`any:<ttl>` 下攻击者发 `Range: bytes=0-0` 或 `If-None-Match` 可将 `206`/`304` 写入共享缓存使正常用户 DoS；`Vary` 未处理 `*, Accept-Encoding` 及 `Origin`/`Cookie`/`Accept`；含 `Set-Cookie` 的响应体仍被缓存；`HttpResParse` 覆盖同名头会导致多行 `Cache-Control: private` 被后续头覆盖。
6. **[已修复] Location 正则匹配作用于 `Path + Query`，引发路由混淆与鉴权绕过**（[`runtime/filters/filters.go:96-131`](../../../runtime/filters/filters.go#L96-L131)）：`PathRe` 匹配含 `?query` 的整串，导致 `^/login$` 带参数失效，且无鉴权的 `^/.*\.css$` 规则会被 `/admin/secret?x=.css` 命中绕过保护。应只对 `pathOnly` 匹配，同时保留原始 query。
7. **[已修复] `modules/static` 目录 301 重定向绕过隐藏路径保护与 `symlink_policy=reject`**（[`modules/static/static.go:458-478`](../../../modules/static/static.go#L458-L478)、[`modules/static/static.go:682-701`](../../../modules/static/static.go#L682-L701)）：`directoryRedirect` 先于 `hiddenPathSegment` 和 `symlinkBlocked` 直接 `os.Stat`，可枚举 `/.git` 或外部符号链接目录（301 vs 404 侧信道），且不写访问日志。
8. **[已修复] 请求/响应头解析边界缺陷（首尾裸 CR/LF 被 Trim 吞掉、非法头名、重复头覆盖）**（[`runtime/request/parse.go:344-410`](../../../runtime/request/parse.go#L344-L410)、[`runtime/response/response.go:110-165`](../../../runtime/response/response.go#L110-L165)）：`parseHeaderLine` 先 `bytes.TrimSpace` 再查 `\r\n`，使头值首尾裸 `\r`/`\n` 被悄悄放行；未校验头名 `tchar`；多个 `X-Forwarded-For`/`Accept-Encoding`/`Expect` 头直接覆盖前值而非按 RFC 9110 §5.3 合并；响应解析器不校验状态行与冲突 `Content-Length`。

### 核心数据面、并发与稳定性
9. **[已修复] HTTP/2 优雅停机立即强杀活跃流且存在 `net.Conn` FD 泄漏**（[`runtime/events/events_h2.go:92-113`](../../../runtime/events/events_h2.go#L92-L113)、[`runtime/events/events_h2.go:380-405`](../../../runtime/events/events_h2.go#L380-L405)）：`srv.Shutdown` 关闭 `singleConnListener` 后 `srv.Serve` 立即返回，紧接着执行 `_ = srv.Close()` 直接掐断仍在排空的 H2 流；若关闭发生在 `Accept` 前则 `conn` 泄漏。需等待 `srv.Shutdown` 完成后再 `Close` 并兜底关闭未 `Accept` 的 `conn`。
10. **[已修复] HTTP/2 静态大文件 `HEAD` 全量读入内存导致 OOM，且 H2 读错静默返回空体 `200 OK`**（[`modules/static/static.go:269-358`](../../../modules/static/static.go#L269-L358)、[`modules/static/static.go:706-718`](../../../modules/static/static.go#L706-L718)、[`runtime/events/events_h2.go:180-188`](../../../runtime/events/events_h2.go#L180-L188)、[`runtime/events/events_h2.go:394-403`](../../../runtime/events/events_h2.go#L394-L403)）：H2 `HEAD` 与压缩路径未跳过 `io.ReadAll`/`CompressReader`，并发 `HEAD` 大文件会零带宽打爆内存；返回 `-10` 时 H2 不写错误响应，被 `statusFromFirstLine("")` 默认写成 `200 OK` 空体。
11. **[已修复] 热重载期间 `SiteCounter.meta` 存在无锁数据竞争**（[`runtime/metrics/sites.go:115-120`](../../../runtime/metrics/sites.go#L115-L120)、[`runtime/metrics/sites.go:219-222`](../../../runtime/metrics/sites.go#L219-L222)）：`SyncConfiguredSites` 原地改写活跃 `SiteCounter.meta`（含 `Upstreams` 切片头），与 `/runtime` 无锁并发读构成数据竞争。
12. **[已修复] 启动信号注册过早导致 `WaitGroup` 负数 panic 及 `s.Listens` 竞态**（[`runtime/server/server.go:71-104`](../../../runtime/server/server.go#L71-L104)、[`runtime/server/server.go:494-505`](../../../runtime/server/server.go#L494-L505)）：`ServerInit` 在 `s.Wg.Add(1)`、`ListenWithCfg()`、`initModules()` 之前即启动信号监听协程，启动期间收到 `SIGTERM` 会 panic，收到 `SIGINT` 会与初始化并发竞态。
13. **[已修复] 热重载新增端口时分配重复 `ListenCfg.ID`，覆写已有端口限流桶**（[`runtime/listener/reload.go:8-50`](../../../runtime/listener/reload.go#L8-L50)、[`runtime/listener/listener.go:325-335`](../../../runtime/listener/listener.go#L325-L335)、[`modules/safe/counts.go:34-61`](../../../modules/safe/counts.go#L34-L61)）：`processListenData` 局部从 0 编号，分别处理已有与新增端口导致 ID 冲突，`safe.countsInit` 覆盖原有路由限流器。
14. **[已修复] 省略 `ssl_certificate` 自动证书路径时加载失败，且 `tryListenSsl` 吞掉证书错误继续监听**（[`runtime/listener/certs.go:141-160`](../../../runtime/listener/certs.go#L141-L160)、[`runtime/listener/listener.go:562-569`](../../../runtime/listener/listener.go#L562-L569)）：校验允许省略路径由 `CertInit` 生成默认证书，但运行期未补全默认路径导致 `tls.LoadX509KeyPair("", "")` 失败，而 `tryListenSsl` 仅打 Debug 日志仍返回成功，打开无证书 TLS 端口。
15. **[已修复] 反代 HTTP/1.1 响应未剥离逐跳头、EOF 帧上游致客户端假死、非 Keep-Alive 1xx/chunked 损坏**（[`modules/proxy/event_proxy.go:240-285`](../../../modules/proxy/event_proxy.go#L240-L285)、[`modules/proxy/event_proxy.go:539-546`](../../../modules/proxy/event_proxy.go#L539-L546)）：上游 EOF 定界响应不补 `Content-Length` 却对客户端保持 `ev.Reuse = true` 造成挂死；透传 `Connection: close` 与客户端复用状态冲突；`ReadConnectionClose` 吞掉 `ReadChunked` 错误且误将 1xx 当最终响应。
16. **[已修复] WebSocket 与 TCP 代理误用 `SetDeadline` 替代 `SetReadDeadline`，定时掐断活跃单向流**（[`modules/websocket/websocket.go:43-115`](../../../modules/websocket/websocket.go#L43-L115)、[`modules/proxy_tcp/event_proxy_tcp.go:14-100`](../../../modules/proxy_tcp/event_proxy_tcp.go#L14-L100)）：单向持续传输时读侧不返回、写侧持续触发，到达 `tunnel_idle_timeout` 时写操作因读侧设定的统一 `SetDeadline` 超时断连；且 `ProxyEventTcp` 建连无超时、双协程均未 `WaitGroup` 回收。
17. **[已修复] `modules/safe` 限流器满容量时每次新 IP 持全局锁全表 O(N) 扫描，可致 CPU 打满 DoS**（[`modules/safe/limit.go:102-137`](../../../modules/safe/limit.go#L102-L137)、[`modules/safe/counts.go:112-159`](../../../modules/safe/counts.go#L112-L159)、[`cmd/internal/servicecmd/handlers.go:101-106`](../../../cmd/internal/servicecmd/handlers.go#L101-L106)）：满表且条目未过期时每次请求全扫 10 万/6.5 万条目；且 `rejectConn` 先查限流再查黑名单，黑名单 IP 可把限流表打满并误记 429。
18. **[已修复] `certmanager` 启停竞态与非原子落盘可损坏证书/私钥配对**（[`modules/certmanager/manager.go:162-197`](../../../modules/certmanager/manager.go#L162-L197)、[`modules/certmanager/manager.go:414-431`](../../../modules/certmanager/manager.go#L414-L431)）：`Reconcile` 在 `m.cancel` 赋值前即发布 `activeManager`，并发 `Stop()` 发生数据竞争并泄漏 ACME 协程；`commit()` 分两步写 key 和 cert 且无互斥/回滚，失败或并发时造成磁盘 cert/key 不匹配。
19. **[已修复] `modules/safe/control.go` 与热重载存在并发窗口，静默丢失控制面黑名单/限流覆盖**（[`modules/safe/control.go:43-99`](../../../modules/safe/control.go#L43-L99)、[`modules/safe/control_reset.go:48-82`](../../../modules/safe/control_reset.go#L48-L82)、[`modules/safe/blacklist.go:118-129`](../../../modules/safe/blacklist.go#L118-L129)）：`AddBlacklist` / `SetGlobalRateLimit` 先改数据面再锁 `runtimeOverlay`，若中途触发 `reload`，数据面被配置重置覆盖而 `runtimeOverlay` 仍显示已生效，出现「控制面报生效、数据面未拦截」脑裂。

### 配置事务、JSONC 与 Windows/Linux 平台缺陷
20. **[已修复] JSONC Patcher 处理尾随逗号文件时破坏语法，未闭合 `/*` 留末字节**（[`infra/jsonc/jsonc.go:53-68`](../../../infra/jsonc/jsonc.go#L53-L68)、[`infra/jsonc/path.go:196-324`](../../../infra/jsonc/path.go#L196-L324)）：`StripComments` 把尾随逗号抹成空格，导致 `deleteMember`/`deleteElem` 删除带尾随逗号的唯一成员时残留 `{,\n}`/`[,\n]` 非法语法，`insertElem` 也产生双逗号；未闭合 `/*` 漏抹最后一个字节导致 `{"a":1 /* }` 被当成合法 JSON。
21. **[已修复] 配置事务回滚复用已取消的 `ctx`、切换后遗漏补偿、文件权限被降级为 `0644`**（[`management/txn/txn.go:173-270`](../../../management/txn/txn.go#L173-L270)、[`management/txn/txn.go:330-370`](../../../management/txn/txn.go#L330-L370)、[`management/txn/files.go:38-146`](../../../management/txn/files.go#L38-L146)）：重载超时后 `compensate` 传入已取消 `ctx` 致回滚必败；`switchFiles` 后发生错误/取消未调用 `compensate` 且 `defer` 删掉了备份；`listJSONRel` 备份了非托管文件（如 `cert/acme/*.json`）且 `switchFiles` 硬编码 `0644` 破坏 `0600` 私密权限；固定 `.write-probe` 并发误报无权限；`Lock()` 失败令操作记录永久停在 `running`。
22. **[部分修复：已加 `os.SameFile` 身份复检与写锁失败清理；同进程重入保留给事务内嵌套调用] 状态目录文件锁存在 TOCTOU 竞态与同进程并发绕过**（[`management/state/dir.go:131-183`](../../../management/state/dir.go#L131-L183)）：双进程同时接管死锁时会互相 `os.Remove` 删掉对方刚建好的活锁；同进程多协程命中 `held.PID == rec.PID` 直接返回空释放函数，完全失去互斥。
23. **[已修复] Windows 非管理员启动因 `Global\` 事件命名空间失败，且 `ERROR_ACCESS_DENIED` 被误判为进程已死**（[`cmd/internal/servicecmd/watchdog_windows.go:25-101`](../../../cmd/internal/servicecmd/watchdog_windows.go#L25-L101)、[`cmd/internal/procctl/process_windows.go:15-28`](../../../cmd/internal/procctl/process_windows.go#L15-L28)、[`management/state/alive_windows.go:12-26`](../../../management/state/alive_windows.go#L12-L26)）：普通用户在交互会话创建 `Global\FastHttps.*` 报 `ERROR_ACCESS_DENIED` 直接中止启动；同时普通用户检测高权限服务进程时将 `ERROR_ACCESS_DENIED` 误判为死进程，进而**删除活跃服务的 `fast-https.pid` 或抢占状态锁**。

### Monitor 与 Agent 缺陷
24. **[已修复] 默认 Monitor 周期（5s/1s）下 `generateAdjustmentsForTask` 永远无法产出限流/连接数调节建议**（[`agent/adjustment.go:213`](../../../agent/adjustment.go#L213)、[`agent/adjustment.go:814-927`](../../../agent/adjustment.go#L814-L927)、[`monitor/overload.go:305-340`](../../../monitor/overload.go#L305-L340)）：`task.context` 中 `overload` 实际嵌套在 `monitor_observation` 下导致解包恒为 `nil`；回退到 `task.observation` 时默认 5s×3=15s（或 1s×5=5s）均小于硬阈值 `minSustainedSecs = 30.0`，`ConsecutiveBad` 保持 0 永远无法触发；另未跳过已 `Drained` 的不健康上游且未填充 `ProcessRSSBytes`。
25. **[已修复] 单条孤立的过期审批行永久卡死 Agent 全部任务诊断**（[`agent/expiration.go:38-45`](../../../agent/expiration.go#L38-L45)、[`agent/decide.go:44`](../../../agent/decide.go#L44)）：`expireApprovals` 每次诊断周期先执行，若任一过期审批对应的任务已不在 `WAITING_APPROVAL`，`Scan` 报 `sql.ErrNoRows` 导致整事务回滚，下一轮每 2 秒无限重演并阻断所有后续事件诊断与计划生成。
26. **[部分修复：已阻断瞬时读错误删观测] Windows 缺少 `FILE_SHARE_DELETE` 引发轮转/覆盖冲突，且临时读错直接清空 `agent_observation`**（[`monitor/events.go:130-209`](../../../monitor/events.go#L130-L209)、[`agent/observation.go:49-148`](../../../agent/observation.go#L49-L148)）：Agent 高频以标准 `os.Open` 读 `latest.json` 与 `events.jsonl` 会阻止 Windows `os.Rename`，导致 Monitor 丢弃事件或写失败；且 `refreshObservation` 在遇到瞬时 `readErr != nil` 时未提前返回，直接锁死恢复模拟并执行 `DELETE FROM agent_observation WHERE id=1`。
27. **[已修复] Monitor 冷却抑制初始告警却仍置位状态，产生孤立 `*_recovered` 误报人工介入**（[`monitor/overload.go:313-334`](../../../monitor/overload.go#L313-L334)、[`monitor/overload.go:456-480`](../../../monitor/overload.go#L456-L480)、[`agent/decide.go:161-175`](../../../agent/decide.go#L161-L175)）：5 分钟冷却期内再次过载/磁盘告急时初始事件被抑制，但 `overloadActive`/`diskLowActive` 仍置 `true`，恢复时发出无对应开启事件的 `*_recovered`，被 Agent 判为 `unmatched_recovery` 升级至 `WAITING_HUMAN`。
28. **[已修复] 日志 Tailer 在原地截断时重放全部历史归档、存在 Lstat/Open TOCTOU 且单行/批量内存无上限**（[`agent/tail.go:24-118`](../../../agent/tail.go#L24-L118)）：`info.Size() < offset` 走入归档补读，因所有 `.3/.2/.1` 身份均不匹配原文件，结果将全部历史归档（可达 40 MiB）全量重新回放；`ReadBytes('\n')` 无长度限制有 OOM 风险。

### 桌面端与打包发布缺陷
29. **[已修复] 桌面端设置页 `basic` 分组（`pid` 与 `log_root`）成死代码不可见，`acme.challenge` 选项与 3 个布尔默认值和服务端相反（违反 Rule 6）**（[`desktop/frontend/src/views/settings/index.vue:61-72`](../../../desktop/frontend/src/views/settings/index.vue#L61-L72)、[`desktop/internal/configops/editor.go:53-77`](../../../desktop/internal/configops/editor.go#L53-L77)、[`desktop/internal/configops/editor.go:506-517`](../../../desktop/internal/configops/editor.go#L506-L517)）：
    - `index.vue:64` 过滤掉 `basic` 组仅有的 `pid` 与 `log_root`，导致整组永不渲染、`log_root` 无法在 GUI 编辑。
    - `acme.challenge` 提供了服务端校验直接拒绝的 `dns-01` 且漏掉 `auto`；`proxy.preserve_host`、`acme.fallback_self_signed`、`security.headers.nosniff` 服务端默认 `true`，GUI 却展示为 `false`。
30. **[已修复] Monitor 时间轴丢弃全部 Agent 审计事件，上游详情面板渲染 `upstreams: NaN`**（[`desktop/frontend/src/views/monitor/composables/useMonitorData.ts:40-54`](../../../desktop/frontend/src/views/monitor/composables/useMonitorData.ts#L40-L54)、[`desktop/frontend/src/views/monitor/composables/useMonitorData.ts:136-165`](../../../desktop/frontend/src/views/monitor/composables/useMonitorData.ts#L136-L165)、[`desktop/frontend/src/views/monitor/components/DetailPanel.vue:42-45`](../../../desktop/frontend/src/views/monitor/components/DetailPanel.vue#L42-L45)）：前端按 `created_at` 解析而 CLI 输出字段是 `at`；`DetailPanel` 对 `upstreams` 数组执行 `Number(v)` 渲染出 `NaN`。
31. **[已修复] Windows 证书弹窗「打开目录」错开 `.crt` 文件、私钥路径恒显示 `—`，`ImportLocalCA` 吞掉 `certutil` 失败**（[`desktop/frontend/src/components/common/TrustDialog.vue:15-76`](../../../desktop/frontend/src/components/common/TrustDialog.vue#L15-L76)、[`desktop/internal/view/cert_trust.go:100-115`](../../../desktop/internal/view/cert_trust.go#L100-L115)）：应传 `guide.dirPath` 并用模板插值替代死 `#trustKeyPath`；`Start-Process` 需加 `-PassThru` 返回 `$p.ExitCode` 并隐藏控制台窗口。
32. **[已修复] Windows 安装/卸载竞态与 `-AutoInstall` 不可用**（[`build/installer/windows/fast-https.nsi:114-126`](../../../build/installer/windows/fast-https.nsi#L114-L126)、[`build/installer/windows/wizard.ps1:762-795`](../../../build/installer/windows/wizard.ps1#L762-L795)）：`.onInit` 异步启动后立刻 `Quit` 删除 `$PLUGINSDIR` 造成竞态；卸载未传 `_?=<dir>` 导致父进程秒退 0 误报成功；`-AutoInstall` 在 `function Run-Engine` 定义前调用直接报找不到命令。
33. **[已修复] Linux 打包脚本多处缺陷与 CRLF 违反 `AGENT.md` Rule 1**（[`build/packaging/linux/preremove.sh:31`](../../../build/packaging/linux/preremove.sh#L31)、[`build/packaging/repo/publish-repo.sh:134-136`](../../../build/packaging/repo/publish-repo.sh#L134-L136)、[`build/packaging/repo/apt/fast-https.list`](../../../build/packaging/repo/apt/fast-https.list)、[`build/packaging/repo/yum/fast-https.repo`](../../../build/packaging/repo/yum/fast-https.repo)）：
    - `preremove.sh:31` 的 `"$BIN "` 缺少通配符 `*`，无法匹配带参数进程。
    - 已实测验证 `fast-https.list`、`fast-https.repo`、`agent.json`、`monitor.json` 均为 **CRLF**，发布到 APT/YUM 源后会导致 `%0D` 404 或解析失败，且未被 `.gitattributes` 与 `tests/packaging/lf_test.go` 覆盖。
    - `publish-repo.sh:135` 把 GPG key ID 传给 `abuild-sign -k`（需 `.rsa` 私钥路径），开启签名时在 Alpine 阶段直接退出。

---

## 4. 中危缺陷（Medium）汇总

### 数据面与功能模块
- **[已修复] 大小写敏感 `Host` 匹配**（[`runtime/filters/filters.go:75-86`](../../../runtime/filters/filters.go#L75-L86)）：`Host: Example.COM` 在 `host_check=enforce` 下误报 421，在 `off` 下错落默认站点。
- **[已修复] Slowloris 无总截止时间、O(N²) 增量头重解析与 H1 未提前校验 `Content-Length`**（[`runtime/events/events.go:250-369`](../../../runtime/events/events.go#L250-L369)）：每字节重置超时且每次从头 `ParseHeader`；无 `Expect: 100-continue` 时读完 `max_body_size` 才返 413。
- **Keep-Alive 复用标记 `ev.Reuse` 未清理**（[`runtime/events/events.go:40-70`](../../../runtime/events/events.go#L40-L70)、[`core/event.go:170-185`](../../../core/event.go#L170-L185)）：各拒绝路径调 `WriteResponseClose` 未复位 `ev.Reuse = false`，引发对已关套接字再次读取并刷警告日志。
- **HTTP/2 早期拒绝流绕过 `ConnFilter`**（[`runtime/events/events_h2.go:132-178`](../../../runtime/events/events_h2.go#L132-L178)）：黑名单/限流检查位于 431/413/400/408 校验之后，已建连客户端可无限发畸形流绕过限流与封禁。
- **站点出流量 `out_bytes_total` 统计失真**（[`runtime/events/events.go:118-120`](../../../runtime/events/events.go#L118-L120)）：H1 静态直出流始终记 0，`HEAD` 又多算未发送的 `Res.Body`。
- **[已修复] 累计直方图快照可能非单调**（[`runtime/metrics/histogram.go:44-74`](../../../runtime/metrics/histogram.go#L44-L74)）：并发更新多桶时可能读出 `le=1ms > le=5ms`。
- **`NormalizePath` + `encodeRequestTarget` 破坏反代路径中的 `%23`/`%25`/`%2F`**（[`runtime/request/normalize.go:52-76`](../../../runtime/request/normalize.go#L52-L76)、[`runtime/request/parse.go:258-285`](../../../runtime/request/parse.go#L258-L285)）。
- **`CertInit` 在 Windows 遇通配符 `*.example.com` 文件名非法导致启动失败、仅查 cert 不查 key、后台缓存过期协程不可停止**（[`init/autocert.go:56-90`](../../../init/autocert.go#L56-L90)、[`init/init.go:23-48`](../../../init/init.go#L23-L48)）。
- **[部分修复：`DefaultHosts()` 改为单次原子读] `listen` 字符串切分与校验不一致（`Split(" ")` vs `Fields`）及 `DefaultHosts()` 两次非原子读快照**（[`runtime/listener/listener.go:197-293`](../../../runtime/listener/listener.go#L197-L293)）。
- **[已修复] `Proxy.Read/Write/Close` 拷贝后闭包绑定旧实例导致 `isClosed()` 恒为 `false`**（[`modules/proxy/event_proxy.go:88-165`](../../../modules/proxy/event_proxy.go#L88-L165)、[`modules/proxy/event_proxy.go:405-415`](../../../modules/proxy/event_proxy.go#L405-L415)）。
- **`ReadKeepAlive` 在 `(n>0, io.EOF)` 丢尾部字节、`parseChunked` 吞掉超时错失故障切换、`(0,nil)` 误判上游健康**（[`modules/proxy/proxy_read.go:170-335`](../../../modules/proxy/proxy_read.go#L170-L335)）。
- **`proxy_set_header Connection` 破坏客户端 Keep-Alive、`proxy_cache` 屏蔽多节点故障转移、`$proxy_host` 多节点陈旧**（[`modules/proxy/event_proxy.go:593-676`](../../../modules/proxy/event_proxy.go#L593-L676)）。
- **[部分修复：已修复 IPv6 无端口拨号与 TLS SNI 去方括号] IPv6 无端口上游（`http://[::1]/`）拨号与 TLS SNI 失败；省略默认端口时监控指标与 drain 键分裂**（[`modules/proxy/event_proxy.go:136-148`](../../../modules/proxy/event_proxy.go#L136-L148)、[`modules/proxy/tls.go:29-37`](../../../modules/proxy/tls.go#L29-L37)、[`modules/proxy/metrics.go:103-116`](../../../modules/proxy/metrics.go#L103-L116)）。
- **[部分修复：已修复 `Touch` 过期复活与 `hotPut` 更新路径 LRU 驱逐] `modules/cache` 缓存竞态：`Touch` 复活过期条目、`hotPut` 更新路径突破 64MB 上限、`ExpireCache` 误删并发新写入条目、覆写失败清空有效配额**（[`modules/cache/cache_index.go:39-48`](../../../modules/cache/cache_index.go#L39-L48)、[`modules/cache/cache.go:126-386`](../../../modules/cache/cache.go#L126-L386)）。
- **[已修复] 代理压缩未将强 `ETag` 转为弱 `W/"..."`**（[`modules/proxy/compress.go:19-74`](../../../modules/proxy/compress.go#L19-L74)）。
- **[已修复] `modules/static` Windows NTFS ADS (`::$DATA`) 与冒号设备名绕过、`symlinkBlocked` 在 `filepath.Rel` 报错时 fail-open、根盘符前缀双斜杠 bug**（[`modules/static/static.go:535-588`](../../../modules/static/static.go#L535-L588)、[`modules/static/symlink.go:19-46`](../../../modules/static/symlink.go#L19-L46)）。
- **[已修复] 全局限流配 `limit > 0` 且 `burst == 0` 时拦截 100% 流量**（[`modules/safe/limit.go:45-58`](../../../modules/safe/limit.go#L45-L58)）。
- **[已修复] ACME 账户目录名在 Windows 上遇带端口 CA URL (`localhost:14000`) 建目录失败**（[`modules/certmanager/issuer.go:186-191`](../../../modules/certmanager/issuer.go#L186-L191)）。
- **[已修复] WAF 日志限流表满时整表清空，允许高基数 IP 绕过刷盘保护**（[`modules/appfirewall/stats.go:142-158`](../../../modules/appfirewall/stats.go#L142-L158)）。
- **`modules/site` 固定 `.tmp` 并发冲突、未 trim 站点名、未拒 Windows 保留设备名、多目录重复创建**（[`modules/site/site.go:32-178`](../../../modules/site/site.go#L32-L178)）。

### 配置、管理面、CLI 与 Agent/Monitor
- **[已修复] 候选树路径校验绕过**：`containsDotDot` 先 `Clean` 再查 `..`；悬空符号链接绕过 `WithinRoot`（[`config/internal/paths/candidate.go:52-92`](../../../config/internal/paths/candidate.go#L52-L92)）。
- **[部分修复：已加 `WriteAtomic` `Sync()`/Windows 重试与 renew token 原子写] 缺少 `fsync`、Token/PID 非原子写、`agent.json` 并发覆盖丢更新**（[`infra/files/atomic.go:15-46`](../../../infra/files/atomic.go#L15-L46)、[`cmd/renew_endpoint.go:118-128`](../../../cmd/renew_endpoint.go#L118-L128)、[`management/agentview/adjustments.go:230-258`](../../../management/agentview/adjustments.go#L230-L258)）。
- **[部分修复：已为 renew 与 runtime 端点补齐读写/空闲超时与头上限] 本机控制/续签/运行态 HTTP 端点缺读写/空闲超时、`renewDomain` 无按域名互斥、`control` 重试失败 `request_id` 重复执行**（[`cmd/renew_endpoint.go:73-237`](../../../cmd/renew_endpoint.go#L73-L237)、[`cmd/control_endpoint.go:216-225`](../../../cmd/control_endpoint.go#L216-L225)）。
- **[部分修复：`Open`/`CloseLogFiles` 持锁并复位 Nop logger] 日志热切换竞态与 FD 泄漏、控制台输出绕过 `consoleOut` 且交错**（[`infra/logging/logger.go:170-242`](../../../infra/logging/logger.go#L170-L242)）。
- **[部分修复：`siteops` 改用 `config.ROOT_CRT_DIR`] RPM 与 `--config` 路径不一致**：默认文档根硬编码 `./httpdoc/root`、`include` 相对基准不统一、`ensureConfdInclude` 覆盖自定义多 include 目录、`acmecmd` 忽略 `--config`、`agent.json` 依赖 CWD（[`management/siteops/siteops.go:196-322`](../../../management/siteops/siteops.go#L196-L322)、[`cmd/internal/acmecmd/acme.go:128-472`](../../../cmd/internal/acmecmd/acme.go#L128-L472)）。
- **[已修复] 配置校验遗漏与时长静默误解析**：`timeutil.ParseTime` 无锚点正则把 `"10ms"` 静默解析成 **10 分钟（600s）**；单上游未校验 URL；未校验负数限流/缓存大小；`firstExistingFile` 接受目录；WAF 拆分两条 `"/"` 规则可绕过「禁止全排除」（[`infra/timeutil/timeutil.go:12-26`](../../../infra/timeutil/timeutil.go#L12-L26)、[`config/internal/validate/validate.go:460-769`](../../../config/internal/validate/validate.go#L460-L769)、[`config/internal/model/waf.go:125`](../../../config/internal/model/waf.go#L125)）。
- **[部分修复：已修复 `site update --tls=false` 剥离 SSL 监听] CLI 行为一致性缺陷**：多条写命令 `operation.Begin` 的 `Args` 缺变更字段导致 `--request-id` 冲突失效；部分 `--dry-run` 跳过完整配置树校验；`site update --tls=false` 无效；`service reload --dry-run` 误触幂等冲突；Windows `restartService` 超时后误判旧 PID 为重启成功；`WaitDaemonStarted` 10s 超时返回退出码 0；`agent adjustment approve/revoke` 抢占失败留下永久 `running` 操作记录。
- **[部分修复：已修复 `mergeConfig`、`-desktop-session`、自动调节演练/撤销与冷却窗口、`certpoll` SQLite 去重、`Reconcile` `RowsAffected`、`openai_responses` 与 `stripJSONFence`] Agent 配置合并与演练逻辑缺陷**：`mergeConfig` 覆盖环境变量 `FASTHTTPS_AGENT_ALLOW_MANUAL_ADJUSTMENT=true`；`-desktop-session` 未禁用自动调节演练；`EvaluateAutoAdjustment` 遇无关上游故障阻止正常撤销/回滚、误用 `proposed_value_json` 替代 `applied_value_json` 且 1h SQL 窗口漏掉超长冷却；`certpoll` 在 `events.jsonl` 轮转后重复建单；`ReconcileAdjustmentsOnStartup` 不查 `RowsAffected()` 写假审计；`agent.db` 未清理 `FAILED`/`ESCALATED`/`WAITING_HUMAN` 的大 `context_json` 与 `agent_analysis`/`agent_report` 历史行；`openai.go` 在 `openai_responses` 拼接 `reasoning` 文本且 `stripJSONFence` 不支持单行围栏。
- **[部分修复：已修复 `RunOnce` 时间戳、`portRule` 按端口独立冷却与 `EventRecovered` Evidence 隔离] Monitor 稳定性缺陷**：进程身份格式（`pid:ticks` vs `pid/started_at`）在瞬时失败时切换导致误重置过载/内存状态；`RunOnce` 在请求前取时间戳致 `Timeout ≈ Interval` 时误判 `FailInvalidSample`；`portRule` 全端口共用一个冷却键压制多端口同时宕机告警。

### 桌面端、构建与工具
- **[部分修复：已为 `cli.Run`/`RunBareJSON`/`RunJSONWithInput` 加超时、修复 `worker.go` 启动/探针竞态与 Windows 路径比较] 桌面端 Go 层**：`cli.Run` 无执行超时；`worker.go` 启动与探针竞态 + Windows 路径大小写敏感导致托管进程误判 `external`；应用缺单实例保护且卸载残留 HKCU 自启动项；`view.cached` 缓存报错长达 15s 且写操作后不失效缓存；`cacheops.Delete` 忽略目录清理失败。
- **[部分修复：已修复 `SiteDialog`/`CertTable`/`OpsTable`/`stores/app`/`audit`/`IncidentDetail`] 桌面端前端**：`SiteDialog.vue` 泄漏上次 `symlinkPolicy`、多节点 `proxyPass` 协议拼接错误、忽略 `editable=false`、缺异步竞态序号；`CertTable.vue` 多域名拼接导致 `cert check` 失败且 `unknown` 显示为「有效」；`OpsTable.vue` 任意滚动即翻倍拉取；`stores/app.ts` 在 Pinia 中错用 `onUnmounted`；`audit`/`IncidentDetail` 缺 `details?.actor` 可选链；`NotificationSettings.vue` 保存的配置从未接入真实通知。
- **[部分修复：已修复 `docgen` 行内代码/不安全链接、`loadlab` `wait_closed()` 与 `latest.json` 容错、`wizard.ps1` `-PathMode` 提前执行] 版本同步与构建/工具**：`build/spec` 与 `desktop/build/windows/wails.exe.manifest` 漏在 `build/bump-version.ps1` 外导致版本号落后于主程序；`alpine.Dockerfile` 漏掉 `fast-https-agent`；`postinstall.sh` 升级时不重启服务而 `postremove.sh` 注释与 RPM `$1=0` 删数据行为矛盾；`.workflow/go-test.yml` 未跑 `-race`/`-tags=rpm`/桌面端测试；`docgen` 行内代码内 `**`/链接被二次替换、`manpage` 文件表过时、`loadlab` 缺 `wait_closed()`、`alertlab/smoke.py` 多线程非安全读 `StringIO`。

---

## 5. 低危缺陷（Low）精选

- **[已修复]** [`runtime/response/date.go:20-29`](../../../runtime/response/date.go#L20-L29)：`CachedDate` 双原子非原子更新，跨秒边界可能提供滞后 1 秒的 `Date`。
- [`runtime/response/security.go:21`](../../../runtime/response/security.go#L21)：明文 HTTP 端口也输出 `Strict-Transport-Security`（违反 RFC 6797）。
- [`runtime/events/events_h2.go:428`](../../../runtime/events/events_h2.go#L428)：HTTP/2 panic 恢复日志只打到 `Debug` 级别，默认配置不可见。
- [`runtime/listener/linux_unix.go`](../../../runtime/listener/linux_unix.go)：`SO_REUSEPORT` 仅限 `linux && amd64`（漏 `arm64`）、忽略错误且允许同 UID 端口劫持。
- **[部分修复：已改用 SHA-256 常量时间按位与对比]** [`modules/auth/auth.go:56-58`](../../../modules/auth/auth.go#L56-L58)：短路 `&&` 与长度相关的对比存在轻微计时侧信道；`modules/safe/*` 拒绝访问日志 `status=0, size=0`。
- **[部分修复：已改用 `strconv.FormatInt` 并输出 `Accept-Ranges: bytes`]** [`modules/static/static.go:315`](../../../modules/static/static.go#L315) / [`365`](../../../modules/static/static.go#L365)：32 位构建下 `int(payloadLen)` 2GiB 溢出；大文件流式传输不续期 `WriteDeadline` 会在 30s 中断慢速下载；未通告 `Accept-Ranges: bytes`。
- [`management/logquery/query.go:228`](../../../management/logquery/query.go#L228) / [`286`](../../../management/logquery/query.go#L286)：跨时区按字典序比对时间戳；`Truncated` 标志语义反转；`redact.go` 漏脱敏 URL userinfo 与截断私钥。
- [`management/view/config_show.go:154-179`](../../../management/view/config_show.go#L154-L179)：`ConfigDrift` 拿配置 mtime 对比重载时不更新的 PID 文件 mtime，重载后永久提示脏配置。
- [`management/operation/operation.go:258`](../../../management/operation/operation.go#L258)：只读 `List`/`Get` 获取独占写锁，事务期间阻塞查询。
- **[已修复]** [`desktop/internal/cli/friendly.go:150`](../../../desktop/internal/cli/friendly.go#L150)：`clip` 按字节切片破坏中文 UTF-8 字符；[`build/installer/windows/wizard.ps1:934`](../../../build/installer/windows/wizard.ps1#L934) 副屏居中混用物理像素与 DIP。

---

## 6. 高价值性能优化与架构改进点

### P0：热路径与高收益优化
1. **[已优化] 消除反代响应 4×–5× 全量内存拷贝与每读堆分配**（[`modules/proxy/proxy_read.go:58-270`](../../../modules/proxy/proxy_read.go#L58-L270)、[`modules/proxy/event_proxy.go:243-276`](../../../modules/proxy/event_proxy.go#L243-L276)）
   - 现状：循环内每次 `Read` 分配 4KB/8KB 切片，body 同时写入 `finalStr` 和 `body`，再整体转 `string` 重走 `HttpResParse` 后丢弃 `temp_res.Body`。
   - 收益：直接复用 `rka.res`、移除 `finalStr` 重复拼接、复用读缓冲，可降低反代内存分配 **75%+**。
2. **[已优化] 删除 HTTP/1.1 请求体死代码双重缓冲 & 限制 Keep-Alive `Req.Body` 容量驻留**（[`runtime/events/events.go:363`](../../../runtime/events/events.go#L363)、[`runtime/request/parse.go:171`](../../../runtime/request/parse.go#L171)）
   - 现状：`byte_row = append(byte_row, ...)` 把整个上传体又存一份且后续从未读取，内存翻倍；`Flush()` 不回收峰值 `bytes.Buffer` 容量。
3. **[已优化] 池化 `brotli.Writer` 并防止 `gzip`/`br` 池钉住大响应缓冲**（[`modules/compress/compress.go:32-58`](../../../modules/compress/compress.go#L32-L58)）
   - 现状：每个 `br` 响应新建一个 `brotli.Writer`（约 128–400 KB 状态），而现代浏览器默认优先选 `br`；`gzip` 归还前未 `Reset(io.Discard)` 会固定大 `bytes.Buffer`。
4. **[已优化] 黑名单查询由 O(N×M) 逐条 IP 解析改为 O(1) 哈希表**（[`modules/safe/blacklist.go:83-93`](../../../modules/safe/blacklist.go#L83-L93)）
   - 现状：每次连接/请求在 `RLock` 下遍历全表并逐条调用 `netip.ParseAddr`（一个 `/16` 触发 65,536 次解析）。改为在写入时维护预规范化的 `map[netip.Addr]struct{}`。
5. **[部分优化：已落地 singleflight、移除 AppLayout 启动双刷并合并 InspectAgent 重复 monitor status] 收敛桌面端轮询子进程风暴（每 5 秒启动 16+ 个子进程）**（[`desktop/frontend/src/views/monitor/composables/useMonitorData.ts:81-118`](../../../desktop/frontend/src/views/monitor/composables/useMonitorData.ts#L81-L118)、[`desktop/internal/view/agent.go:138-235`](../../../desktop/internal/view/agent.go#L138-L235)、[`desktop/internal/view/state.go:84-97`](../../../desktop/internal/view/state.go#L84-L97)）
   - 现状：单次 Monitor 刷新叠加 `InspectAgent` 内部 7 次子进程（`monitor status` 跑两次、`agent metrics` 跑两次），`ManageAgent` 一次点击可达 ~21 次子进程，且 `view.cached` 缺 singleflight 去重、`AppLayout` 启动双刷。合并为单次聚合接口 + singleflight + 直读本地状态可大幅降低桌面端 CPU 与闪烁。

### P1：吞吐、I/O 与数据库优化
6. **[部分已优化：已完成直方图互斥单桶、HeaderFold 直查、`byteRow` 预分配切片、sync.Pool `*[]byte`、context.AfterFunc、H2 移除 ReqBuf、SNI 解锁后写日志] 核心请求热路径减负**：
   - [`runtime/metrics/histogram.go:44-55`](../../../runtime/metrics/histogram.go#L44-L55) & [`runtime/metrics/sites.go:179-185`](../../../runtime/metrics/sites.go#L179-L185)：改为单桶原子加 + 快照期求前缀和（每次请求从 24 次 `LOCK XADD` 降为 2 次，同时消除非单调快照）。
   - [`core/commands.go:9-48`](../../../core/commands.go#L9-L48)：惰性求值变量并单趟扫描替换，避免每个请求（含静态文件）都分配 map、排序并新建 `strings.NewReplacer`。
   - [`runtime/request/parse.go:79-102`](../../../runtime/request/parse.go#L79-L102) & [`runtime/request/chunked.go:18-25`](../../../runtime/request/chunked.go#L18-L25)：移除从未在生产中读取的 `Request.Query` 预解析；`HeaderFold` 先走 O(1) map 直查；`byteRow` 预分配切片消除 O(H²) 字符串拼接；`core/event.go:110` 池化 `*[]byte` 消除 `sync.Pool` 装箱分配。
   - [`runtime/events/events.go:74-86`](../../../runtime/events/events.go#L74-L86) & [`runtime/events/events_h2.go:70-130`](../../../runtime/events/events_h2.go#L70-L130)：H1 用 `context.AfterFunc` 替代每连接常驻 `watchClose` 协程；H2 移除未使用的 4KB `ReqBuf`、复共享 `*http2.Server` 并用 `http.NewResponseController` 直接限超时读 body。
   - [`runtime/listener/certs.go:40-70`](../../../runtime/listener/certs.go#L40-L70)：`certSet.get` 释放 `RLock` 后再写未知 SNI 磁盘日志，避免握手刷日志阻塞证书热重载。
7. **[部分已优化：已移除 proxyNeedCache 双查缓存、WAF 复用 TrustedPrefixes] 反代与 WAF 路由热路径去锁/去系统调用**：
   - [`modules/proxy/peers.go:39-87`](../../../modules/proxy/peers.go#L39-L87) & [`modules/proxy/event_proxy.go:458-575`](../../../modules/proxy/event_proxy.go#L458-L575)：缓存 `drain` 状态到 `atomic.Pointer`（消除每请求 `os.Getenv`+`os.Stat`+全局锁）；`rotatePeers` 改用每路由 `atomic.Uint64`；删除 `proxyNeedCache` 中重复的第二次 `pc.Serve` 查询；主动探测按节点去重避免多端口双倍探活。
   - [`modules/appfirewall/waf.go:270-276`](../../../modules/appfirewall/waf.go#L270-L276) & [`modules/appfirewall/adapter.go:106-163`](../../../modules/appfirewall/adapter.go#L106-L163)：预计算每路由 WAF 引擎索引（消除每请求排序拼 key）并复用预解析的 `TrustedPrefixes`。
8. **[部分已优化：已完成 logquery 提前终止、agent.db 高频索引与 MIN(id) 裁剪、`EvaluateEffectComparison` 单连接复用、`agent/collect.go` 有界并发采集、`certpoll.go` SQLite 去重与单次流式扫描] SQLite、日志查询与管理面 I/O 优化**：
   - [`agent/resource_history.go:346-478`](../../../agent/resource_history.go#L346-L478)：内存中缓存当前 1m/1h rollup 状态并降频过期 `DELETE`（从每样本最多 520 条 SQL 降至按需刷写）。
   - [`agent/store.go:318-356`](../../../agent/store.go#L318-L356)：为 `agent_audit(at)`、`agent_alert(event_ms)`、`agent_adjustment(...)` 补建索引，并用 `id < MIN(...)` 替代全表扫描的 `NOT IN`。
   - [`management/logquery/query.go:219-277`](../../../management/logquery/query.go#L219-L277)：`scanReverse` 支持命中 `--limit`/`--since` 后提前终止，避免每次查 10 条日志仍扫描 64MB 全文件并跑 4 条脱敏正则。
   - [`management/agentview/adjustments.go:404-460`](../../../management/agentview/adjustments.go#L404-L460)：`EvaluateEffectComparison` 复用单个 `metrics.db` 连接并合并站点查询（避免单次调用开关库 130+ 次）。
   - [`agent/collect.go:102-117`](../../../agent/collect.go#L102-L117) & [`management/diagnose/diagnose.go:75-103`](../../../management/diagnose/diagnose.go#L75-L103)：并发执行只读诊断/采集命令并复用已解析配置；`certpoll.go` 改为查 SQLite 替代每证书全量重读 10MB `events.jsonl`。
   - `monitor/` 与 `agent/` 提取公共工具（`watchDesktopStop`、`eventID`、Linux `/proc` 身份、磁盘空间、健康探测），减少行为漂移。
