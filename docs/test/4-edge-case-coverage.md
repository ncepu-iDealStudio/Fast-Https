# 4. 缺陷反馈核验

这份文档记录的是**问题反馈的核对结果**：收到「某某场景会出问题」的反馈后，
逐条确认本项目是否存在同样缺陷、证据是什么、有没有修。

它不是功能计划（那在 [edge-case-hardening-plan.md](../develop/plans/edge-case-hardening-plan.md)），
也不是覆盖率报告（那在 [0-coverage-assessment.md](0-coverage-assessment.md)）。

## 4.1 状态取值

| 标记 | 含义 |
| --- | --- |
| ✅ 无此问题 | 已用自动化用例验证，当前实现不受影响 |
| 🔧 已修复 | 曾经存在，已改代码，用例锁定为回归 |
| ⚠️ 存在待修 | 复现了，尚未改代码，用例先标注跳过并记原因 |
| ❓ 未验证 | 需要特定环境（Windows / 多域名证书 / 高并发），待补 |

## 4.2 核验表

| 编号 | 问题现象 | 本项目状态 | 证据 | 处理 |
| --- | --- | --- | --- | --- |
| B-01 | 请求路径用 `../` 跳出文档根，读到任意文件 | ✅ 无此问题 | `TestStaticPathInRoot`、`TestGetResBytesRejectsTraversal` | 已有防护，无需改 |
| B-02 | 用 `%2e%2e`、`..%2f` 等编码绕过上一条的检查 | ✅ 无此问题 | `TestStaticPathTraversalVectors`（本轮新增） | 解码发生在静态层之前，编码形式到该层已是普通字符 |
| B-03 | 用 `%5c`（编码反斜杠）在 Windows 上再绕过一次 | ✅ 无此问题 | 同上 | 编码形式落到普通文件名分支；裸 `\..\..\` 被 `Clean` 当分隔符拒绝 |
| B-04 | 四点是合法文件名，被误判成 `..` | ✅ 无此问题 | 同上（`/....//etc/passwd`） | 按普通名处理，不误拒 |
| B-05 | 尾点 / 尾空格被 Windows 静默截断，读到别的文件 | 🔧 已修复 | `TestNormalizePathWindowsReservedNames`（本轮新增，仅 Windows 生效） | `windowsPathSafe` 按段拒绝尾点 / 尾空格与保留设备名（`CON`/`NUL`/`COM1` 等，含带扩展名形式）；非 Windows 平台不受影响。详见 R-02 |
| B-06 | 绝对盘符路径（`/C:/Windows/win.ini`）跳出根目录 | ✅ 无此问题 | 同上 | `Clean` 后仍在 root 内，最终 404 |
| B-07 | 重复斜杠（`//etc/passwd`）被当成绝对路径 | ✅ 无此问题 | 同上 | 归一化后仍在 root 内 |
| B-08 | 文档根内的符号链接指向外部，被当普通文件读出 | 🔧 已修复 | `TestSymlinkRejectedOutsideRoot`、`TestSymlinkAllowsRegularFileInsideRoot`（本轮新增） | 新增 `location.symlink_policy`：默认 `check-at-load`（启动期扫描 root，含外链则拒绝加载），`reject` 在请求期 `EvalSymlinks` 比对根目录。详见 R-01 |
| B-09 | 未配置证书的域名发起 TLS 握手，进程崩溃 | ✅ 无此问题 | `TestCertSetUnknownSNIFallsBack`、`TestCertSetEmptyReturnsError` | 未知 SNI 与空 SNI 都回落到第一张证书；证书列表为空时返回错误而非 panic |
| B-10 | 通配符证书 `*.example.com` 匹配了 `a.b.example.com` | ✅ 无此问题 | `TestCertSetWildcardMatchesOneLabelOnly` | 走标准库 `VerifyHostname`，通配符只跨一层 |
| B-10b | 大小写或结尾的点导致选不到证书 | ✅ 无此问题 | `TestCertSetNormalizesCaseAndTrailingDot` | `EXACT.EXAMPLE`、`exact.example.` 均命中同一张 |
| B-11 | 客户端伪造 `X-Forwarded-For`，上游看到假链路 | 🔧 已修复 | `TestForwardedForReplacesForgedChain`、`TestForwardedForAppendsFromTrustedProxy`、`TestForwardedForStopsAtMaxHops`（本轮新增） | 默认用真实远端地址覆盖客户端自带 XFF；仅 `trusted_proxies` 前缀的请求才保留 / 追加其 XFF；`max_hops` 超限截断并记日志。详见 R-05 |
| B-12 | hop-by-hop 头（`Connection`、`TE`、`Proxy-Authorization`）被原样转发给上游 | 🔧 已修复 | `TestStripHopByHopHeaders`、`TestStripHopByHopKeepsWebSocketUpgrade`（本轮新增） | 转发前剥离 hop-by-hop 头与 `Connection` 点名的扩展头；`Expect` 头在本层消费后不再透传（避免上游重复 100）；WebSocket 只保留受控的 Upgrade 握手。详见 R-06 |
| B-13 | `Accept-Encoding: gzip;q=0` 仍被压缩 | ✅ 无此问题 | `TestEncodingWantedVectors`（21 条向量）、`TestStaticQZeroIsNotCompressed` | `request.QValue` 解析 q 值，q=0 判为拒绝；端到端确认响应不带 `Content-Encoding` |
| B-14 | 上游已带 `Content-Encoding` 时被二次压缩 | ✅ 不适用 | — | 压缩只发生在「读静态文件」这一步，不存在响应中间件链路，没有二次压缩的入口 |
| B-15 | keep-alive 复用连接时，请求间状态泄漏 | ✅ 无此问题 | `TestKeepAliveRequestIsFullyReset`、`TestFlushClearsAuxiliaryFields` | `Request.Flush` 清 Header/Query/Body；本轮补齐 `Encoding` / `HeaderLen` / `BodyLen` 三个此前未清的辅助字段 |
| B-16 | reload 失败后旧配置失效，服务处于半死状态 | ✅ 无此问题 | `TestReloadInvalidKeepsPreviousConfig`、`TestReloadMissingFileKeepsPreviousConfig`；`management/txn` 的 `TestApplyValidationFails`、`TestApplyReloadFailsRollsBack`、`TestApplyCrashBetweenPhases` | `ReloadFile` 先校验再解析最后 `Store`，任一步失败都不触碰 `Current()` |
| B-17 | `Accept-Encoding: *` 不生效，客户端声明接受任意编码却拿到未压缩响应 | 🔧 已修复 | `TestEncodingWantedVectors`（3 条通配符向量） | 原先只做显式 token 匹配；本轮 `encodingWanted` 增加回落：未显式声明的编码按 `*` 的 q 值决定，显式 `q=0` 仍优先于 `*` |

## 4.3 本轮新增的用例

### 4.3.1 SNI 与通配符（B-09、B-10）

`runtime/listener/certs_edge_test.go`，四组用例，全部直接驱动 `certSet.get`：

| 用例 | 断言 |
| --- | --- |
| `TestCertSetUnknownSNIFallsBack` | 未知 SNI、空 SNI 都回落第一张证书，不报错 |
| `TestCertSetEmptyReturnsError` | 空列表与 nil 接收者都只返回错误，不 panic |
| `TestCertSetWildcardMatchesOneLabelOnly` | `a.example.com` 命中通配符；`a.b.example.com` **不**命中，回落第一张 |
| `TestCertSetNormalizesCaseAndTrailingDot` | `EXACT.EXAMPLE`、`Exact.Example.` 与 `exact.example` 命中同一张 |

断言看的是选中证书的 CN，不是「有没有返回证书」——因为跨层匹配会回落到
第一张，只看「有返回」会把错误行为当成通过。

### 4.3.2 代理头处理（B-11、B-12）

`modules/proxy/forwarded_headers_test.go`，起一个回环上游，把收到的请求头
回显出来：

| 用例 | 结论 |
| --- | --- |
| `TestProxyForwardsHopByHopHeadersVerbatim` | `Connection`、`X-Hop`、`Proxy-Authorization`、`TE` **全部原样到达上游** |
| `TestProxyDoesNotAddXForwardedFor` | 客户端自带的 XFF 原样透传，代理不追加真实来源 |

这两个是「锁定现状」的用例，不是期望行为。R-06 实现后第一个要改成反向
断言；R-05 实现后第二个要改成断言「追加了真实地址」。

### 4.3.3 静态路径（B-01 ~ B-07）

`modules/static/testdata/traversal-vectors.jsonl` —— 11 条向量：

```jsonl
{"path":"/../etc/passwd","want":"reject","note":"裸 .. 逃逸"}
{"path":"/a/..%2f..%2fetc%2fpasswd","want":"name","note":"百分号编码的斜杠"}
{"path":"/a\\..\\..\\etc\\passwd","want":"reject","note":"裸反斜杠"}
{"path":"/file.","want":"name","note":"Windows 会截断尾点"}
...
```

`reject` 与 `name` 两种期望分开断言：安全性等价（都读不到 root 外），但对应
代码路径不同，回归时能立刻分辨是「校验生效」还是「解码行为变了」。

`modules/static/edge_cases_test.go` —— 遍历上面这张表；另有
`TestStaticSymlinkEscape` 覆盖 B-08（Windows 无符号链接权限时 Skip）。

## 4.4 本轮结论

```
PASS: TestStaticPathTraversalVectors      (11 个子用例)
SKIP: TestStaticSymlinkEscape             (Windows 无符号链接权限)
PASS: TestCertSetUnknownSNIFallsBack
PASS: TestCertSetEmptyReturnsError
PASS: TestCertSetWildcardMatchesOneLabelOnly
PASS: TestCertSetNormalizesCaseAndTrailingDot
PASS: TestProxyForwardsHopByHopHeadersVerbatim   (锁定现状：未剥离)
PASS: TestProxyDoesNotAddXForwardedFor           (锁定现状：未追加)
PASS: TestEncodingWantedVectors                  (21 条协商向量)
PASS: TestStaticQZeroIsNotCompressed
PASS: TestStaticQZeroFallsBackToOtherEncoding
PASS: TestKeepAliveRequestIsFullyReset
PASS: TestFlushClearsAuxiliaryFields
PASS: TestReloadInvalidKeepsPreviousConfig
PASS: TestReloadMissingFileKeepsPreviousConfig
```

核验结果：**18 条反馈里，13 条确认无此问题，5 条已修复，0 条待修，0 条未验证**。

第一轮修掉的两处：

| 问题 | 改动 |
| --- | --- |
| `Accept-Encoding: *` 不生效（B-17） | `runtime/request` 拆出 `QValue`（返回 q 值与是否出现），`encodingWanted` 在显式未命中时回落到 `*`；显式 `q=0` 仍优先于 `*` |
| `Request.Flush` 漏清三个辅助字段（B-15 的一部分） | 补 `Encoding` / `HeaderLen` / `BodyLen`。三者当前没有读取方，但属于「随请求变化」的状态，留着等于给将来埋跨请求残留的坑 |

第二轮（落地 [edge-case-hardening-plan.md](../develop/plans/edge-case-hardening-plan.md) 的 R-01 ~ R-13）修掉的四处，均已由新增单测锁定为回归：

| 问题 | 对应需求 | 改动与用例 |
| --- | --- | --- |
| Windows 尾点 / 尾空格 / 保留名读到别的文件（B-05） | R-02 | `runtime/request/normalize.go` 的 `windowsPathSafe` 按段拒绝；`TestNormalizePathWindowsReservedNames` 仅在 Windows 运行 |
| 文档根内符号链接逃逸（B-08） | R-01 | 新增 `location.symlink_policy`，默认 `check-at-load`；`TestSymlinkRejectedOutsideRoot` / `TestSymlinkAllowsRegularFileInsideRoot` |
| 伪造 XFF 上游看到假链路（B-11） | R-05 | 默认用真实远端覆盖伪造 XFF，`trusted_proxies` / `max_hops` 可控；`TestForwardedForReplacesForgedChain` 等三条 |
| hop-by-hop 头原样转发（B-12） | R-06 | 转发前剥离，`Expect` 本层消费不再透传，WebSocket 保留受控 Upgrade；`TestStripHopByHopHeaders` / `TestStripHopByHopKeepsWebSocketUpgrade` |

此外 R-03 / R-04（默认证书与按能力选证书）、R-07（压缩阈值/跳过列表与 Content-Length 修正）、R-08/R-11/R-13（431 / 413 / 100-continue 边界）、R-09（reload 串行化）、R-10（拒绝日志字段）、R-12（无 body 上游连接复用）均有对应单测覆盖，复跑命令见 [计划文档的验收段](../develop/plans/edge-case-hardening-plan.md) 与下文 4.5。


- **URL 解码发生在静态层之前**：`%2e%2e` 到这一层已是普通字符，因此既不会
  被 `..` 检查拒绝，也读不到越界文件。这条链路是安全的，但依赖「上层先解码」
  这个前提——若将来在解析层改成延迟解码，需要重跑这组向量。
- **反斜杠**在 Windows 上被 `filepath.Clean` 当作分隔符，裸 `\..\..\` 会被
  正确拒绝；编码形式 `%5c` 不会，落到普通文件名分支。
- **B-05 / B-08 已在第二轮修复**：B-05 由 `windowsPathSafe` 在 Windows 上显式拒绝
  尾点尾空格与保留名；B-08 由 `symlink_policy`（默认 `check-at-load`）在配置期
  拦截、`reject` 在请求期 `EvalSymlinks` 兜底。两条均已加回归用例。

## 4.5 复跑方式

```bash
# 静态路径（第一轮向量 + 第二轮符号链接 / 压缩）
go test ./modules/static/ -run 'TestStaticPathTraversalVectors|TestStaticSymlinkEscape|TestSymlink|TestStaticCompressedContentLengthMatchesBody|TestStaticSkipsPrecompressedTypes|TestStaticRespectsCompressMinLength' -v
# Windows 路径语义（仅 Windows 生效，其他平台 Skip）
go test ./runtime/request/ -run TestNormalizePathWindowsReservedNames -v
# SNI / 通配符 / 默认证书
go test ./runtime/listener/ -run 'TestCertSet|TestReloadCerts' -v
# 代理头（hop-by-hop 剥离、XFF 策略、无 body 复用）
go test ./modules/proxy/ -run 'TestStripHopByHop|TestForwardedFor|TestBodylessResponse' -v
# 内容编码协商
go test ./modules/static/ -run 'TestEncodingWantedVectors|TestStaticQZero' -v
# keep-alive 状态隔离
go test ./runtime/request/ -run 'TestKeepAliveRequestIsFullyReset|TestFlushClearsAuxiliaryFields' -v
# reload 原子性
go test ./config/ -run 'TestReloadInvalidKeepsPreviousConfig|TestReloadMissingFileKeepsPreviousConfig' -v
# 全量（含 -race 需 gcc；Windows 上若无 gcc 可跳过 -race）
go test ./... -count=1
```

B-05、B-08 需要在 Windows / Linux 各跑一次，结果才有意义（`EvalSymlinks`
与文件名截断都是平台相关行为）。

## 4.6 后续核验

当前收集到的反馈已全部核验完毕，没有 ❓ 项，也没有 ⚠️ 待修项——B-05、B-08、
B-11、B-12 已在第二轮（R-01 ~ R-13）修复并加了回归用例。

后续再收到新的问题反馈，按同样节奏处理：

1. 先在对应包的 `testdata/` 写用例表（一行一条「输入 → 期望」）
2. 跑出结论，在本表里按 ✅ / 🔧 / ⚠️ / ❓ 归档
3. 需要改代码的单独提交，用例作为回归；只锁定现状的，在用例注释里写明为什么可以接受
