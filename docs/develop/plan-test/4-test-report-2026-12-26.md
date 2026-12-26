# 测试报告 2026-12-26

范围：边界加固（R-01 ~ R-13）+ v1.5.0 阶段 5（性能基线）。
执行方式：无人值守自动化执行，全程 CLI，无 GUI 交互。

被测提交：`52c2613`。基线表已同步到 [tests/perf/README.md](../../../tests/perf/README.md)。

## 一、结论摘要

| 范围 | 结论 |
| --- | --- |
| 边界加固单元测试 | **全通过**：8 个包 ok，27 个针对性用例 PASS |
| 边界加固真环境验证 | **未执行**：需起真实服务与证书，见第六节 |
| 阶段 5 压测 | **通过**：4 轮有效测量均 0 错误 |
| 阶段 5 goroutine 长稳 | **通过**：基线 10 → 结束 11，在 ±5 内 |
| 阶段 5 PGO 对照 | **完成**：结论「不采用」，收益 -0.16% ~ -1.38% |
| 阶段 5 `-race` 验证 | **未执行**：本机无 gcc |

## 二、执行环境

| 项 | 值 |
| --- | --- |
| OS | Windows 11 Home China |
| CPU | AMD Ryzen 9 7945HX，16C/32T |
| 内存 | 15.7 GB |
| Go | go1.27.5 windows/amd64 |
| CGO | `CGO_ENABLED=0`，**无 gcc** |
| 动态端口范围 | 49152 起，16384 个 |

无 gcc 直接导致 `-race` 不可用：`go: -race requires cgo`。

## 三、边界加固逐项结果

验证方式为对应单元测试用例，全部实测执行（非缓存）。

### 3.1 真实缺陷修复

- [x] R-07 压缩后 `Content-Length` 等于压缩体长度 —— `TestStaticCompressedContentLengthMatchesBody`
- [x] R-12 HTTP/1.1 无 `Connection` 时默认复用上游连接 —— `TestBodylessResponse`
- [x] R-12 204/304/HEAD 判定为无 body 并允许复用 —— `TestBodylessResponse`
- [x] R-13 声明长度超限先回 413、不发 `100 Continue` —— `TestBodyTimeoutAndTooLarge`
- [x] R-11 header 超限返回 431，畸形仍 400 —— `TestMalformedHeaderIs400`
- [x] R-09 reload 串行化 —— `TestReloadSuccessState` 等 7 项
- [x] R-08 keep-alive 请求间状态不残留 —— `TestKeepAliveTwoRequests`、`TestKeepAliveNoStaleStatus`
- [x] R-01 符号链接拒绝与放行 —— `TestSymlinkRejectedOutsideRoot`、`TestSymlinkAllowsRegularFileInsideRoot`
- [x] R-02 Windows 保留名与尾点尾空格 —— `TestNormalizePathWindowsReservedNames`（Windows 上实跑，非 SKIP）
- [x] R-05 XFF 覆盖伪造值 / 可信追加 / 超跳数截断 —— 3 条用例
- [x] R-06 hop-by-hop 剥离与 WebSocket 保留 —— `TestStripHopByHopHeaders`、`TestStripHopByHopKeepsWebSocketUpgrade`

### 3.2 新增能力

- [ ] R-03 `tls.default_certificate` 生效路径 —— **无测试**，仅「回落第一张」有覆盖
- [ ] R-04 同名多证书按客户端能力选择 —— **无测试**
- [x] R-05 `max_hops` / `trusted_proxies` / `preserve_host` 配置生效
- [x] R-07 `min_length` 与 `skip_types` 生效
- [ ] R-08 `resetEventState` 独立单测 —— **无**，仅端到端间接覆盖
- [ ] R-09 并发 reload —— **无专用用例**
- [ ] R-10 拒绝日志字段可被 `logs query` 检索 —— **无端到端用例**

### 3.3 其他相关验证

- [x] `TestStaticPathTraversalVectors`（11 条向量）
- [x] `TestStaticSkipsPrecompressedTypes`、`TestStaticRespectsCompressMinLength`
- [x] 证书 SNI：`TestCertSetUnknownSNIFallsBack`、`TestCertSetEmptyReturnsError`、通配符单层、大小写与尾点归一
- [x] `TestKeepAliveRequestIsFullyReset`、`TestFlushClearsAuxiliaryFields`
- [x] `TestCandidateUnresolvableSymlinkFailsClosed`
- [x] `TestReloadInvalidKeepsPreviousConfig`、`TestReloadMissingFileKeepsPreviousConfig`
- [x] 真实代理链路 `go test ./tests/client_test` 通过

### 3.4 包级结果

| 包 | 结果 |
| --- | --- |
| `fast-https/config` | ok |
| `fast-https/runtime/events` | ok（30.9s） |
| `fast-https/runtime/request` | ok |
| `fast-https/runtime/response` | ok |
| `fast-https/runtime/listener` | ok |
| `fast-https/runtime/server` | ok |
| `fast-https/modules/proxy` | ok |
| `fast-https/modules/static` | ok |
| `fast-https/tests/client_test` | ok |

## 四、v1.5.0 阶段 5 结果

### 4.1 被测二进制

| 项 | 值 |
| --- | --- |
| 普通构建 | 26,733,056 字节 |
| PGO 构建 | 26,830,336 字节（+0.36%） |

### 4.2 三场景压测

四轮有效测量（每轮 10s、并发 16、预热 1s）：

| 轮次 | 二进制 | static QPS | proxy QPS | mixed QPS | 错误数 |
| --- | --- | --- | --- | --- | --- |
| 1 | 普通 | 1520.55 | 19136.07 | 2925.86 | 0 |
| 2 | 普通 | 1718.46 | 20826.93 | 3196.73 | 0 |
| 3 | PGO | 1704.99 | 20745.87 | 3218.63 | 0 |
| 4 | PGO | 1690.40 | 20604.13 | 3150.41 | 0 |
| — | 普通（第 5 轮） | 1474.56 | 17945.74 | 2886.92 | **1** |

第 5 轮因端口残余出现 1 个请求错误，按工具规则不可用于 PGO 结论，已剔除。

- [x] 命令退出码 0，`errors` 全为 0（有效轮次）
- [x] 三个场景均产出 QPS / P50 / P99

### 4.3 goroutine 长稳

- [x] 1000 次短连接请求完成，goroutine 基线 10 → 结束 11（+1，在 ±5 内）
- [ ] 在 `-race` 下稳定 —— **未执行**，本机无 gcc

替代执行：去掉 `-race` 后测试真实执行并通过（非 SKIP）。

### 4.4 PGO 对照

- [x] 产出 `request-bench.txt`、CPU/内存 profile、`baseline.json`、`pgo.json`、`comparison.json`
- [x] 多轮交叉验证完成
- [x] 结论：**不采用** `default.pgo`

解析器基准（profile 来源）：

| 基准 | ns/op | allocs/op |
| --- | --- | --- |
| SelfParseGETReuse | 1072 | 13 |
| SelfParseGETFresh | 1356 | 13 |
| NetHTTPParseGET | 2217 | 14 |
| SelfParsePOST | 685.6 | 8 |
| NetHTTPParsePOST | 1597 | 13 |

对比结果：

| 对比组 | 几何平均收益 | 判定 |
| --- | --- | --- |
| 普通第 1 轮 vs PGO 第 1 轮 | **+10.17%** | 假阳性 |
| 普通第 2 轮 vs PGO 第 1 轮 | -0.16% | 不采用 |
| 普通第 2 轮 vs PGO 第 2 轮 | -1.38% | 不采用 |

首个 10.17% 的「收益」在同一二进制复测后消失：普通二进制两次测量
4399.15 与 4854.64，相差 10.4%。**测量噪声大于 3% 判定阈值**，
单轮结果不能作为结论。

## 五、发现的问题

### P1 `pgo.ps1` 在 Windows PowerShell 5 下无法解析（已修）

- 现象：执行即报 `The string is missing the terminator` 等一串语法错误
- 原因：脚本含中文但保存为 UTF-8 无 BOM，PowerShell 5 按 GBK 解码，引号与中文混行导致解析错乱
- 影响：Windows 用户完全无法运行 PGO 对照
- 处理：已改写为 UTF-8 with BOM，语法检查通过，脚本随后正常执行
- 复现：把 BOM 去掉后执行 `powershell -File tests/perf/pgo.ps1`

### P2 背靠背两轮压测会耗尽 Windows 临时端口（未修）

- 现象：`pgo.ps1` 连续跑普通轮与 PGO 轮时，第二轮 proxy 场景出现大量
  `connectex: Only one usage of each socket address (protocol/network address/port) is normally permitted`
- 数据：失败时 `TIME_WAIT` 达 15232，动态端口总量仅 16384（占 93%）
- 定位：压测客户端连接复用正常（4.7 万请求仅新增 4 个 `TIME_WAIT`），
  问题在多轮之间缺少端口回落等待
- 影响：PGO 轮压测失败，脚本以非 0 退出，无法产出对比结论
- 规避：两轮之间等 `TIME_WAIT` 回落到 2000 以下再开始；实测回落约需 1~2 分钟
- 状态：已在 [tests/perf/README.md](../../../tests/perf/README.md) 写入规避说明，脚本本身未加等待

### P3 PGO 判定会被测量噪声误导（未修）

- 现象：首轮得出「收益 10.17%、建议采用」，复测同二进制后收益归零甚至为负
- 数据：同一普通二进制两次几何平均 4399.15 / 4854.64，差异 10.4%
- 影响：若只跑一轮，会得出「应提交 `default.pgo`」的错误结论
- 建议：判定前两个二进制各跑 ≥2 轮、按相同轮次交叉比较、方向一致且稳定超 3% 才成立
- 状态：已写入 README 的多轮验证要求，工具的 `-compare` 未做自动多轮

### P4 `-race` 在本机不可用（环境限制，非缺陷）

- 现象：`go: -race requires cgo; enable cgo by setting CGO_ENABLED=1`
- 原因：`CGO_ENABLED=0` 且系统无 gcc
- 影响：并发安全（R-09 reload、证书热替换、状态重置）缺少 race 检测证据
- 处理：需在装有 gcc 的机器或 Linux 上补跑 `go test -race ./...`

## 六、本轮未覆盖

| 项 | 原因 |
| --- | --- |
| 真环境 curl 验证（431 / 413 / 压缩 / XFF / hop-by-hop / 默认证书） | 需起真实服务、构造站点与证书；命令已在 [1-edge-case-hardening.md](1-edge-case-hardening.md) 备好 |
| 符号链接 `reject` 分支 | 需 Linux/macOS；Windows 建链需额外权限 |
| `-race` 全量 | 本机无 gcc |
| R-03 / R-04 / R-08 / R-09 的验收用例 | 代码已有，用例本身尚未编写 |
| Linux 侧同口径压测 | 需 Linux 环境 |

## 七、产物清单

| 文件 | 内容 |
| --- | --- |
| `.perf/edge-units.log` / `edge-events.log` / `edge-client.log` | 单元测试输出 |
| `.perf/baseline.json`、`baseline2.json`、`baseline3.json` | 普通二进制三轮测量 |
| `.perf/pgo.json`、`pgo2.json` | PGO 二进制两轮测量 |
| `.perf/comparison.json` ~ `comparison4.json` | 四组对比结论 |
| `.perf/request-bench.txt`、`request-cpu.pprof`、`request-mem.pprof` | 基准与 profile |
| `.perf/longrun.log` | 长稳测试输出 |
| `.perf/pgo-run.log` | PGO 脚本执行日志 |

`.perf/` 已被 `.gitignore` 忽略，不入库。

## 八、下一步建议

1. **补 `-race`**：在装有 gcc 的环境跑 `go test -race ./...`，这是阶段 6 的硬门槛。
2. **补 4 个验收用例**：R-03、R-04、R-08、R-09，做完边界加固才能归档。
3. **真环境验证**：按 [1-edge-case-hardening.md](1-edge-case-hardening.md) 跑 9 项，重点看 R-07 压缩长度与 R-13 是否还会发 `100 Continue`。
4. **修 P2/P3**：给 `pgo.ps1` 加端口回落等待与多轮取中位数，否则下次判定仍可能误判。
5. **不提交 `default.pgo`**：收益不达标，保留本次报告作为「不采用」依据。
