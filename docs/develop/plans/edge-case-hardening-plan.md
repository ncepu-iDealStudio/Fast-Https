# Fast-Https 边界加固功能需求

状态：🛠 **代码完成，单测 / 回归通过，待用户实测 E2E**（2026-12-25）。本文只写
**要开发什么能力**；对应的缺陷核验记录（本项目目前有没有这些问题、修没修）在
[4-edge-case-coverage.md](../../test/4-edge-case-coverage.md)。

已完成的自检（在开发机上跑通，不是最终验收）：

- `go build ./...`、`go vet ./...`、`go vet -tags=rpm ./...` 全绿
- `go test -short ./...` 中本次改动涉及的包（`config`、`modules/proxy`、
  `modules/static`、`runtime/events`、`runtime/listener`、`runtime/server`、
  `runtime/request`、`runtime/response`、`tests/perf`、`tools/...`）全部通过
- 逐条核对本文各 R 的**验收条款**后，仍有 4 处用例缺口未闭合（代码已就位，
  缺的是验收要求的用例）：
  - R-03：`tls.default_certificate` 生效路径无测试，`loadDefaultCertificate`
    无测试引用
  - R-04：同名多证书按客户端能力选择无测试，无 `SupportsCertificate` /
    `SignatureSchemes` 相关用例
  - R-08：`resetEventState` 无独立单测，仅由 `runtime/events` 的端到端
    keep-alive 用例间接覆盖
  - R-09：并发 reload 无专用用例，验收要求的"`-race` 下并发触发 10 次
    reload"尚未编写
- `docs/usage.md` 尚未记录本次新增的 6 个配置项（本文 R-03 / R-04 / R-11
  的验收均要求写入）

上述缺口的完整清单见 [6-hardening-impact.md](../6-hardening-impact.md) 第 5 节。
- 两个**与本次无关、在干净 HEAD 上同样失败**的既有用例，未在本计划内处理：
  - `fast-https/cmd` 的 `TestSiteAddDuplicateCLI`（重复站点退出码，CLI 层）
  - `fast-https/tests/arch` 的 `TestNoExecInProduction`（`cmd/` 下 `os/exec`
    白名单只放行了 `daemon_unix.go`，未覆盖 `txn.go` / `daemon_windows.go`）
- `docs/usage.html` 相对 `docs/usage.md` 的既有漂移（来自早前
  `feat(cli): 归档布局支持从任意目录执行`）已用 `go run ./tools/docgen` 重新生成

> ⚠️ **行为变更提醒**：`symlink_policy` 默认 `check-at-load`，若现有站点根目录
> 内含符号链接，配置加载会被拒绝；`compress.skip_types` 默认跳过
> 图片 / 压缩包 / 字体 / 视频等类型，未显式配置时这些类型不再被压缩。

实现落点（验收命令随本次交付一并给出，尚未实测填表）：

- R-01 `location.symlink_policy`：`allow` / `reject` / `check-at-load`，默认
  `check-at-load`（配置校验阶段扫描站点根）；`reject` 在请求期用
  `EvalSymlinks` 比对根目录。
- R-02 Windows 路径语义在 `runtime/request/normalize.go` 按段校验，只在
  `GOOS=windows` 生效。
- R-03 顶层 `tls.default_certificate` / `tls.default_certificate_key`；未配置时
  仍回落第一张证书，并记 `unknown_sni` 日志。
- R-04 同名多证书用 `ClientHelloInfo.SupportsCertificate` 按客户端能力选择。
- R-05 `location.forwarded_for.{max_hops,trusted_proxies}` 与
  `location.preserve_host`；默认不信任客户端自带 XFF。
- R-06 转发前剥离 hop-by-hop 头与 `Connection` 点名头，WebSocket 只保留受控
  Upgrade 握手。
- R-07 `location.compress.{min_length,skip_types}`；修正压缩后
  `Content-Length` 仍写原始大小的缺陷。
- R-08/R-13 声明长度超限先回 413 且不发 `100 Continue`；未超限才回 100。
- R-09 `Server.Reload` 增加独立 `reloadMu`，串行化整次 reload。
- R-10 拒绝日志统一写 `reject_reason` / `reason` / `rule` / `remote_ip`。
- R-11 请求头超限返回 431，畸形请求仍返回 400。
- R-12 204/304/HEAD 识别为无 body 并允许复用上游连接；HTTP/1.1 未写
  `Connection` 不再默认关闭。1xx 仍按中间响应处理（后面还有最终响应），
  不在此列。

尚未覆盖（不计入本计划完成条件，另行跟踪）：

- R-09 只做了 reload 串行化与快照原子替换，**没有**做「一个在途请求全程
  固定在同一配置版本」的版本钉住；当前语义是每次读取看到最新完整快照。
- R-09 中「reload 新增端口被占用时保留旧监听并回滚」属于
  [cli-monitor-followup.md](cli-monitor-followup.md) 的 F6，不在本计划内。
- R-10 的拒绝日志同时写 `reject_reason` 与既有 `reason` 字段，
  `logs query --reason` 可直接过滤；未新增专用 `--reject-reason` 参数。

## 需求来源

同类 HTTP 服务器在公开反馈里反复提到的场景，整理成对本项目的功能需求。
不引用具体条目，只保留「要什么能力」这一层。

## R-01 静态根的符号链接策略可配置

**现状**：`staticPathInRoot` 用字符串前缀判断，root 内的符号链接一律放行。

**需求**：提供显式策略，让部署方选择——

```json
{"static_root": "./httpdoc", "symlink_policy": "reject" | "allow" | "check-at-load"}
```

| 取值 | 行为 |
| --- | --- |
| `reject` | 请求路径命中符号链接即 404（运行时 `EvalSymlinks` 后比对） |
| `allow` | 保持现状，不做额外检查 |
| `check-at-load` | 启动时校验 root 下无符号链接，有则拒绝加载配置 |

**默认值**：`check-at-load`。理由：运行时零开销，配置者必须显式清理，
与「默认安全但不牺牲性能」的目标一致。

**验收**：三种取值各一个用例；`reject` 在 Linux/macOS 实跑（Windows 上
创建链接需权限，Skip）。

## R-02 Windows 保留名与尾点尾空格的显式拒绝

**现状**：`/file.`、`/file ` 落到普通文件名分支，行为取决于目标文件是否存在。

**需求**：在路径规范化阶段显式处理 Windows 语义——

- 尾点、尾空格：拒绝（400）或规范化后重新查一次
- 保留设备名：`CON`、`PRN`、`AUX`、`NUL`、`COM1`–`COM9`、`LPT1`–`LPT9`
  （含带扩展名的形式，如 `CON.txt`）一律拒绝
- 仅在 `GOOS == "windows"` 时生效，其他平台不受影响

**验收**：`traversal-vectors.jsonl` 增加保留名与尾点向量，Windows 实跑。

## R-03 未知域名的 TLS 兜底策略

**现状**：**不会崩溃**已确认——未知 SNI 与空 SNI 都回落到证书列表的第一张，
证书列表为空时返回错误而非 panic（`TestCertSetUnknownSNIFallsBack`、
`TestCertSetEmptyReturnsError`）。缺的是「显式指定兜底证书」这个配置能力，
以及回落时的日志。

**需求**：

- 提供 `tls.default_certificate` 配置项：未知 SNI 时用它完成握手。
  未配置时保持现状（回落第一张证书），但**记一条可检索的日志**
- 日志字段见 R-10（`reject_reason` 取 `unknown_sni`）

**验收**：配置了默认证书时，未知 SNI 返回该证书；未配置时回落第一张且日志
可查。

## R-04 通配符证书的匹配规则

**现状**：前两条**实现已正确**（走标准库 `VerifyHostname`，已由
`TestCertSetWildcardMatchesOneLabelOnly` 与
`TestCertSetNormalizesCaseAndTrailingDot` 锁定）；缺的是文档说明，以及
「同名多证书按客户端能力选择」这条。

**需求**：

- `*.example.com` 匹配 `a.example.com`，**不**匹配 `a.b.example.com`（已实现）
- 尾点 `example.com.` 与大小写差异归一到同一张证书（已实现）
- 同名多证书（RSA + ECDSA）按客户端 `signature_algorithms` 选择（未实现）
- 把上述规则写进 `docs/usage.md` 的 TLS 章节

**验收**：多证书场景补一条用例；文档段落与实现一致。

## R-05 代理的 `X-Forwarded-For` 策略

**需求**：

- 默认**追加**客户端地址，绝不信任客户端自带的 `X-Forwarded-For`
- 提供 `proxy.forwarded_for.max_hops`：超过后停止追加并记日志
- 提供「信任代理前缀」配置（`trusted_proxies`）：只有来自这些地址的请求
  才保留其 `X-Forwarded-For`
- `Host` 头：提供 `preserve_host` 开关，默认透传

**验收**：`forwarded-chain.jsonl` 覆盖「无 XFF / 客户端伪造 / 多层代理 /
超跳数」四种输入。

## R-06 hop-by-hop 头的剥离

**需求**：转发前无条件剥掉 `Connection`、`Keep-Alive`、`Proxy-Authenticate`、
`Proxy-Authorization`、`TE`、`Trailer`、`Transfer-Encoding`、`Upgrade`，
以及 `Connection` 里点名的扩展头。

**验收**：`hop-by-hop-headers.json` 逐项核对上游收到的头。

## R-07 压缩协商的完整语义

**现状**：`modules/compress` 只是字节压缩辅助（57 行），真正的协商在
`modules/static` 的 `encodingWanted`。本轮已补齐并锁定：

- q 值：`gzip;q=0` 不压、`q>0` 即接受（`request.QValue`）
- `*` 通配符：显式未命中时回落到 `*` 的 q 值；显式 `q=0` 优先于 `*`
- 两种编码都配置时固定优先 `br`，不做加权择优

剩余未做的：`min_length` 阈值、已压缩类型跳过列表、`HEAD` 与 GET 的
`Content-Length` 一致性。

**需求**：

- 按 q 值协商：`gzip;q=0` 必须不压，`q` 相同时按服务端偏好定序（已完成）
- 响应已带 `Content-Encoding` 时跳过（不适用：压缩只发生在读静态文件时，
  没有响应中间件链路）
- `HEAD` 不产生 body，且 `Content-Length` 与 GET 一致
- Range 请求跳过压缩（压缩后 Range 语义失效）
- 已压缩类型（图片、zip、woff2、mp4）跳过，列表可配置
- 补 `Vary: Accept-Encoding`；压缩后移除或改写 `Content-Length`
- 提供最小压缩阈值（`min_length`），小响应不压

**验收**：`accept-encoding.jsonl` 覆盖上述七条，每条一个用例。

## R-08 连接与超时的边界行为

**需求**：

- `Expect: 100-continue`：先回 `100`，再读 body
- keep-alive 复用连接时，请求间不残留状态（cookie、认证、缓存键）
- header 超限 → 431；body 超限 → 413；两者都不 panic
- 提供 `max_header_bytes`、`max_body_bytes` 配置项

**验收**：`runtime/listener` 新增一组，`-race` 下跑。

## R-09 reload 的原子性与可见性

**现状**：第一项**已实现并有测试锁定**——`ReloadFile` 先校验、再解析、
最后 `Store`，任一步失败都不触碰 `Current()`；事务层另有
`TestApplyValidationFails`、`TestApplyReloadFailsRollsBack`、
`TestApplyCrashBetweenPhases` 覆盖回滚与崩溃窗口。剩余的是「在途请求怎么
处理」与「并发 reload 串行化」两项目前没有明确语义。

**需求**：

- reload 失败 → 旧配置继续生效，错误在 CLI 与桌面端可见（已完成）
- reload 期间的在途请求：处理完再切换（优雅），或立即中断并在日志标注
- 并发 reload 串行化，后到的等待或直接返回「正在重载」

**验收**：构造「新配置非法」的场景，断言旧配置仍在服务；`-race` 下并发
触发 10 次 reload，无 panic、无状态错乱。

## R-10 拒绝行为的可观测性

**需求**：被拒绝的请求（路径穿越、未知 SNI、超限、压缩跳过）留下结构化
日志字段：

| 字段 | 内容 |
| --- | --- |
| `reject_reason` | 枚举值，如 `path_traversal`、`unknown_sni`、`header_too_large` |
| `rule` | 命中的规则或配置项名 |
| `remote_ip` | 来源地址 |

**约束**：日志里不得出现完整请求路径的原始编码（可能含敏感参数），只记
归一化后的片段。

**验收**：`logquery` 能按 `reject_reason` 过滤出这些记录。

## R-11 header 超限返回 431

**现状**：header 超过 `max_header_size` 时回 **400 Bad Request**。

**需求**：改成 **431 Request Header Fields Too Large**（RFC 7231 §6.5.11）。
400 不违规（原文是 MAY），但客户端拿不到可区分的信号——是「请求语法错了、
改代码」还是「这条头太长、改配置或精简 cookie」，处理方式完全不同。

**验收**：构造超长 header，断言状态行是 431；`max_header_size` 配置项在
`docs/usage.md` 的限额表里补一行。

## R-12 空 body 上游响应的连接复用

**现状**：上游响应既没有 `Content-Length` 也没有 `Transfer-Encoding: chunked`
时，代理按「读到连接关闭」处理（`ReadKeepAlive.tryToParse` 返回 −4），
然后放弃复用这条上游连接。

**风险边界**：这是**保守但正确**的行为，不会挂死，只是浪费连接。多数合规
上游会带 `Content-Length: 0`，不受影响；只有「HTTP/1.0 风格、靠关闭连接
表示响应结束」的老服务端会命中。

**需求**：如果要对齐主流实现，可以在「响应是 1xx/204/304 或 HEAD 请求」时
直接判定 body 为空、标记连接可复用，而不必等关闭。

**验收**：构造 `HTTP/1.1 204 No Content` 且无 `Content-Length` 的上游响应，
断言连接被复用（第二次请求走同一条连接）。

## R-13 请求体限额与 100-continue 配合

**现状**：超过 `max_body_size` 时回 413（本轮已修）；但客户端如果带了
`Expect: 100-continue`，目前仍会先读完 body 再判断。

**需求**：解析出 `Content-Length` 后先与限额比对，超限就直接回 413（不发送
`100 Continue`），让客户端在上传前就知道被拒；没有 `Content-Length` 的
chunked 上传仍按累计长度在读取过程中拒绝。

**验收**：`Expect: 100-continue` + 声明长度超限时，响应里不出现 `100 Continue`，
只有 413。

## 优先级

| 需求 | 优先级 | 理由 |
| --- | --- | --- |
| R-01 符号链接策略 | P0 | 部署方可能把用户可写目录挂进 root |
| R-03 未知 SNI 兜底 | P0 | 握手崩溃会带走整个进程 |
| R-05 XFF 策略 | P1 | 影响上游看到的真实来源，安全相关 |
| R-07 压缩语义 | P1 | 现有测试最薄，回归风险高 |
| R-09 reload 原子性 | P1 | 直接影响可用性 |
| R-02 Windows 显式拒绝 | P1 | 只在 Windows 暴露，CI 覆盖不到 |
| R-06 hop-by-hop 剥离 | P1 | 协议正确性 |
| R-04 通配符规则 | P2 | 现有实现可能已正确，缺用例 |
| R-08 连接边界 | P2 | 需要压力才能暴露 |
| R-10 可观测性 | P2 | 排查效率，不影响功能 |
| R-11 header 超限返回 431 | P2 | 现行 400 合规，只是客户端拿不到可区分信号 |
| R-12 空 body 上游连接复用 | P2 | 纯性能取舍，现状保守但正确 |
| R-13 限额与 100-continue 配合 | P2 | 省一次无用的上传，非正确性问题 |

## 不做的事

- 不追求覆盖率数字。缺的是**针对性**，不是总量。
- 不为「可能永远不出现」的场景做能力（例如 HTTP/0.9 兼容开关）。
- 不在本计划里改架构（`--config` 提升为 persistent flag 之类另开议题）。

## 推进方式

每个需求按同一节奏：

1. 先在 `testdata/` 写用例表，跑出当前的失败或记录现状
2. 在 [缺陷核验表](../../test/4-edge-case-coverage.md) 里把对应行从 ❓ 改成 ✅ 或 ⚠️
3. 需要改代码的单独一个提交，用例作为回归
4. 只补用例不改代码的，标注「锁定现状」并说明为什么可以接受

## 相关文档

- 缺陷核验记录见 [4-edge-case-coverage.md](../../test/4-edge-case-coverage.md)
- 按输入域组织的用例集见 [1-boundary-cases.md](../../test/1-boundary-cases.md)
- 覆盖率评估见 [0-coverage-assessment.md](../../test/0-coverage-assessment.md)
