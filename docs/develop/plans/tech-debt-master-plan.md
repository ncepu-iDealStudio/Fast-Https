# 全仓库技术债务与隐患总清单（Tech Debt Master Plan）

修订日期：2026-12-23。状态：**待实施**。

本文是对 `fast-https` 全仓库（`runtime/`、`core/`、`init/`、`modules/`、`config/`、`infra/`、`monitor/`、`management/`、`cmd/`、`tools/`、`desktop/`、`build/`、`tests/`、`docs/`）的一次横向扫描结果，覆盖**缺陷、安全隐患、并发/资源泄漏、性能优化点、必须补齐的功能、可维护性、测试与文档**等全部技术债务。

与现有计划的关系：

- [security-and-bugfix-plan.md](security-and-bugfix-plan.md) 的 30 项（S-01 ~ S-30）不在本文重复展开，本文第 13 节只给出**逐项状态复核**（其中已有多项事实上已修复，但该计划仍标“待实施”）。
- [performance-slimming-plan.md](performance-slimming-plan.md)、[upstream-failover-plan.md](upstream-failover-plan.md)、[config-autoreload-plan.md](config-autoreload-plan.md)、[cli-monitor-followup.md](cli-monitor-followup.md) 中未闭环的事项，在本文以引用方式登记，便于统一排期。
- 本文条目与既有计划冲突时，以**代码现状**为准，并在实施时回写对应计划。

---

## 0. 扫描方法与基线

| 手段 | 命令 / 方式 | 结论摘要 |
| --- | --- | --- |
| 编译与 vet | `go build ./... && go vet ./...`、`go vet -tags=rpm ./...` | 两种布局均干净 |
| 全量测试 + 覆盖率 | `go test -count=1 -cover ./...` | **5 个包失败**（见第 1 节），14 个包覆盖率 < 40% |
| staticcheck | `staticcheck ./...`（主模块与 `desktop/`） | 23 + 1 条：未使用函数、弃用 API、无效赋值 |
| govulncheck | `govulncheck ./...` | **1 个可达漏洞** GO-2026-7051（`golang.org/x/net` IDNA CPU 耗尽），另有 5 个依赖漏洞不可达 |
| gosec | `gosec -quiet ./...` | 200 条：G104×60、G304×72、G306×18、G301×16、G204×9、G703×6、G118×4、G302×5、G401/G501/G505、G115、G102、G602、G702 |
| 依赖更新 | `go list -m -u all` | 10 个直接依赖有新版本 |
| 函数长度 | AST 扫描 ≥ 80 行的函数 | 22 个超长函数，最长 268 行 |
| 人工审计 | 按子系统并行审阅源码 | 详见第 2 ~ 12 节 |

### 优先级定义

| 级别 | 含义 | 处置时限建议 |
| --- | --- | --- |
| **P0** | 正确性 / 安全性缺陷，可被外部触发，或导致 CI 红灯 | 立即，下一个补丁版本前 |
| **P1** | 重要可靠性问题、明显的安全加固缺口、核心功能缺失 | 当前迭代 |
| **P2** | 性能优化、一般健壮性、可维护性、测试缺口 | 1~2 个迭代内 |
| **P3** | 体验、规范、锦上添花 | 按需 |

### 条目格式

`- [ ] **编号** [优先级][类别] 标题 — 位置 — 问题 — 建议方案`

编号前缀：`BASE` 基线、`RT` runtime/core/init、`PRX` 代理、`CACHE` 缓存、`STA` 静态/压缩、`SAFE` 安全模块、`CFG` 配置、`INF` infra、`MON` monitor、`MGT` management、`CLI` cmd、`DSK` 桌面端、`BLD` 构建/CI/发布、`DEP` 依赖、`QA` 测试、`MNT` 可维护性、`FEAT` 必须实现的功能、`DOC` 文档。

完成一项就把 `[ ]` 改为 `[x]` 并在行尾追加提交号；整节完成后把本文移入 `archive/`。

---

## 1. 基线红线（CI 当前会失败的问题）

- [ ] **BASE-001** [P0][测试] `runtime/request` 单测在 Linux 失败 — `runtime/request/keepalive_reset_test.go:33`、`runtime/request/testdata/*.http` — 夹具文件在 Linux 检出为 LF，`ParseHeader` 要求 CRLF，返回 `Unknow invalid`；Windows 因 `core.autocrlf` 才能通过 — 在 `.gitattributes` 增加 `*.http -text`（或 `eol=crlf`），并在 `tests/packaging` 的行尾守卫里加反向断言（这些夹具必须是 CRLF）。
- [ ] **BASE-002** [P0][测试] `modules/static` 路径穿越用例在 Linux 失败 — `modules/static/edge_cases_test.go:79` — 用例要求 `/a\..\..\etc\passwd` 在所有平台被拒，但 Linux 上反斜杠是合法文件名字符，实现只在 Windows 拒绝 — 明确产品语义：若要求跨平台一致则在 `static` 统一拒绝含 `\` 的路径；否则把该子用例加 `runtime.GOOS == "windows"` 条件。
- [ ] **BASE-003** [P0][缺陷] 代理缓存重启恢复读到旧条目 — `tests/client_test/cache_zone_e2e_test.go:75` — 客户端 `no-cache` 回源得到 `hit-2` 后，重启进程恢复出的却是 `hit-1`：刷新写盘未覆盖旧文件或索引加载顺序错误（与 S-26 的 `O_TRUNC` 原地覆写竞态同源） — 缓存写盘改为“临时文件 + rename”，恢复时按 mtime/版本号取最新；修复后该 E2E 必须稳定通过。
- [ ] **BASE-004** [P0][测试] `cmd/internal/cachecmd`、`cmd/internal/sitecmd` 单测依赖宿主 80 端口空闲 — `cmd/internal/cachecmd/cache_test.go:64,100,128,163,178`、`cmd/internal/sitecmd/location_test.go:37`、`cmd/internal/sitecmd/site_test.go:114` — 写盘前的端口占用预检直接探测真实 80 端口，开发机或 CI 上只要有其它 Web 服务即失败 — 测试夹具改用随机高位端口，或把端口探测抽成可注入接口，在单测中替换。
- [ ] **BASE-005** [P1][CI] 流水线未覆盖 Linux 下的上述失败 — `.workflow/go-test.yml:20-24` — 若 CI 只在 Windows 或未跑这些包，会长期带病合入 — CI 增加 `ubuntu-latest` 任务跑全量 `go test ./...`。
- [ ] **BASE-006** [P1][构建] `desktop` 模块在没有 `frontend/dist` 时 `go vet`/`go test` 直接编译失败 — `desktop/main.go:14` — `//go:embed all:frontend/dist` 无文件即报错，后端单测无法独立运行（cli-monitor-followup V5 同源） — 提供 `frontend/dist/.keep` 占位或 build tag 拆分 embed，使 `go test ./internal/...` 不依赖前端构建。

---

## 2. runtime / core / init

### 2.1 请求解析（runtime/request）

- [ ] **RT-001** [P0][安全] chunked 大小判断存在 `uint64→int` 溢出 — `runtime/request/chunked.go:126` — `out.Len()+int(n)` 在 `n` 极大时溢出为负数，`> max` 判断失效（gosec G115 同处）；溢出检查 `n > uint64(^uint(0)>>1)-2` 位于大小判断之后 — 先做溢出检查，再用 `n > uint64(max-out.Len())` 的减法形式比较。
- [ ] **RT-002** [P2][规范] chunked trailer 只检查冒号，未校验字段名/值语法 — `runtime/request/chunked.go:149` — 非法 trailer 被静默接受 — 复用头字段校验函数，并拒绝 `Content-Length`/`Transfer-Encoding`/`Host` 等禁止出现在 trailer 的字段。
- [ ] **RT-003** [P2][可靠性] trailer 超限检查可被单次大读取绕过 — `runtime/request/chunked.go:151` — 仅在未遇 CRLF 时检查 `len(buf)` — 每次追加与每行切分后都检查行长与累计长度。
- [ ] **RT-004** [P2][性能] chunked 解码复制整份初始正文 — `runtime/request/chunked.go:94` — `append([]byte(nil), initial...)` 额外拷贝 — 直接切片消费或使用池化缓冲。
- [ ] **RT-005** [P2][规范] `QValue` 未限制 q 值范围 — `runtime/request/chunked.go:32` — `q=5`、`q=-1` 均被接受 — 按 RFC 9110 §12.4.2 校验 `0..1` 且最多 3 位小数。
- [ ] **RT-006** [P2][规范] 查询串解析不做百分号解码、重复键覆盖 — `runtime/request/parse.go:82` — 与标准 URL 语义不一致，影响缓存键与路由 — 改用 `url.ParseQuery`，明确多值策略。
- [ ] **RT-007** [P2][性能] 头部重建使用 `rowStr = rowStr + ...` 循环拼接 — `runtime/request/parse.go:252` — O(n²) 分配 — 预分配 `bytes.Buffer`/`strings.Builder`。
- [ ] **RT-008** [P1][可靠性] multipart 缺终止 boundary 时可持续读到超时 — `runtime/request/parse.go:390` — 长期占用连接，构成慢速攻击面 — 有 `Content-Length` 时按长度判定，无长度时按 `max_body_size` 截止并 400。
- [ ] **RT-009** [P2][可维护性] `ParseHeader` 函数 109 行，承担切行、校验、合并、分片重入 — `runtime/request/parse.go:409` — 修改易引入走私类回归 — 拆为 `splitLines`/`validateLine`/`mergeHeader`，并以 corpus 测试锁定行为。
- [ ] **RT-010** [P3][规范] 错误码命名拼写错误 `UnknowInvalid`、`ResponError` — `runtime/response/response.go:19` 及 request 包 — 降低可读性并扩散到调用方 — 统一更正命名并机械替换所有调用点（遵守 AGENT.md 规则 7，不留别名）。
- [ ] **RT-011** [P2][测试] `tests/unit_test/runtime/request/corpus_test.go:471` 使用 `string(req.Body.Bytes())` — staticcheck S1030 — 改为 `req.Body.String()`。

### 2.2 连接与事件循环（runtime/events、core）

- [ ] **RT-020** [P2][规范] `Expect` 含未知 expectation 时仍继续处理 — `runtime/events/events.go:397` — 应返回 417 — 要求所有 expectation 均受支持，否则 417。
- [ ] **RT-021** [P2][可靠性] `EventWrite` 未防护 `n==0 && err==nil` — `runtime/events/events.go:468` — 可能无限自旋 — 返回 `io.ErrShortWrite` 或限制重试。
- [ ] **RT-022** [P2][性能] chunked 解码结果再次写入 `rr.Req.Body` — `runtime/events/events.go:253` — 完整正文双份驻留 — 解码器直接写入请求体缓冲。
- [ ] **RT-023** [P2][可维护性] `parseRequest` 163 行、`EventHandler` 92 行 — `runtime/events/events.go:174`、`runtime/events/events.go:80` — 解析、限额、Expect、拒绝、写出混在一起 — 按职责拆分子函数，保留现有 E2E 作为回归。
- [ ] **RT-024** [P2][可靠性] 读写 deadline 设置错误被忽略 — `core/event.go:119,133`（gosec G104：`core/event.go:133,162,189`） — 超时可能未生效 — 检查错误，失败即关闭连接。
- [ ] **RT-025** [P2][可靠性] `WriteResponse` 直接调用可能为 nil 的 `EventWrite` — `core/event.go:137` — 新装配路径遗漏即 panic（S-04 根因之一） — 构造 `Event` 时提供默认写函数，或入口返回明确错误。
- [ ] **RT-026** [P2][可维护性] `CheckIfTimeOut` 只识别直接实现 `net.Error` 的错误 — `core/event.go:84` — 包装后的超时识别失败 — 改用 `errors.As`。
- [ ] **RT-027** [P2][性能] `GetCommandParsedStr` 每次调用都排序 key 并新建 `strings.Replacer` — `core/commands.go:30` — 同请求多字段替换重复分配 — 按请求缓存 Replacer（在 `CircleCommandVal` 初始化时构建一次）。
- [ ] **RT-028** [P2][可靠性] `GetCommandParsedStr` 未防护 `ev.RR` 为 nil — `core/commands.go:30` — 契约不清晰 — 在边界校验或在文档中明确前置条件。
- [ ] **RT-029** [P3][可维护性] `core/event.go:191` 留有 `TODO: impove this`（且拼写错误） — 位置同左 — 遗留待办无追踪 — 明确要改进的内容并建 issue，或完成后删除。
- [ ] **RT-030** [P2][性能] `core/event.go:125` 向 `sync.Pool.Put` 传入非指针类型 — staticcheck SA6002 — 每次 Put 都会分配 — 池中存 `*[]byte`。

### 2.3 HTTP/2（runtime/events/events_h2.go）

- [ ] **RT-040** [P1][依赖] 使用已弃用的 `http2.ConfigureServer`、`http2.Server` 字段 — `runtime/events/events_h2.go:86-91`（staticcheck SA1019） — 未来版本移除后无法编译 — 迁移到 `http.Server.Protocols` 与 `http.HTTP2Config`。
- [ ] **RT-041** [P1][并发] H2 连接 goroutine 使用 `context.Background()` 而非连接上下文 — `runtime/events/events_h2.go:95`（gosec G118） — 停机时无法传播取消 — 传入监听/连接 ctx。
- [ ] **RT-042** [P2][并发] `singleConnListener.Accept` 的 `accepted` 字段无同步 — `runtime/events/events_h2.go:384` — 接口语义上非并发安全 — 用 `sync.Once` 或原子量。
- [ ] **RT-043** [P2][可靠性] H2 请求头大小累加无上界保护 — `runtime/events/events_h2.go:200` — 极端输入可溢出 — 超过 `max_header_size` 立即返回 431。
- [ ] **RT-044** [P2][并发] 正文读取超时后读协程依赖 body Close 才能退出 — `runtime/events/events_h2.go:273` — 可能遗留协程（S-22 同源） — 验证并测试 Close 能解除阻塞的 Read，或使用流取消。
- [ ] **RT-045** [P2][可靠性] H2 正文读取错误被降级为成功 — `runtime/events/events_h2.go:251` — 部分正文被交给处理器 — 读取失败即以 400/RST_STREAM 结束该流。
- [ ] **RT-046** [P2][性能] 每条 H2 连接都新建 `http.Server` + listener + shutdown 协程 — `runtime/events/events_h2.go:68` — 高 churn 下分配多 — 基准评估后共享 Server 或复用组件。
- [ ] **RT-047** [P2][可观测性] H2 流级错误/RST 未分类计数 — `runtime/events/events_h2.go:114` — 无法区分客户端取消与服务端错误 — 在 metrics 中增加流级错误分类。

### 2.4 监听与 reload（runtime/listener、runtime/server）

- [ ] **RT-060** [P0][可靠性] 监听失败仍走 `Fatal()` 直接退出进程 — `runtime/listener/listener.go:126,519,543` — 热重载新端口冲突会杀死运行中服务（S-17 仍未修复，F6 同源） — `openListener`/`listenSsl` 返回错误，由 reload 回滚到旧监听集。
- [ ] **RT-061** [P1][可靠性] 端口重复时 `Fatal("find current ports error")` — `runtime/listener/listener.go:256` — 防御性检查却用进程退出处理 — 返回错误并记录诊断。
- [ ] **RT-062** [P1][并发] `context.WithCancel` 返回的 cancel 未调用 — `runtime/listener/reload.go:22,123`、`runtime/listener/listener.go:437`（gosec G118） — 上下文泄漏 — 保存 cancel 并在替换/关闭时调用。
- [ ] **RT-063** [P2][可维护性] `listenTcp` 未使用 — `runtime/listener/listener.go:516`（staticcheck U1000） — 死代码且内含 `Fatal` — 删除。
- [ ] **RT-064** [P1][安全] TLS 配置显式设置已弃用的 `tls.Config.Rand` — `runtime/listener/listener.go:561`（SA1019） — 生产中应保持 nil — 删除该赋值，测试改用 `testing/cryptotest.SetGlobalRandom`。
- [ ] **RT-065** [P2][可靠性] reload 时 `SetsockoptInt`/关闭错误被忽略 — `runtime/listener/reload.go:80,98`、`runtime/listener/linux_unix.go:16-17`（G104） — `SO_REUSEPORT` 设置失败时无提示 — 记录错误并在不支持时降级。
- [ ] **RT-066** [P2][安全] 默认绑定所有网卡 — `runtime/server/server.go:113`（G102） — 若此处为内部端点则不应对外 — 核对用途；内部端点只绑定回环。
- [ ] **RT-067** [P2][功能缺失] 优雅停机等待时间写死 5 秒 — 见 `docs/nginx-core-gap.md` 第 4 节 — 长连接/大文件下载会被截断 — 增加 `shutdown_timeout` 配置项（CLI + 桌面 + 文档三端同步）。

### 2.5 init（启动编排、自签证书）

- [ ] **RT-080** [P1][并发] 缓存过期清理协程无退出条件 — `init/init.go:41` — `for { ...; time.Sleep }`，停机无法回收，测试中会泄漏 — 绑定 ctx，使用 `time.Ticker`，停机时等待退出。
- [ ] **RT-081** [P2][可靠性] `InitSystem` 忽略 `logging.Open` 错误 — `init/init.go:23` — 无日志静默运行 — 返回错误或明确降级并告警。
- [ ] **RT-082** [P2][可靠性] 证书序列号随机数失败仍返回 nil — `init/autocert.go:113` — 后续用 nil 序列号签发 — 改签名为 `(*big.Int, error)` 并传播。
- [ ] **RT-083** [P2][安全] CA 私钥与证书非原子写入 — `init/autocert.go:178-188` — key 写成功、crt 失败会留下不成对文件 — 临时文件 + fsync + rename，失败清理。
- [ ] **RT-084** [P2][可靠性] CA 私钥迁移时不校验已存在目标 — `init/autocert.go:99` — 损坏目标被静默沿用 — 校验 key 与证书匹配。
- [ ] **RT-085** [P2][安全] 证书文件名直接拼接 `hosts[0]` — `init/autocert.go:270` — 未过滤路径分隔符 — 写盘前校验为合法 DNS 名/IP。
- [ ] **RT-086** [P2][可靠性] `CertInit` 把非 `IsNotExist` 的 Stat 错误当作“已存在” — `init/autocert.go:59` — 权限错误被延后暴露 — 其他错误立即返回。
- [ ] **RT-087** [P2][安全] 证书 SAN 输入未校验合法性 — `init/autocert.go:233` — 非法/重复主机名进入证书 — 规范化并去重。
- [ ] **RT-088** [P2][安全] 使用 SHA-1 计算 SubjectKeyId — `init/autocert.go:7,163`（G401/G505） — 虽符合 RFC 5280 方法 1，但会持续触发安全扫描 — 改用 RFC 7093 的 SHA-256 截断方法，或加 `#nosec` 并注明理由。
- [ ] **RT-089** [P2][安全] 自签证书与 key 目录权限 0755 — `init/autocert.go:43,48`（G301） — CA 私钥目录对其他用户可遍历 — key 目录 0700。
- [ ] **RT-090** [P2][安全] 叶子证书写入权限偏宽 — `init/autocert.go:292`（G306） — 若包含私钥应为 0600 — 区分证书 0644 / 私钥 0600。
- [ ] **RT-091** [P2][测试] 缺少随机源失败、CA 写入中途失败、清理协程可停止性的测试 — `init/autocert.go:113,178`、`init/init.go:41` — 先完成 RT-080/082/083 再补故障注入测试。

### 2.6 其它

- [ ] **RT-100** [P2][缺陷] `ParseTime` 忽略 `Atoi` 错误且不匹配时静默返回 0 — `infra/timeutil/timeutil.go:24`（G602） — 拼错的时长配置等于“0 秒” — 返回错误，由配置校验报告。
- [ ] **RT-101** [P2][测试] `infra/timeutil` 覆盖率 0% — 同上 — 补表驱动测试。

---

## 3. 反向代理（modules/proxy、websocket、proxy_tcp）

- [ ] **PRX-001** [P0][可靠性] 拨号上游无超时 — `modules/proxy/event_proxy.go:86`、`modules/proxy_tcp/event_proxy_tcp.go:14` — `net.Dial` 受 OS TCP 超时约束（可达数分钟），上游黑洞时请求协程大量堆积；`nginx-core-gap.md` 已认定为缺陷 — 改为 `net.Dialer{Timeout: ...}.DialContext`，默认 5s，可按 location 配置。
- [ ] **PRX-002** [P1][缺陷] 上游地址用“是否含冒号”判断端口 — `modules/proxy/event_proxy.go:129` — IPv6 字面量被误判 — 用 `net.SplitHostPort` / `net.JoinHostPort`。
- [ ] **PRX-003** [P2][可靠性] 代理连接 `SetDeadline` 错误未检查 — `modules/proxy/event_proxy.go:99` — 无超时保护的连接继续读写 — 检查并关闭。
- [ ] **PRX-004** [P2][缺陷] 复用连接失败重拨后的池键正确性无测试 — `modules/proxy/event_proxy.go:343` — 归还到错误的池分组会串上游 — 增加断言与回归测试。
- [ ] **PRX-005** [P2][可靠性] 代理路径大量 Close/Write 错误被忽略 — `modules/proxy/event_proxy.go:202,220,223,234,370,374,393,416,438,462,484,498,502`（G104） — 资源与错误状态不可观测 — 逐一处理或显式 `_ =` 并注释原因。
- [ ] **PRX-006** [P2][可靠性] 连接池 Close 错误被忽略 — `modules/proxy/pool.go:63,78,125`（G104） — 同上。
- [ ] **PRX-007** [P2][可靠性] `proxy_read.go` 读取路径错误被忽略 — `modules/proxy/proxy_read.go:65,337,345`（G104） — 同上。
- [ ] **PRX-008** [P2][可维护性] `tryToParse` 81 行 — `modules/proxy/proxy_read.go:47` — 状态机难以审查（S-09 中负数 `NeedRead` 撞状态码同源） — 拆分并以表驱动测试覆盖每个状态。
- [ ] **PRX-009** [P2][性能] 连接池容量写死 `newConnPool(8, 30*time.Second)` — `modules/proxy/pool.go:17` — 高并发下池过小，空闲时间不可调 — 增加 `upstream_keepalive`/`keepalive_timeout` 配置。
- [ ] **PRX-010** [P3][可维护性] `ProxyAddr string // TODO: upstream` — `modules/proxy/event_proxy.go:23` — 多上游未实现的占位注释 — 随 FEAT-001（多上游）一并处理。
- [ ] **PRX-011** [P2][安全] `InsecureSkipVerify` 配置项可被打开 — `modules/proxy/tls.go:58`（G402） — 需审计日志与醒目告警 — 开启时启动日志 WARN，并在 `diagnose` 中列为风险项。
- [ ] **PRX-012** [P1][依赖] GO-2026-7051 可达：`ReadKeepAlive.Read → tls.Conn.Read → idna.ToASCII` — `modules/proxy/proxy_read.go:229` — 构造的主机名可导致 CPU 耗尽 — 升级 `golang.org/x/net` 至 ≥ v0.64.0（见 DEP-001）。

### 3.1 WebSocket / TCP 代理

- [ ] **PRX-020** [P1][缺陷] WebSocket 双向转发忽略短写 — `modules/websocket/websocket.go:67,107` — 短写时帧数据丢失 — 用 `io.Copy` 或完整写循环。
- [ ] **PRX-021** [P2][可靠性] 只在 EOF 时半关闭，其他错误直接关闭且另一方向可能仍阻塞 — `modules/websocket/websocket.go:47` — 协程与 FD 泄漏风险 — 用 errgroup/ctx 协调两方向退出。
- [ ] **PRX-022** [P2][性能] 转发缓冲仅 1 KiB — `modules/websocket/websocket.go:39` — 系统调用多 — 32 KiB 池化缓冲。
- [ ] **PRX-023** [P2][可靠性] WebSocket 错误被忽略 — `modules/websocket/websocket.go:43,85`（G104）。
- [ ] **PRX-024** [P2][可维护性] `WebSocketHandler` 106 行 — `modules/websocket/websocket.go:15` — 拆分握手与转发。
- [ ] **PRX-025** [P2][可靠性] TCP 代理 10 处错误未处理 — `modules/proxy_tcp/event_proxy_tcp.go:32,44,50,60,63,74,83,89,100,104`（G104） — FD 泄漏不可见 — 统一 `defer` 关闭并记录。
- [ ] **PRX-026** [P2][可维护性] `ProxyEventTcp` 97 行，与 websocket 转发逻辑重复 — `modules/proxy_tcp/event_proxy_tcp.go:12` — 抽取共享的双向 pipe 工具（performance-slimming-plan 第 5 节同一结论）。
- [ ] **PRX-027** [P2][可观测性] TCP/WebSocket 隧道无字节数、时长统计 — 同上 — 访问日志与 metrics 缺失 — 在隧道结束时记录。

---

## 4. 缓存（modules/cache、modules/proxy/cache.go）

- [ ] **CACHE-001** [P0][安全] 缓存键未纳入 `Vary` — `modules/proxy/cache.go:49` — 按 `Accept-Language`/`Accept-Encoding` 变化的响应会串给其他客户端 — 解析 `Vary`，把对应请求头纳入键；无法支持的 Vary 不缓存。
- [ ] **CACHE-002** [P1][缺陷] 命中缓存时忽略 `If-None-Match`/`If-Modified-Since` — `modules/proxy/cache.go:109` — 浪费带宽，语义不完整 — 命中时做条件判断，满足则 304。
- [ ] **CACHE-003** [P2][缺陷] 剔除响应头按大小写敏感 map 匹配 — `modules/proxy/cache.go:157` — 非规范大小写的 `Set-Cookie` 可能被缓存 — 先 `CanonicalHeaderKey`。
- [ ] **CACHE-004** [P1][可靠性] 读即续期导致活跃内容永不过期 — `modules/cache/cache_index.go:39` — 过时内容无限期驻留（S-02 同源） — 写入时确定绝对过期时间，读不续期。
- [ ] **CACHE-005** [P2][可靠性] 容量上限是软上限，无主动淘汰 — `modules/cache/cache.go:217` — 满后新条目长期无法进入 — 实现 LRU/LFU 淘汰与按区磁盘统计。
- [ ] **CACHE-006** [P2][并发] 同键并发写入时容量记账回滚可能错配 — `modules/cache/cache.go:245` — 记账漂移 — 写入版本号或同键串行化。
- [ ] **CACHE-007** [P2][安全] 缓存键哈希使用 MD5 — `modules/cache/cache.go:8,114`（G401/G501） — 非安全用途但持续告警，且碰撞可被构造用于缓存投毒 — 改用 SHA-256 或 BLAKE3（已在依赖图中）。
- [ ] **CACHE-008** [P2][安全] 缓存目录权限 0755 — `modules/cache/cache.go:139,205`（G301） — 缓存可能含鉴权后内容 — 0750 或 0700。
- [ ] **CACHE-009** [P1][功能缺失] 缺少 `proxy_cache_lock` 请求合并 — `docs/nginx-core-gap.md` 代理缓存行 — 缓存失效瞬间击穿上游 — 使用 `singleflight` 按键合并回源。
- [ ] **CACHE-010** [P2][功能缺失] 缺少按键/前缀 purge 接口 — 同上 — 只能整区删除 — 增加 `cache purge --key/--prefix`（CLI + 桌面 + 文档）。
- [ ] **CACHE-011** [P2][功能缺失] 不支持 `stale-while-revalidate`/`stale-if-error` — 同上 — 上游故障时无法降级 — 按 RFC 5861 实现。
- [ ] **CACHE-012** [P2][可观测性] 缺少命中率、字节数、淘汰次数指标 — `modules/cache` — 无法评估缓存效果 — 接入 runtime metrics 与 `/runtime` 快照。
- [ ] **CACHE-013** [P2][测试] 缺少同键并发写/读与崩溃恢复测试 — `modules/cache/concurrent_test.go` — 补 race 场景与半写文件恢复用例。

---

## 5. 静态文件与压缩（modules/static、modules/compress、rewrite）

- [ ] **STA-001** [P1][缺陷] 静态文件无 ETag，`If-None-Match` 不支持 — `modules/static/static.go:221,307` — 仅靠秒级 `Last-Modified` 验证 — 生成弱 ETag（size+mtime），实现 RFC 9110 §13.2.2 条件优先级。
- [ ] **STA-002** [P1][缺陷] Range 不支持 `If-Range` — `modules/static/static.go:229` — 客户端可能拼接出损坏文件 — 校验 `If-Range`，不匹配返回 200 完整内容。
- [ ] **STA-003** [P2][缺陷] 多段 Range 被静默忽略 — `modules/static/static.go:410` — 行为未定义 — 实现 `multipart/byteranges` 或明确返回整文件并记录。
- [ ] **STA-004** [P2][缺陷] `int(payloadLen)` 在 32 位平台超大文件溢出 — `modules/static/static.go:307` — 错误的 `Content-Length` — 使用 `strconv.FormatInt(int64)`。
- [ ] **STA-005** [P1][性能] HTTP/2 静态响应把整个文件读入内存 — `modules/static/static.go:338` — 大文件并发下内存暴涨 — 流式写出（`io.Copy` 到 ResponseWriter）。
- [ ] **STA-006** [P2][性能] 压缩完整缓冲输出 — `modules/compress/compress.go:32` — 大文件压缩占用双倍内存 — 流式压缩或设置压缩大小上限 `gzip_max_size`。
- [ ] **STA-007** [P2][可维护性] `getResBytes` 268 行（全仓最长） — `modules/static/static.go:131` — 条件请求、Range、压缩、HEAD、日志混在一起 — 拆为 `resolveFile`/`evalConditional`/`evalRange`/`writeBody`。
- [ ] **STA-008** [P2][可靠性] 静态写出路径 15 处错误被忽略 — `modules/static/static.go:41,46,73,76,224,239,273,326,331,340,360,369,373,376,387`（G104） — 客户端断开等错误不可见 — 统一处理并计数。
- [ ] **STA-009** [P2][性能] 每请求 `strings.Split` 查 MIME — performance-slimming-plan P2 — 预建扩展名表。
- [ ] **STA-010** [P2][功能缺失] 未使用预压缩文件（`.gz`/`.br` 旁路文件，即 nginx `gzip_static`） — `modules/static` — 每次实时压缩浪费 CPU — 存在同名预压缩文件且客户端接受时直接发送。
- [ ] **STA-011** [P2][功能缺失] brotli 依赖在但响应路径不使用 — `docs/nginx-core-gap.md` 第 4 节第 5 条 — 依赖与能力不一致 — 要么接通 br 协商，要么从 go.mod 移除。
- [ ] **STA-012** [P2][安全] 压缩已压缩类型/含秘密页面的 BREACH 风险未评估 — `modules/compress` — 对 `image/*`、`application/zip` 压缩浪费 CPU；对含 CSRF token 的 HTML 压缩有 BREACH 风险 — 增加 `gzip_types` 白名单与最小长度。
- [ ] **STA-013** [P1][规范] 重定向固定 301 且不区分方法 — `modules/rewrite/rewrite.go:16` — POST 被浏览器改为 GET；301 被永久缓存难以撤回 — 支持配置 301/302/307/308，默认 302 或 308。
- [ ] **STA-014** [P2][可观测性] `rewrite`、`dev_mod` 响应漏记访问日志（S-29） — `modules/rewrite/rewrite.go:15-40`、`modules/dev_mod/dev_mod.go:15-20` — 补访问日志。

---

## 6. 安全模块（modules/safe、appfirewall、auth、site、certmanager）

- [ ] **SAFE-001** [P1][性能] 每次限流检查都全量扫描 IP 桶 — `modules/safe/limit.go:91` — `sweepLocked` 在热路径 O(n)，大量客户端时成为 DoS 放大器 — 改为后台周期清扫或时间轮。
- [ ] **SAFE-002** [P2][性能] 黑名单 `Contains` 双层线性遍历 — `modules/safe/blacklist.go:80` — 条目多时每请求开销线性增长 — 维护 IP 集合 + CIDR 前缀树。
- [ ] **SAFE-003** [P2][安全] 单条黑名单录入展开总量无上限 — `modules/safe/blacklist.go:157` — 多段范围可累积成巨大列表，耗尽内存 — 对整条与全表设置上限，改存 CIDR 不展开。
- [ ] **SAFE-004** [P2][并发] WAF 引擎原子替换后立即关闭旧引擎 — `modules/appfirewall/waf.go:34` — 在途请求可能使用已关闭的引擎 — 引用计数或延迟关闭。
- [ ] **SAFE-005** [P2][测试] `modules/safe/counts_test.go:54` 存在 `x || x` 恒等表达式 — staticcheck SA4000 — 断言写错导致测试无效 — 修正断言。
- [ ] **SAFE-006** [P1][功能缺失] 无“可信代理下的真实 IP”用于限流/黑名单 — `docs/nginx-core-gap.md` 第 3 节 — `trusted_proxies` 只用于 XFF 转发（`config/internal/loader/convert.go:158`），限流与黑名单仍用连接地址；挂 CDN 时全部客户端被视为同一 IP — 实现 `real_ip_header` + `set_real_ip_from`，在安全模块统一取 `ClientIP`。
- [ ] **SAFE-007** [P2][功能缺失] `Snapshot.LocationRejected` 无写入点，恒为 0 — `docs/product-design-latest.md` 第 8 节 — 对外暴露误导性数据 — 在 location 级拒绝处计数，并补测试。
- [ ] **SAFE-008** [P2][安全] 站点写入固定 `.tmp` 文件名 — `modules/site/site.go:99,165` — 并发写互相覆盖、可被 symlink 抢占 — `os.CreateTemp` 同目录生成。
- [ ] **SAFE-009** [P2][并发] 站点更新读-改-写无锁 — `modules/site/site.go:140` — 并发修改丢失更新 — 串行化或乐观版本检查。
- [ ] **SAFE-010** [P2][安全] 站点文件写入点存在路径污染告警 — `modules/site/site.go:172`（G703） — 文件名来自用户输入 — 写入前统一用 `pathguard` 校验在 `conf.d` 内。
- [ ] **SAFE-011** [P2][安全] 站点目录 0755、文件 0644 — `modules/site/site.go:95,99,172`（G301/G306） — 站点配置可能包含 Basic Auth 口令 — 目录 0750、文件 0640。
- [ ] **SAFE-012** [P2][安全] certmanager 目录 0755 — `modules/certmanager/manager.go:285`（G301） — ACME 账户私钥目录应 0700。
- [ ] **SAFE-013** [P2][功能缺失] ACME 只支持 `http-01`/`tls-alpn-01`，不支持 `dns-01`（通配符） — `docs/nginx-core-gap.md` 证书行 — 通配符证书依赖外部客户端 — 评估接入 libdns 提供商（依赖已在图中）。
- [ ] **SAFE-014** [P2][安全] Basic Auth 口令以明文存于站点文件 — `cli-monitor-followup.md` 第 5 节“`site show` 会打出口令” — 支持 bcrypt/htpasswd 哈希，`site show` 默认脱敏。
- [ ] **SAFE-015** [P2][测试] `modules/auth` 覆盖率 100% 但未见常量时间比较的测试约束 — `modules/auth` — 补“使用 `subtle.ConstantTimeCompare`”的回归断言。

---

## 7. 配置（config/）

### 7.1 schema 与加载

- [ ] **CFG-001** [P1][缺陷] 未知 JSON 字段被静默忽略 — `config/internal/schema/schema.go:18-22` — 拼错的安全/限制字段无声失效 — `check`/`reload` 提供严格模式（`DisallowUnknownFields`）并默认告警。
- [ ] **CFG-002** [P2][缺陷] `listen` 数字接受小数 — `config/internal/schema/schema.go:30-45` — `80.5` 被格式化成字符串进入后续流程 — 只接受整数。
- [ ] **CFG-003** [P2][缺陷] 空 `listen` 列表序列化为 `[]` — `config/internal/schema/schema.go:63-72` — 无法区分缺省与错误 — 校验入口拒绝空列表。
- [ ] **CFG-004** [P2][缺陷] 未知路径类型静默回落为 `LOCAL` — `config/internal/loader/convert.go:307-324` — 拼错可能意外开放静态目录 — 校验阶段报错。
- [ ] **CFG-005** [P2][缺陷] `zip` 类型大小写/空白敏感，非法值静默为不压缩 — `config/internal/loader/convert.go:289-305` — 规范化或报错。
- [ ] **CFG-006** [P2][缺陷] `normalizeMethods` 不去重 — `config/internal/loader/convert.go:272-286` — 去重并保序。
- [ ] **CFG-007** [P2][缺陷] `splitProxyPass` 对无效 URL 仍返回地址 — `config/internal/loader/convert.go:327-339` — 错误延迟到运行期 — 校验 scheme/host/port/userinfo。
- [ ] **CFG-008** [P2][缺陷] 代理转发使用 `EscapedPath` 语义未定义 — `config/internal/loader/convert.go:334-335` — `%2F` 等编码边界行为不确定 — 定义语义并补测试。
- [ ] **CFG-009** [P2][缺陷] 同一 server 内重复 `listen` 未去重 — `config/internal/loader/convert.go:219-239` — 产生重复运行期 server — 校验拒绝。
- [ ] **CFG-010** [P2][可靠性] 符号链接扫描错误被 `continue` 吞掉 — `config/internal/loader/convert.go:52-63` — 绕过 `check-at-load`（S-25 同源） — 扫描失败按策略报错。
- [ ] **CFG-011** [P2][安全] 相对 include 回退到工作目录 — `config/internal/loader/convert.go:167-184` — 不同启动目录加载不同配置 — 以配置文件所在目录为唯一基准。
- [ ] **CFG-012** [P2][可维护性] `validateServerWith` 127 行、`validateConfigAt` 92 行 — `config/internal/validate/validate.go:394,94` — 拆分为按字段的小校验器。
- [ ] **CFG-013** [P2][缺陷] 主配置与 include 的重复 `server_name`/监听冲突需在合并视图上统一检测 — `config/internal/validate/validate.go:125-143,255-281` — 交叉冲突可能漏检 — 在合并后统一检查并补用例。
- [ ] **CFG-014** [P2][安全] TLS 只校验文件存在，不校验证书/私钥配对与私钥权限 — `config/internal/validate/validate.go:326-345` — `tls.LoadX509KeyPair` 验证配对，私钥权限过宽告警。
- [ ] **CFG-015** [P1][安全] 无法配置 TLS 最低版本与密码套件 — `config/internal/schema/schema.go:200-213` — 合规场景（等保、PCI）需要禁 TLS1.0/1.1 与弱套件 — 增加 `ssl_protocols`、`ssl_ciphers`、`ssl_prefer_server_ciphers`（三端同步）。
- [ ] **CFG-016** [P2][功能缺失] 无 HSTS、OCSP Stapling 配置 — `config/internal/schema` — HTTPS 站点基础能力 — 增加 `hsts` 与 OCSP stapling。
- [ ] **CFG-017** [P2][测试] `config/internal/schema` 覆盖率 0%，`config/internal/source` 0%，`config` 15.4%，`config/internal/paths` 35.7% — 关键解析层无直接单测 — 补表驱动与 fuzz 测试。
- [ ] **CFG-018** [P2][测试] `config/internal/sitefile/sitefile_test.go:136` 赋值未使用 — staticcheck SA4006 — 测试意图失效 — 修正断言。

### 7.2 include 与路径

- [ ] **CFG-030** [P2][功能缺失] include 不支持 glob — `config/internal/source/source.go:18-61` — 无法 `conf.d/*.json` 精确筛选 — 支持 glob 并定义递归语义。
- [ ] **CFG-031** [P2][可靠性] include 遍历未显式排序 — `config/internal/source/source.go:46-60` — 冲突时合并结果依赖文件系统顺序 — 显式排序并定义冲突策略。
- [ ] **CFG-032** [P2][安全] include 递归无数量/深度上限 — 同上 — 异常目录导致启动/reload 卡死 — 设置上限。
- [ ] **CFG-033** [P2][安全] `PathIn` 按文件是否存在选择解析结果 — `config/internal/paths/paths.go:67-93` — 环境相关的路径选择 — 固定基准，兼容回退需显式开关。
- [ ] **CFG-034** [P2][可靠性] `Stat` 任意错误被视作不存在 — `config/internal/paths/paths.go:96-99` — 权限错误被掩盖 — 返回错误。
- [ ] **CFG-035** [P2][安全] `WithinRoot` 存在 TOCTOU 竞态 — `config/internal/paths/candidate.go:58-87` — 校验后路径组件可被替换为 symlink — 敏感写入使用 `os.Root`（Go 1.24+）/`openat`。
- [ ] **CFG-036** [P2][测试] 候选路径检查缺 Windows 卷路径、UNC、反斜杠组合测试 — `config/internal/paths/candidate.go:42-50`。
- [ ] **CFG-037** [P2][缺陷] 端口扫描静默忽略 `ListenPort` 返回 0 的项 — `config/internal/scan/ports.go:48-55` — 复用完整监听校验并报告位置。

### 7.3 写回（acme/tlsconf/proxyconf/cacheconf）

- [ ] **CFG-050** [P2][缺陷] 代理配置回读校验漏比 `upstream_timeout`/`tunnel_idle_timeout` — `config/internal/proxyconf/write.go:139-157` — 写错仍通过 — 回读比较全部持久化字段。
- [ ] **CFG-051** [P2][缺陷] 代理成员删除大小写不敏感，与 JSON 键语义不一致 — `config/internal/proxyconf/write.go:112-117` — 误删 `Proxy` 字段 — 统一大小写敏感。
- [ ] **CFG-052** [P2][可维护性] ACME/TLS/Proxy 各自实现原子写、回读、权限继承 — `config/internal/acme/write.go:20-35` 等 — 行为漂移风险 — 抽取共享文件事务层。
- [ ] **CFG-053** [P2][安全] CLI 写回配置文件权限 0644 — `cmd/internal/configcmd/tls.go:90`、`cmd/internal/configcmd/proxy.go:133`、`cmd/internal/acmecmd/acme.go:214`、`cmd/internal/cachecmd/cache.go:422`（G306） — 配置含 EAB 密钥/口令 — 继承原文件权限，新建默认 0640。

### 7.4 功能

- [ ] **CFG-070** [P2][功能缺失] 无环境变量插值 — `config/internal/loader/convert.go:79-102` — 容器部署无法注入密钥 — 支持 `${ENV}` 并定义转义与缺失处理。
- [ ] **CFG-071** [P3][文档] 无从 schema 自动生成的配置参考 — `config/internal/schema/schema.go:106-229` — 用户难以发现默认值与约束 — 生成 `docs/feature/config-reference.md` 并在测试中检查漂移。
- [ ] **CFG-072** [P3][功能缺失] 无 JSON Schema 文件供编辑器补全 — `config/` — 生成 `fast-https.schema.json` 并在示例中引用 `$schema`。

---

## 8. infra 与 monitor

### 8.1 infra/jsonc

- [ ] **INF-001** [P2][缺陷] 未闭合块注释吞到文件末尾 — `infra/jsonc/jsonc.go:50-67` — 错误位置难定位 — 显式报错并给出偏移。
- [ ] **INF-002** [P2][缺陷] 不报告非法控制字符/无效 UTF-8 — `infra/jsonc/jsonc.go:21-74` — 诊断差 — 保留源位置的错误。
- [ ] **INF-003** [P2][性能] `StripComments` 复制输入后再扫描尾逗号，两遍线性扫描 — `infra/jsonc/jsonc.go:21-22,77-81` — 合并扫描。
- [ ] **INF-004** [P2][测试] 注释/尾逗号/CRLF/转义组合边界缺 fuzz — `infra/jsonc/jsonc.go:40-101` — 增加 `FuzzStripComments`。
- [ ] **INF-005** [P2][缺陷] `deleteMember` 单行对象删除首字段会切掉 `{`（S-21） — `infra/jsonc/path.go:213-228` — 复核是否已修并补用例。

### 8.2 infra/files

- [ ] **INF-010** [P1][可靠性] 原子写入忽略 `Chmod` 失败 — `infra/files/atomic.go:35-37` — 敏感文件可能以错误权限发布 — 返回错误。
- [ ] **INF-011** [P2][可靠性] rename 前未 `Sync` 临时文件、rename 后未同步父目录 — `infra/files/atomic.go:25-44` — 断电丢数据 — 补 fsync。
- [ ] **INF-012** [P2][可靠性] 原子替换不保留属主/扩展属性 — `infra/files/atomic.go:22-44` — root 运行改写后属主变化 — 明确策略并在 Unix 上 `Chown`。
- [ ] **INF-013** [P2][安全] `MkdirAll` 固定 0755 — `infra/files/atomic.go:17-20`（G301） — 由调用方指定权限。

### 8.3 infra/logging

- [ ] **INF-020** [P1][可靠性] 文件日志无内置轮转 — `infra/logging/logger.go:197-240` — 归档/Docker/Windows 形态没有 logrotate，长期运行耗尽磁盘 — 内置按大小/天轮转与保留数（Linux 包形态可保留 logrotate），提供 `reopen` 信号（见 FEAT-012）。
- [ ] **INF-021** [P1][并发] reload 关闭旧日志文件时旧 logger 可能仍在写 — `infra/logging/logger.go:169-193` — 写入已关闭文件 — 引用计数或延迟关闭。
- [ ] **INF-022** [P1][并发] `openLogSet` 在新文件全部打开前就发布 logger — `infra/logging/logger.go:197-227` — 部分失败时违反“失败保留旧日志” — 先构建完整集合再一次性发布。
- [ ] **INF-023** [P2][安全] 日志目录 0755、文件 0644 — `infra/logging/logger.go:205,248`（G301/G302） — 访问日志含 IP、URL、可能的 token — 目录 0750、文件 0640。
- [ ] **INF-024** [P2][性能] 控制台错误镜像每条日志 JSON 解码再编码 — `infra/logging/logger.go:105-146` — 告警风暴时 CPU 放大 — 事件构造时直接双写。
- [ ] **INF-025** [P2][缺陷] `consoleWriter.Write` 忽略镜像写入错误 — `infra/logging/logger.go:99-117` — 计数并限频告警。
- [ ] **INF-026** [P2][并发] 控制台目标/级别为无锁全局变量 — `infra/logging/logger.go:75-85,150-165` — 运行期调用有数据竞争 — 原子替换。
- [ ] **INF-027** [P2][缺陷] `System()`/`Access()` 理论上可返回 nil — `infra/logging/logger.go:38-47` — 提供 Nop 默认值。
- [ ] **INF-028** [P2][可观测性] 日志文件打开失败只写控制台 — `infra/logging/logger.go:169-179` — 暴露日志健康状态到 `/runtime`。
- [ ] **INF-029** [P2][测试] `infra/logging` 覆盖率 22.1%、`runtime/dynlog` 13.7% — 补 reload 切换、失败回退测试。
- [ ] **INF-030** [P2][安全] 访问日志未对 CR/LF/控制字符转义（日志注入） — `runtime/dynlog` — 若为纯文本格式，攻击者可伪造日志行 — 对用户可控字段转义。

### 8.4 monitor

- [ ] **MON-001** [P1][可靠性] JSONL 轮转多进程竞态 — `monitor/events.go:137-194` — 同时运行两个 Monitor 互相覆盖 — 进程锁 + 单实例检测。
- [ ] **MON-002** [P1][安全] 状态/事件目录 0755、文件 0644 — `monitor/events.go:104-118,138,152`（G301/G302/G306） — 收紧权限。
- [ ] **MON-003** [P1][可靠性] `WriteStatus` 使用固定 `.tmp` — `monitor/events.go:104-121` — 唯一临时文件。
- [ ] **MON-004** [P2][可靠性] 超大单条记录使轮转上限失效 — `monitor/events.go:137-160` — 拒绝或截断超大记录。
- [ ] **MON-005** [P2][可靠性] 轮转删除失败被忽略 — `monitor/events.go:164-166` — 仅忽略 NotExist。
- [ ] **MON-006** [P2][可靠性] 无总磁盘预算 — `monitor/events.go:137-160` — 增加总量上限校验。
- [ ] **MON-007** [P2][缺陷] 配置合并无法显式设零值 — `monitor/config.go:149-183` — 使用指针/presence 类型。
- [ ] **MON-008** [P2][缺陷] Duration 数字转换不检测溢出/NaN — `monitor/config.go:53-70`。
- [ ] **MON-009** [P2][缺陷] JSON `null` duration 被静默当缺省 — `monitor/config.go:53-58`。
- [ ] **MON-010** [P2][安全] `snapshot_url` 可指向任意地址（SSRF 面） — `monitor/config.go:228-233` — 默认限定回环。
- [ ] **MON-011** [P2][可靠性] HTTP client 默认跟随重定向、无独立 transport 超时 — `monitor/collector.go:76-91`。
- [ ] **MON-012** [P2][缺陷] 响应体 1 MiB 截断后报 JSON 错误，无法识别超限 — `monitor/collector.go:112-115` — 多读 1 字节判定。
- [ ] **MON-013** [P2][安全] 原始错误文本写入事件文件 — `monitor/rules.go:82-85,347-355` — 脱敏与截断。
- [ ] **MON-014** [P2][可靠性] 端口探测无并发上限 — `monitor/rules.go:225-246` — 加信号量与 ctx。
- [ ] **MON-015** [P2][缺陷] 端口范围未校验 — `monitor/rules.go:319-333`。
- [ ] **MON-016** [P2][缺陷] `probeAddr` 对具体绑定地址直接拨出，与“只拨回环”注释不符 — `monitor/rules.go:319-339`。
- [ ] **MON-017** [P2][缺陷] 卡死规则只看累计请求不变 — `monitor/rules.go:278-299` — 定义活动请求窗口条件。
- [ ] **MON-018** [P2][缺陷] 5xx 比例窗口未按采样间隔归一 — `monitor/rules.go:149-190`。
- [ ] **MON-019** [P2][测试] 计数器回退、时钟回拨组合未覆盖 — `monitor/rules.go:155-174`。
- [ ] **MON-020** [P2][可观测性] 落盘失败不影响 `RunOnce` 结果 — `monitor/runner.go:43-64` — 暴露连续失败计数。
- [ ] **MON-021** [P2][可靠性] 状态不含最后成功采集时间 — `monitor/runner.go:81-96`。
- [ ] **MON-022** [P2][可靠性] 非法 interval 会让 `NewTicker` panic — `monitor/runner.go:67-74` — 构造时校验。
- [ ] **MON-023** [P3][可靠性] ctx 已取消仍先采集一次 — `monitor/runner.go:67-69`。
- [ ] **MON-024** [P2][测试] 轮转缺并发/超大行/删除失败/崩溃恢复测试 — `monitor/events.go:137-194`。
- [ ] **MON-025** [P3][功能缺失] 无 Webhook/邮件告警外送（F4） — `cli-monitor-followup.md` 第 4 节 — 另案立项。
- [ ] **MON-026** [P3][功能缺失] 无内存/FD/CPU 资源规则（F4） — 同上。

---

## 9. management 与 cmd

### 9.1 management/state、cfgver、txn

- [ ] **MGT-001** [P1][并发] 清理陈旧锁时存在竞态 — `management/state/dir.go:129-153` — 另一进程刚接管的新锁被误删（S-13） — OS 文件锁（`flock`/`LockFileEx`）。
- [ ] **MGT-002** [P2][并发] 锁释放只按 PID 校验 — `management/state/dir.go:157-168` — 每次加锁生成 token，释放时核验。
- [ ] **MGT-003** [P2][并发] 同进程无条件可重入 — `management/state/dir.go:139-143` — 同进程并发操作不互斥。
- [ ] **MGT-004** [P2][可靠性] 锁记录写入非原子 — `management/state/dir.go:100,116-129`（G302）。
- [ ] **MGT-005** [P2][可维护性] `writeJSON` 未使用 — `management/state/atomic.go:46`（U1000） — 删除。
- [ ] **MGT-006** [P1][可靠性] 配置版本快照无保留策略 — `management/cfgver/cfgver.go:145-196` — 状态目录无限增长 — 增加 `max_versions`/容量上限与清理命令。
- [ ] **MGT-007** [P2][安全] 删除版本未校验版本名合法 — `management/cfgver/cfgver.go:613-645` — 要求 `IsVersionName`。
- [ ] **MGT-008** [P2][安全] 恢复证书不校验快照哈希 — `management/cfgver/cfgver.go:240-263` — 先校验再原子替换。
- [ ] **MGT-009** [P2][安全] 证书快照收集目录下任意文件 — `management/cfgver/cfgver.go:344-383` — 白名单扩展名。
- [ ] **MGT-010** [P2][可靠性] 文件复制截断目标且无 fsync — `management/cfgver/cfgver.go:459-486`。
- [ ] **MGT-011** [P1][安全] 快照/事务写回仍使用 0644 — `management/cfgver/cfgver.go:172`（G302）、`management/txn/files.go:97` — 私钥与含口令配置全局可读（S-15 仍部分存在） — 继承源文件权限，私钥 0600。
- [ ] **MGT-012** [P2][可维护性] `txn.Apply` 190 行 — `management/txn/txn.go:119` — 事务核心难以审查 — 拆分阶段（prepare/validate/commit/reload/health/rollback）。

### 9.2 management/siteops、logquery、operation、其它

- [ ] **MGT-020** [P2][安全] siteops 写入点 G703 路径污染 — `management/siteops/siteops.go:184,220`、`management/siteops/location.go:213,321` — 统一经过 `pathguard`。
- [ ] **MGT-021** [P2][安全] siteops 目录 0755、文件 0644 — `management/siteops/siteops.go:119,175,184,220`、`management/siteops/location.go:213,321`。
- [ ] **MGT-022** [P2][可维护性] `SetExtraLocations` 102 行、`applyAdvanced` 85 行 — `management/siteops/location.go:231`、`management/siteops/siteops.go:520`；`siteops.go` 全文件 972 行 — 拆分文件。
- [ ] **MGT-023** [P2][性能] 日志查询单次最多扫 64 MiB — `management/logquery/query.go:235,470-521` — 并发查询放大 IO — 反向读取 + 时间索引提前停止 + 并发限流。
- [ ] **MGT-024** [P2][性能] 单行上限 1 MiB 远大于返回字段 1 KiB — `management/logquery/query.go:25-34`。
- [ ] **MGT-025** [P2][可维护性] `logquery.Run` 144 行 — `management/logquery/query.go:158`。
- [ ] **MGT-026** [P2][可靠性] logquery 关闭错误被忽略 — `management/logquery/query.go:464`（G104）。
- [ ] **MGT-027** [P2][可维护性] `monview.ReadEvents` 81 行 — `management/monview/monview.go:189`。

### 9.3 cmd/internal/procctl、servicecmd

- [ ] **CLI-001** [P1][可靠性] 后台启动 ready 超时仍返回成功 — `cmd/internal/servicecmd/daemon_unix.go:129-153` — 未监听的服务被报告为成功 — 返回“状态未知”错误码。
- [ ] **CLI-002** [P1][可靠性] Windows `stop` 直接 `Kill()` — `cmd/internal/servicecmd/daemon_windows.go:169-171` — 无优雅停机，日志与事务可能被截断 — 命名管道/控制事件实现优雅停机。
- [ ] **CLI-003** [P2][并发] Windows ready 文件“创建后立即删除”留下抢占窗口 — `cmd/internal/servicecmd/daemon_windows.go:46-51`。
- [ ] **CLI-004** [P2][可靠性] ready 文件只判断非空 — `cmd/internal/servicecmd/daemon_windows.go:129-146` — 校验 nonce 与 PID。
- [ ] **CLI-005** [P2][可靠性] daemon 日志打开失败输出丢到 `/dev/null` — `cmd/internal/servicecmd/daemon_unix.go:60-78`。
- [ ] **CLI-006** [P2][安全] 子进程参数来自可变数据 — `cmd/internal/servicecmd/daemon_unix.go:59`（G702/G204） — 确认只来自 `os.Executable()` 与固定参数，加注释与 `#nosec` 说明。
- [ ] **CLI-007** [P2][安全] daemon 日志目录 0755、文件 0644 — `cmd/internal/servicecmd/daemon_log.go:33,37`。
- [ ] **CLI-008** [P2][可观测性] `/runtime` 端点监听失败只记日志 — `cmd/internal/servicecmd/runtime_endpoint.go:24-35` — 在 `service status` 中体现。
- [ ] **CLI-009** [P2][安全] `/runtime` 端点无身份校验 — `cmd/internal/servicecmd/runtime_endpoint.go:19-20,83-92` — 本机任意用户可读 — Unix socket(0600)/Windows 命名管道 ACL 或本机令牌。
- [ ] **CLI-010** [P2][功能缺失] `/runtime` 端口写死 9088（F3） — `cli-monitor-followup.md` 第 4 节 — 可配置。
- [ ] **CLI-011** [P2][可靠性] PID 文件非原子写入 — `cmd/internal/procctl/pid.go:40-63`。
- [ ] **CLI-012** [P2][规范] `WritePidTo` 接受 `pid <= 0` — 同上。
- [ ] **CLI-013** [P2][安全] PID 文件 0644、目录 0755 — `cmd/internal/procctl/pid.go:42,56`。
- [ ] **CLI-014** [P2][可靠性] PID 文件缺 `StartKey` 校验，PID 复用可误杀（S-30） — `cmd/internal/procctl/pid.go:31-100`。
- [ ] **CLI-015** [P2][测试] `servicecmd` 覆盖率 9.3%、`procctl` 11.1%、`cli` 5.2%、`inspectcmd` 0% — 进程生命周期是高风险路径 — 补跨平台测试。

### 9.4 CLI 命令与体验

- [ ] **CLI-030** [P2][可维护性] 未使用函数 `resolveDiffCandidate`、`siteFlagChanged`、`fillSiteCerts` — `cmd/internal/configcmd/cmd.go:319`、`cmd/internal/sitecmd/site.go:44,152`（U1000） — 删除（`fillSiteCerts` 还是 S-11 含空格文件名问题来源）。
- [ ] **CLI-031** [P3][可维护性] 测试中未使用的 `contains`、`seedSite` — `cmd/internal/acmecmd/acme_test.go:581`、`cmd/internal/sitecmd/site_test.go:340`。
- [ ] **CLI-032** [P2][可维护性] `addSiteWriteCommands` 139 行、`RunUpdate` 96 行、`collectAddInput` 89 行、`promptSite` 86 行 — `cmd/internal/sitecmd/site_write.go:15,278,187`、`cmd/internal/sitecmd/site.go:434`。
- [ ] **CLI-033** [P2][可维护性] `promptACME` 101 行 — `cmd/internal/acmecmd/acme.go:226`。
- [ ] **CLI-034** [P2][可维护性] `commandList` 83 行 — `cmd/commands.go:38`。
- [ ] **CLI-035** [P2][缺陷] `StartHandler()` 返回值被忽略 — `cmd/commands.go:216`（G104） — 启动失败退出码仍为 0。
- [ ] **CLI-036** [P1][功能缺失] `cert renew` 未实现，也没有 `NOT_SUPPORTED` 壳（F1/F2） — `cli-monitor-followup.md` 第 4 节 — 先补退出码 11 的壳，再按安全评审实现。
- [ ] **CLI-037** [P2][安全] 非 `--json` 的 `site show` 打印口令 — `cli-monitor-followup.md` 第 5 节 — 默认脱敏，`--reveal` 显式显示。
- [ ] **CLI-038** [P2][体验] `config show` 读磁盘而非进程内快照，`config_dirty_hint` 只比 mtime — 同上 — 提供 `--running` 读 `/runtime` 快照，dirty 判断用内容哈希。
- [ ] **CLI-039** [P2][功能缺失] 缺少 `logs reopen`/`service reopen-logs`（nginx `-s reopen`） — `cmd/` — 配合 logrotate copytruncate 外的轮转方式。
- [ ] **CLI-040** [P3][体验] 缺少 shell 补全安装说明（cobra 已支持 `completion`） — `docs/cli/` — 在 man 与 usage 中补充。

---

## 10. 桌面端（desktop/）

### 10.1 安全

- [ ] **DSK-001** [P1][安全] PowerShell 提权命令路径插值可被 `$()` 展开 — `desktop/internal/view/cert_trust.go:105-108`（G204） — 路径含特殊字符时注入（S-14） — 用 `-EncodedCommand` 或参数数组传参，并加特殊字符回归测试。
- [ ] **DSK-002** [P2][安全] 导入根 CA 的 Go 入口无确认令牌 — `desktop/internal/view/cert_trust.go:92-111` — 前端绕过弹窗即可调用 — 一次性确认 token。
- [ ] **DSK-003** [P2][体验] CA 导入后不核验系统信任状态 — `desktop/internal/view/cert_trust.go:114-122`。
- [ ] **DSK-004** [P2][安全] `v-html` 渲染帮助/关闭/信任说明 — `desktop/frontend/src/components/common/HelpDialog.vue:292`、`CloseDialog.vue:27`、`TrustDialog.vue:76` — 改用组件插值或 DOMPurify。
- [ ] **DSK-005** [P2][安全] `OpenPath` 未限制路径/协议 — `desktop/service.go:300-302` — 拒绝 URL、设备路径与越界路径。
- [ ] **DSK-006** [P2][安全] 子进程启动参数来自变量 — `desktop/internal/view/state.go:192,809-813`、`desktop/internal/view/monitor.go:101`、`desktop/internal/cli/cli.go:74`（G204） — 审计来源并注释。
- [ ] **DSK-007** [P2][安全] 配置编辑器写入 0644/0755 且有 G703 告警 — `desktop/internal/configops/editor.go:306,333,345`。

### 10.2 进程与可靠性

- [ ] **DSK-010** [P2][可靠性] 启动后 `Wait` 错误被丢弃 — `desktop/internal/view/state.go:192-198` — 立即崩溃时 UI 无提示 — 推送事件给前端。
- [ ] **DSK-011** [P2][可靠性] 停止服务固定 sleep 后检查 — `desktop/internal/view/state.go:212-225`。
- [ ] **DSK-012** [P2][性能] 就绪等待短间隔轮询 — `desktop/internal/view/state.go:240-250` — 指数退避。
- [ ] **DSK-013** [P2][可靠性] `EnsureServerRunning` 失败只返回文字 — `desktop/internal/view/state.go:145-173` — 返回结构化状态。
- [ ] **DSK-014** [P2][缺陷] reload 等待超时仍报告“正在启动” — `desktop/service.go:275-294`。
- [ ] **DSK-015** [P2][可靠性] `QuitApp` 忽略停止错误，且遗留 monitor 孤儿进程（S-28） — `desktop/service.go:63-79`、`desktop/tray.go:67-70`。
- [ ] **DSK-016** [P2][并发] `mainWindow` 包级变量无同步 — `desktop/service.go:24-31`。
- [ ] **DSK-017** [P2][可维护性] `advancedArgs` 未使用 — `desktop/internal/siteops/editor.go:509`（U1000）。
- [ ] **DSK-018** [P2][可维护性] `FriendlyMessage` 84 行字符串匹配错误翻译 — `desktop/internal/cli/friendly.go:62` — CLI 输出结构化错误码后按码映射。
- [ ] **DSK-019** [P2][可维护性] `view/state.go` 820 行、`siteops/editor.go` 868 行 — 拆文件。

### 10.3 前端状态与体验

- [ ] **DSK-030** [P2][缺陷] overview 并发刷新旧响应覆盖新数据 — `desktop/frontend/src/stores/overview.ts:11-26` — 请求序号或合并进行中请求。
- [ ] **DSK-031** [P2][缺陷] 轮询每轮先清空 error 导致错误提示闪烁 — `desktop/frontend/src/stores/overview.ts:15-23`。
- [ ] **DSK-032** [P2][缺陷] 站点写成功但刷新失败时状态不透明 — `desktop/frontend/src/stores/sites.ts:18-33`。
- [ ] **DSK-033** [P2][性能] `useIntervalFn` 不等待异步回调，慢请求重叠 — `desktop/frontend/src/composables/usePolling.ts:8-21` — in-flight 锁或递归 setTimeout。
- [ ] **DSK-034** [P2][体验] 全局错误仅写控制台 — `desktop/frontend/src/main.ts:10-14` — 可见错误与重试入口。
- [ ] **DSK-035** [P2][缺陷] localStorage 访问无异常保护 — `desktop/frontend/src/i18n/config.ts:13-24`。
- [ ] **DSK-036** [P2][体验] 设置页把多个独立请求合并为单一失败状态并清空表单 — `desktop/frontend/src/views/settings/index.vue:82-106`。
- [ ] **DSK-037** [P2][可维护性] `SiteDialog.vue` 620 行 — `desktop/frontend/src/components/common/SiteDialog.vue` — 拆为基础/TLS/代理/高级子组件。
- [ ] **DSK-038** [P2][性能] 窗口隐藏/最小化时轮询未暂停 — `desktop/frontend/src/composables/usePolling.ts` — 监听 `visibilitychange` 暂停。

### 10.4 CLI 与 GUI 能力差距（AGENT.md 硬规则 6）

- [ ] **DSK-050** [P1][功能缺失] GUI 不能编辑 `http.server[]` 与 `acme.cas` — `desktop/internal/configops/editor.go:38-39`。
- [ ] **DSK-051** [P1][功能缺失] GUI 缺配置版本列表/恢复/删除 — CLI 见 `cmd/internal/configcmd/cmd.go:106-178`。
- [ ] **DSK-052** [P1][功能缺失] GUI 缺 config diff/apply/rollback — CLI 见 `cmd/internal/configcmd/cmd.go:233-384`。
- [ ] **DSK-053** [P2][功能缺失] GUI 缺 `config tls`/`config tls show` 专用入口 — CLI 见 `cmd/internal/configcmd/tls.go:18-45`。
- [ ] **DSK-054** [P1][测试] 缺 schema ↔ `configSpecs` 差异测试 — `desktop/internal/configops/editor.go:51-94` — 新配置项漏 GUI 时测试失败。
- [ ] **DSK-055** [P2][国际化] `configSpecs` 标签/帮助在 Go 端硬编码中文 — `desktop/internal/configops/editor.go:51-94` — 改为 i18n key。
- [ ] **DSK-056** [P3][规范] 界面直接暴露历史拼写 `http.blaklist` — `desktop/internal/configops/editor.go:90` — 友好名称 + 说明。
- [ ] **DSK-057** [P2][国际化] 服务端错误文案硬编码中文 — `desktop/service.go:88-101`。

### 10.5 工程化与无障碍

- [ ] **DSK-070** [P2][测试] 前端无单元/组件测试 — `desktop/frontend/package.json:6-12` — 引入 Vitest + @vue/test-utils，先覆盖 stores 与 SiteDialog。
- [ ] **DSK-071** [P2][规范] 前端无 ESLint/Prettier — 同上。
- [ ] **DSK-072** [P2][无障碍] 设置页目录跳转后不移动焦点 — `desktop/frontend/src/views/settings/index.vue:91-95`。
- [ ] **DSK-073** [P2][无障碍] 帮助目录未暴露 `aria-current` — `desktop/frontend/src/components/common/HelpDialog.vue:275-289`。
- [ ] **DSK-074** [P3][CI] 前端 `typecheck`/`i18n:check` 未纳入 CI — `.workflow/go-test.yml`。

---

## 11. 构建、CI、发布、打包、依赖

### 11.1 CI

- [ ] **BLD-001** [P1][CI] 无 OS/架构矩阵 — `.workflow/go-test.yml:1-24` — 增加 linux/windows/macos 与 `-tags=rpm`。
- [ ] **BLD-002** [P1][CI] 未跑 vet、race、coverage、govulncheck — `.workflow/go-test.yml:20-24`。
- [ ] **BLD-003** [P1][CI] 无 staticcheck/gosec 门禁 — 本次扫描发现 24 + 200 条 — 引入 `golangci-lint` 并设基线。
- [ ] **BLD-004** [P2][CI] runtime/apply E2E 需手动开启 — `docs/develop/plans/cli-monitor-followup.md:37-50`（V7）。
- [ ] **BLD-005** [P2][CI] 发行版容器安装验证不在 CI — `tests/packaging/distro/run.sh`（V3）。
- [ ] **BLD-006** [P2][CI] `goreleaser check` 与 snapshot 未在 CI — `build/goreleaser.yaml`（V4）。
- [ ] **BLD-007** [P2][CI] 无覆盖率趋势与阈值 — 本次 14 个包 < 40% — 上传覆盖率并对新代码设阈值。
- [ ] **BLD-008** [P2][CI] 桌面端 Go 测试与前端构建不在 CI（V5）。

### 11.2 发布与供应链

- [ ] **BLD-020** [P2][发布] 无签名与 SBOM — `build/goreleaser.yaml` checksum 段 — cosign 签名 + syft SBOM。
- [ ] **BLD-021** [P2][发布] 无可复现构建验收 — 同上。
- [ ] **BLD-022** [P2][发布] snapshot `version_template` 写死版本 — 同上 — 由 `bump-version` 校验一致性。
- [ ] **BLD-023** [P3][发布] Windows 安装包与 exe 未做代码签名 — `build/installer/windows/fast-https.nsi` — SmartScreen 告警。

### 11.3 容器与 systemd

- [ ] **BLD-030** [P1][安全] 容器以 root 运行 — `build/docker/alpine.Dockerfile` — 非特权用户 + `cap_net_bind_service`。
- [ ] **BLD-031** [P2][安全] 无 `HEALTHCHECK` — 同上。
- [ ] **BLD-032** [P2][安全] 基础镜像未固定 digest — 同上。
- [ ] **BLD-033** [P3][安全] 评估 distroless/scratch 运行镜像 — 同上。
- [ ] **BLD-034** [P1][安全] 主服务 systemd 单元缺 sandboxing — `build/packaging/systemd/fast-https.service:7-29` — `ProtectSystem=strict`、`ReadWritePaths=`、`NoNewPrivileges`、`PrivateTmp`、`ProtectHome`。
- [ ] **BLD-035** [P1][安全] systemd 以 root 运行 — 同上 — 专用用户 + `AmbientCapabilities=CAP_NET_BIND_SERVICE`。
- [ ] **BLD-036** [P2][安全] Monitor 单元同样未收紧 — `build/packaging/systemd/fast-https-monitor.service:10-22`。
- [ ] **BLD-037** [P2][打包] `package.ps1 -SkipBuild` 不校验 `dist/metadata.json` 与当前版本一致 — `build/package.ps1`。
- [ ] **BLD-038** [P2][打包] `package.sh` 与 `package.ps1` 行为无等价性测试 — `build/package.sh`、`build/package.ps1`。
- [ ] **BLD-039** [P2][打包] `bump-version` 只有 PowerShell 版本 — `build/bump-version.ps1` — Linux 开发者需 pwsh — 提供 `bump-version.sh` 或 Go 实现。
- [ ] **BLD-040** [P2][规范] `.gitattributes` 未覆盖 `*.http` 等协议夹具（BASE-001 根因） — `.gitattributes` — 对所有依赖精确字节的 testdata 声明 `-text`。

### 11.4 依赖

- [ ] **DEP-001** [P0][安全] `golang.org/x/net v0.61.0` 存在可达漏洞 GO-2026-7051 — `go.mod` — 升级至 ≥ v0.64.0（最新 v0.65.0）。
- [ ] **DEP-002** [P1][依赖] `github.com/guardianwaf/guardianwaf v0.6.0 → v1.0.0`（主版本稳定） — `go.mod` — 评估 API 变化后升级（与 SAFE-004 关闭语义一起验证）。
- [ ] **DEP-003** [P2][依赖] `github.com/klauspost/compress v1.17.2 → v1.21.0` — 落后多个小版本，含性能与安全修复。
- [ ] **DEP-004** [P2][依赖] `github.com/mholt/acmez/v3 v3.1.7 → v3.2.0`。
- [ ] **DEP-005** [P2][依赖] `golang.org/x/sys v0.49.0 → v0.51.0`。
- [ ] **DEP-006** [P2][依赖] `github.com/andybalholm/brotli v1.2.7 → v1.3.0`（若 STA-011 决定移除则无需升级）。
- [ ] **DEP-007** [P3][依赖] `charmbracelet/huh`、`charmbracelet/x/term`、`spf13/pflag`、`go.yaml.in/yaml/v3` 小版本落后 — `go.mod`。
- [ ] **DEP-008** [P2][依赖] 同时依赖 `zerolog` 与 `zap` 两套日志库 — `go.mod` — 确认 zap 只是 certmagic 传递依赖，业务代码只用一套。
- [ ] **DEP-009** [P2][依赖] `govulncheck` 报告另有 5 个依赖漏洞（当前不可达） — `go list -m all` — 跟踪并在可行时升级，避免将来变为可达。
- [ ] **DEP-010** [P2][依赖] 前端依赖未做 `npm audit` 门禁 — `desktop/frontend/package.json` — CI 中加入。
- [ ] **DEP-011** [P3][依赖] 建立 Dependabot/Renovate — 仓库根 — 定期自动升级 PR。

---

## 12. 测试、可维护性、功能、文档

### 12.1 测试缺口

- [ ] **QA-001** [P1][测试] 关键协议解析缺 fuzz 测试 — `runtime/request`（`ParseHeader`、`ReadChunked`、`NormalizePath`）、`infra/jsonc` — 增加 `go test -fuzz` 目标，并把语料加入 `testdata/fuzz`。
- [ ] **QA-002** [P1][测试] 缺请求走私差分测试 — S-01 — 用多种 CL/TE 组合对比 fast-https 与上游的边界解析。
- [ ] **QA-003** [P2][测试] 缺性能基准基线（M0） — `performance-slimming-plan.md` 第 6 节 — 建立 Header 解析、静态、代理、gzip 的 benchmark 与 `wrk` 基线。
- [ ] **QA-004** [P2][测试] 全量 `-race` 从未跑过（V2） — `cli-monitor-followup.md:34` — 纳入 CI。
- [ ] **QA-005** [P2][测试] `tests/single/httpclient/main.go:29` 硬编码 `InsecureSkipVerify` — G402 — 仅限测试工具，加注释与 `#nosec`。
- [ ] **QA-006** [P2][测试] E2E 使用已弃用 `http2.Transport` — `tests/client_test/h2_e2e_test.go:66-67`、`tests/client_test/h2_toggle_e2e_test.go:94-95` — 改用 `http.Transport{Protocols}`。
- [ ] **QA-007** [P3][测试] `tests/client_test/apply_e2e_test.go:151` 多余 `fmt.Sprintf`；`modules/proxy/proxy_compress_e2e_test.go:65` 赋值未用 — staticcheck。
- [ ] **QA-008** [P2][测试] 低覆盖率包：`cmd/internal/inspectcmd` 0%、`config/internal/schema` 0%、`config/internal/source` 0%、`infra/timeutil` 0%、`cmd/internal/cli` 5.2%、`servicecmd` 9.3%、`procctl` 11.1%、`runtime/dynlog` 13.7%、`config` 15.4%、`infra/logging` 22.1%、`cmd` 29.3%、`config/internal/acme` 30.9%、`runtime/response` 31.2%、`config/internal/paths` 35.7% — 每包至少补齐主路径与错误路径。
- [ ] **QA-009** [P2][测试] E2E 用固定 `time.Sleep(300ms)` 等待异步写盘 — `tests/client_test/cache_zone_e2e_test.go:41,55` — 易抖动 — 轮询条件等待。

### 12.2 可维护性

- [ ] **MNT-001** [P2][可维护性] 22 个函数超过 80 行（详见第 0 节扫描），前 5：`getResBytes` 268、`txn.Apply` 190、`parseRequest` 163、`logquery.Run` 144、`docgen.Render` 142 — 设定 `funlen`/`gocyclo` lint 阈值，新代码禁止超限，存量逐步拆分。
- [ ] **MNT-002** [P2][可维护性] 60 处未处理错误（G104），集中在 `modules/static`、`modules/proxy`、`modules/proxy_tcp` — 见 PRX-005/006/007/025、STA-008 — 统一错误处理约定写入 `docs/develop/2-code-standards.md`。
- [ ] **MNT-003** [P2][可维护性] 72 处 G304（变量路径读文件）未区分可信/不可信来源 — 全仓 — 对可信来源加 `#nosec G304 -- 原因`，不可信来源走 `pathguard`/`os.Root`。
- [ ] **MNT-004** [P2][安全] 文件/目录权限无统一常量 — 全仓 34 处 G301/G302/G306 — 在 `infra/files` 定义 `PermSecret=0600`、`PermConfig=0640`、`PermDirPrivate=0700`、`PermDirShared=0750` 并全仓替换。
- [ ] **MNT-005** [P2][可维护性] 多处“固定 `.tmp` 后缀”临时文件实现 — `modules/site/site.go:99,165`、`monitor/events.go:104-121`、`management/state/atomic.go` — 全部收敛到 `infra/files.WriteAtomic`。
- [ ] **MNT-006** [P2][可维护性] performance-slimming-plan 第 5 节结构收敛未完成：websocket→proxy 共享拨号、request→listener 最小接口、static/proxy→appfirewall 改钩子注入 — 按需推进并扩展 `tests/arch` 守卫。
- [ ] **MNT-007** [P3][可维护性] `tools/docgen.Render` 142 行 — `tools/docgen/main.go:59`。
- [ ] **MNT-008** [P3][规范] 生成器写文件权限 0644/目录 0755 — `tools/manpage/main.go:53,57`、`tools/docgen/main.go:46` — 生成物无敏感性，可加 `#nosec` 免除噪声。

### 12.3 必须实现 / 补齐的功能

- [ ] **FEAT-001** [P1][功能缺失] 多上游 + 拨号失败切换（R8） — `docs/develop/plans/upstream-failover-plan.md` — 按该计划实施；先做“拨号失败试下一个”，再做被动健康检查与权重。
- [ ] **FEAT-002** [P1][功能缺失] 可配置的代理超时：`proxy_connect_timeout`/`proxy_read_timeout`/`proxy_send_timeout` — `docs/nginx-core-gap.md` 第 3 节（当前读写固定 20 秒） — 按 location 配置（三端同步）。
- [ ] **FEAT-003** [P1][功能缺失] 真实客户端 IP（`real_ip`） — 同 SAFE-006。
- [ ] **FEAT-004** [P1][功能缺失] TLS 协议/套件/HSTS/OCSP — 同 CFG-015、CFG-016。
- [ ] **FEAT-005** [P1][功能缺失] 内置日志轮转 + reopen — 同 INF-020、CLI-039。
- [ ] **FEAT-006** [P2][功能缺失] 运行计数对外接口（连接数、状态码分布、上游耗时），可选 Prometheus `/metrics` — `docs/nginx-core-gap.md` “运行计数”行 — 当前只在进程内 `Snapshot`；至少在 `/runtime` 暴露，并评估 Prometheus 文本格式。
- [ ] **FEAT-007** [P2][功能缺失] `proxy_cache_lock`、purge、stale — 同 CACHE-009/010/011。
- [ ] **FEAT-008** [P2][功能缺失] 静态 ETag/If-Range/多段 Range/gzip_static — 同 STA-001~003、STA-010。
- [ ] **FEAT-009** [P2][功能缺失] 可配置重定向状态码 — 同 STA-013。
- [ ] **FEAT-010** [P2][功能缺失] 可配置优雅停机时间 — 同 RT-067。
- [ ] **FEAT-011** [P2][功能缺失] `cert renew` — 同 CLI-036。
- [ ] **FEAT-012** [P2][功能缺失] 环境变量插值与 include glob — 同 CFG-070、CFG-030。
- [ ] **FEAT-013** [P2][功能缺失] ACME `dns-01` 与通配符证书 — 同 SAFE-013。
- [ ] **FEAT-014** [P2][功能缺失] 访问日志可选 JSON 格式与采样 — `runtime/dynlog` — 便于对接 ELK/Loki。
- [ ] **FEAT-015** [P2][功能缺失] 请求 ID（`X-Request-ID` 生成与透传） — `runtime/events`、`modules/proxy` — 便于跨层排障。
- [ ] **FEAT-016** [P2][功能缺失] 安全响应头预设（`X-Content-Type-Options`、`X-Frame-Options`、`Referrer-Policy`） — `config/internal/schema` — 站点级开关。
- [ ] **FEAT-017** [P2][功能缺失] 按 location 的 IP allow/deny — `modules/safe` — 目前只有全局黑名单。
- [ ] **FEAT-018** [P3][功能缺失] HTTP/3（QUIC） — `docs/nginx-core-gap.md` — 暂缓，保持登记。
- [ ] **FEAT-019** [P3][功能缺失] 二进制热升级 — 同上 — 暂缓，保持登记。
- [ ] **FEAT-020** [P3][功能缺失] 配置自动重载（R7，已决定不做） — `config-autoreload-plan.md` — 保持“不支持”的明确文档边界。
- [ ] **FEAT-021** [P2][功能缺失] AI agent 控制面插件化（`modules/safe/control.go` 的工具包装、deepseek harness/workbuddy 接入） — `AGENT.md` 硬规则 5、`docs/fast-https AI agent功能设计与开发规范.md` — 按设计文档推进；**禁止删除或精简控制面代码**。

### 12.4 文档

- [ ] **DOC-001** [P1][文档] `security-and-bugfix-plan.md` 状态与代码不符 — 其中 S-18/S-19/S-23 等已修复仍标“待实施” — 按第 13 节复核结果逐项更新状态。
- [ ] **DOC-002** [P2][文档] `product-design-latest.md` 第 5 节与 `nginx-core-gap.md` 对 brotli 描述不一致 — 以代码为准统一。
- [ ] **DOC-003** [P1][文档] `AGENT.md` 硬规则 2 的路径与命令失效 — `AGENT.md:28,31` — `base_dir*.go` 实际在 `config/internal/model/`；要求执行的 `go test -tags=rpm -run TestPackageLayoutPaths ./config/` 在 `./config` 包里**匹配不到任何测试**（该测试位于 `config/internal/model/paths_layout_rpm_test.go:9`），守卫静默“通过” — 修正为 `go test -tags=rpm -run TestPackageLayoutPaths ./config/internal/model/`，并同步 `docs/develop/` 中相同命令。
- [ ] **DOC-007** [P1][测试] 归档布局的逐字锁定测试不存在 — `AGENT.md:31` 声称 `config/paths_layout_test.go` 锁住归档布局，仓库中只有 rpm 版本 `config/internal/model/paths_layout_rpm_test.go` — 补一个 `!rpm` 布局的逐字断言测试，否则归档/Docker/Windows 路径变更无守卫。
- [ ] **DOC-004** [P2][文档] `performance-slimming-plan.md` 中多项（如 `LisType`、`InsecureSkipVerify`）已修复未回写 — 回写状态。
- [ ] **DOC-005** [P2][文档] 开发文档未说明 Linux 上测试需要 80 端口空闲（BASE-004 修复前） — `docs/develop/1-testing.md`。
- [ ] **DOC-006** [P3][文档] 本文档每完成一批需同步 `docs/develop/README.md` 计划索引。

---

## 13. 既有安全计划（S-01 ~ S-30）状态复核

仅列出本次可直接在代码中确认状态的条目；其余标“待复核”，实施前需逐项对照。

| 编号 | 本次复核结论 | 依据 |
| --- | --- | --- |
| S-05（TCP 分支 LisType） | **已修复** | `cmd/internal/servicecmd/handlers.go:97` 已同时判断 `2` 与 `PROXY_TCP` |
| S-09（上游 `InsecureSkipVerify` 硬编码） | **已修复** | 提交 `ce14248`；`modules/proxy/tls.go:54-58` 默认校验，支持自定义 CA |
| S-12（`everyFromRate`） | 已改为 `rate.Limit`，**待复核**边界（>1000 rps、Location 限流 `size=0`） | `modules/safe/limit.go:51-60` |
| S-15（私钥/配置权限） | **部分存在**：`txn/files.go:97` 仍写 0644；日志文件已由 0666 改为 0644（仍偏宽） | `management/txn/files.go:97`、`infra/logging/logger.go:205` |
| S-17（listen 失败 Fatal） | **仍存在** | `runtime/listener/listener.go:126,519,543`（见 RT-060） |
| S-18（变量二次展开） | **已修复** | `core/commands.go:30` 起改为按长度排序的单遍 `strings.Replacer` |
| S-19（operation ID 穿越） | **已修复** | `management/operation/operation.go` `isValidOperationID` 字符白名单 |
| S-23（`signal.Notify` 订阅全部信号） | **已修复** | `runtime/server/server.go:73` 只订阅 TERM/QUIT/INT |
| S-26（缓存原地覆写竞态） | **疑似仍存在** | BASE-003 E2E 失败表现与之吻合 |
| 其余 S-01~S-04、S-06~S-08、S-10、S-11、S-13、S-14、S-16、S-20~S-22、S-24、S-25、S-27~S-30 | **待复核** | 实施前按原计划“位置”列逐项核对 |

---

## 14. 分期里程碑

| 里程碑 | 范围 | 验收 |
| --- | --- | --- |
| **M0 止血** | 第 1 节 BASE 全部、DEP-001、RT-001、PRX-001、RT-060、CACHE-001 | Linux/Windows 上 `go test ./...` 全绿；`govulncheck` 无可达漏洞 |
| **M1 安全加固** | 所有 P0/P1 安全项（权限统一 MNT-004、systemd/容器 BLD-030~036、DSK-001、MGT-001、MGT-011、CFG-015）+ 第 13 节“待复核”项清点 | gosec G301/G302/G306 清零或全部有 `#nosec` 理由；安全计划状态更新 |
| **M2 可靠性** | 日志（INF-020~022）、监听/reload、进程控制（CLI-001/002）、Monitor P1、缓存一致性 | `go test -race ./...` 全绿；新增故障注入测试 |
| **M3 CI 与质量门禁** | BLD-001~008、QA-001~004、QA-008、DSK-070/071 | CI 矩阵 + lint + race + vuln + 覆盖率上报 |
| **M4 功能补齐** | FEAT-001~017，每项遵守 AGENT.md 硬规则 6（CLI + 桌面 + 文档） | 功能文档、man、usage.html 已重新生成；桌面端有对应入口与测试 |
| **M5 性能** | 第 3~6 节所有性能项 + performance-slimming-plan P1~P5 | 基准对比 QPS/P99/allocs 有改善，无行为回归 |
| **M6 可维护性** | MNT 全部、超长函数拆分、死代码清理、文档 DOC 全部 | staticcheck 零告警；funlen 门禁开启 |

## 15. 实施约束（摘自 AGENT.md，必须遵守）

1. 打包相关文件保持 LF；新增 testdata 注意行尾（BASE-001 的教训）。
2. 改路径必须同时改 `!rpm` 与 `rpm` 两种布局并跑 `go test -tags=rpm -run TestPackageLayoutPaths ./config/internal/model/`（注意不是 `./config/`，见 DOC-003）。
3. 改命令树或 `docs/usage.md` 后重新生成 man 页与 `docs/usage.html`。
4. 不删除 `modules/safe/control.go` 控制面协议及其配套代码。
5. 新配置项、新命令必须同时落到 CLI、桌面端与文档。
6. 不留转发壳与兼容层；改名直接改全部调用点。
7. 每批次提交前：`go build ./... && go vet ./...`、`go vet -tags=rpm ./...`、`go test -race ./...`；涉及桌面端再跑 `cd desktop && go test ./internal/...`、`npm run typecheck`、`npm run i18n:check`。
