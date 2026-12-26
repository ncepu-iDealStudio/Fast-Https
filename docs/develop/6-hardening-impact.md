# 6. 边界加固与性能基线的变更影响

本文汇总本轮两次交付的**修复内容**与**对既有部署的影响**：

- [edge-case-hardening-plan.md](plans/edge-case-hardening-plan.md)：R-01 ~ R-13 边界加固
- [v1.5.0-plan.md](plans/v1.5.0-plan.md) 阶段 5：性能基线工具与 PGO 对照

状态（2026-12-25）：**代码完成，开发机自检通过，待实测**。本文的"影响"是
按代码路径推出的结论，实测数据填在 [tests/perf/README.md](../../tests/perf/README.md)
的基线表里，缺陷核验记录见 [4-edge-case-coverage.md](../test/4-edge-case-coverage.md)。

读者分两类：**升级方**直接看第 2 节与第 4 节；**维护者**看第 1 节与第 5 节。

## 1. 修复了什么

### 1.1 真实缺陷（会导致错误行为或安全问题）

| 项 | 问题 | 修复 | 回归用例 |
| --- | --- | --- | --- |
| R-07 | 压缩后 `Content-Length` 仍写原始文件大小，客户端收不全或等待超时 | 非流式分支改用实际压缩体长度 | `TestStaticCompressedContentLengthMatchesBody` |
| R-12 | HTTP/1.1 响应未写 `Connection` 时被当成 `close`，上游连接每次丢弃，连接池形同虚设 | `ChangeHeader` 按协议默认语义判断：1.1 默认复用，1.0 默认关闭 | `TestBodylessResponse` |
| R-12 | 204 / 304 / HEAD 上游响应被当成"读到连接关闭"，白扔连接 | `bodylessResponse` 直接判定无 body，允许复用 | `TestBodylessResponse` |
| R-13 | 声明长度已超限，仍先发 `100 Continue` 再读完 body 才回 413 | 解析出 `Content-Length` 后先比对限额，超限直接 413 且不发 100 | `TestBodyTimeoutAndTooLarge` |
| R-11 | header 超限回 400，客户端分不清"语法错"还是"头太长" | 改为 431，畸形请求仍 400 | `TestMalformedHeaderIs400` |
| R-09 | 并发 reload 无串行化，可能状态错乱 | `Server.Reload` 加 `reloadMu` | `TestReloadSuccessState` 等；**并发场景无专用用例** |
| R-08 | keep-alive 复用时上一请求的 `Upgrade` / `Reuse` / `OriginPath` / `CircleCommandVal.Map` 残留 | `resetEventState` 逐项清理 | `TestKeepAliveTwoRequests`、`TestKeepAliveNoStaleStatus` 端到端覆盖；`resetEventState` **无独立单测** |
| R-01 | 站点根内符号链接指向外部，被当普通文件读出 | 新增 `symlink_policy`，默认 `check-at-load` 启动期扫描 | `TestSymlinkRejectedOutsideRoot` |
| R-02 | Windows 上 `/file.`、`/file `、`CON` 被静默截断，读到别的文件 | `windowsPathSafe` 按段拒绝尾点 / 尾空格 / 保留设备名，仅 Windows 生效 | `TestNormalizePathWindowsReservedNames` |
| R-05 | 客户端伪造 `X-Forwarded-For`，上游看到假链路 | 默认用真实远端覆盖；仅 `trusted_proxies` 追加；`max_hops` 超限截断并记日志 | `TestForwardedForReplacesForgedChain` 等三条 |
| R-06 | hop-by-hop 头原样转发上游 | 转发前剥离，`Connection` 点名头一并清；`Expect` 本层消费不再透传 | `TestStripHopByHopHeaders` |
| — | `config/candidate.go` 遇到存在但无法解析的符号链接时放行（v1.5.0） | 改为失败关闭，直接报错 | `TestCandidateUnresolvableSymlinkFailsClosed` |
| — | PGO 阈值浮点噪声：体积增幅正好 5% 时算出 5.000000000000004，该推荐却不推荐（v1.5.0） | 百分比舍入到 4 位小数再比较 | `TestCompareReportsThresholds` |

### 1.2 新增能力

下表"用例"列写出对应回归用例；标 ⚠️ 的表示该能力的验收条款尚未被用例覆盖，
详见第 5 节。

| 项 | 配置项 | 默认行为 | 用例 |
| --- | --- | --- | --- |
| R-01 | `location.symlink_policy`：`allow` / `reject` / `check-at-load` | `check-at-load` | `TestSymlinkRejectedOutsideRoot` 等 |
| R-03 | `tls.default_certificate` + `tls.default_certificate_key` | 未配置时回落第一张证书，并记 `unknown_sni` 日志 | ⚠️ 无 |
| R-04 | 同名多证书按客户端 `signature_algorithms` 选择 | 单证书场景行为不变 | ⚠️ 无 |
| R-05 | `location.forwarded_for.{max_hops, trusted_proxies}`、`location.preserve_host` | `max_hops=0` 不限；`preserve_host=true` | `TestForwardedFor*` 三条 |
| R-07 | `location.compress.{min_length, skip_types}` | 见 2.1 第 2 条 | `TestStaticRespectsCompressMinLength` 等 |
| R-10 | 拒绝日志统一字段 `reject_reason` / `rule` / `remote_ip`，保留旧 `reason` | 日志量随拒绝量变化 | ⚠️ 无端到端用例 |
| v1.5.0 | `tests/perf/` 压测工具、`pgo.ps1` / `pgo.sh`、goroutine 长稳测试 | 不参与主程序运行 | `TestCompareReportsThresholds` 等 |

## 2. 对既有部署的影响

### 2.1 需要评估的行为变更

| # | 变更 | 可能的表现 | 处理方式 |
| --- | --- | --- | --- |
| 1 | `symlink_policy` 默认 `check-at-load` | 站点根**只要含符号链接**，配置加载直接失败，服务起不来。用软链把共享目录或数据盘挂进 `httpdoc` 的部署会命中 | 需要保留就显式写 `"symlink_policy": "allow"`；想运行时拦截写 `"reject"` |
| 2 | `compress.skip_types` 默认跳过已压缩类型 | 只有**显式开了压缩**的站点受影响：图片、压缩包、字体、视频不再被压（`Zip == ZIP_NONE` 时本来就不压缩，故影响面小于直觉） | 需要恢复全量压缩写 `"skip_types": []` |
| 3 | 上游连接默认复用 | 修复前几乎每条上游连接在响应后被丢弃；修复后单条连接存活更久、总建连数下降。对上游而言连接数减少但占用时间变长 | 上游若有空闲连接超时或连接数硬上限，确认其值合理 |
| 4 | `X-Forwarded-For` 默认覆盖客户端自带值 | 前面还有 CDN / Nginx 一层且未配 `trusted_proxies` 时，上游应用看到的是中间代理 IP，而不是真实用户 IP。**这是最容易踩的一条** | 配置 `"trusted_proxies": ["10.0.0.0/8", ...]` |
| 5 | header 超限 400 → 431 | 监控、WAF 规则、客户端重试逻辑若按 400 判断，需要同步调整 | 检查告警规则与客户端分支 |
| 6 | 拒绝日志新增 `unknown_sni` / `reject_reason` | 扫描器打进来时日志量上升；按严格 schema 解析日志的脚本可能不识别新字段 | 调整日志解析与采集规则 |
| 7 | 并发 reload 排队等待 | `reloadMu` 是等待而非拒绝，频繁并发触发时后到的会延迟完成 | 无需处理，属预期 |

### 2.2 只有收益的变更

- **压缩 `Content-Length` 修正**：修复前压缩响应的长度是错的，属缺陷修正，无兼容成本。
- **413 早拒绝**：省掉一次注定失败的上传，对客户端更快失败。
- **reload 串行化**：请求路径不经过该锁，无额外开销。
- **符号链接 `check-at-load`**：只在启动期扫描一次，运行期零开销。

### 2.3 不受影响的部分

| 方面 | 结论 |
| --- | --- |
| 第三方依赖 | **无新增**，`tests/perf` 只用标准库 |
| 配置文件兼容性 | 新增字段全部可选，**旧配置文件可直接被新程序读取** |
| 请求热路径 | 无额外开销；`reloadMu` 只在 reload 路径，`reject` 模式的 `EvalSymlinks` 需显式开启 |
| 平台 | R-02 仅 `GOOS=windows` 生效，Linux / macOS 零影响 |
| 既有链路 | HTTP/2、WebSocket、ACME、keep-alive 的单测全部通过 |
| 公开 API | `config.Path`、`listener.ListenCfg` 仅追加字段，属内部包，不影响外部调用方 |

### 2.4 升级前检查清单

1. 检查站点根是否含符号链接：`ls -la <static_root>`；确认要保留就显式写 `"symlink_policy": "allow"`
2. 有前置代理的，配 `forwarded_for.trusted_proxies`，否则真实 IP 会丢
3. 检查监控与 WAF 是否依赖 400 判断 header 超限
4. 若依赖全量压缩，写 `"skip_types": []`
5. 升级后确认日志采集能接受新增字段

## 3. 新增配置项速查

```json
{
  "tls": {
    "default_certificate": "./cert/default.crt",
    "default_certificate_key": "./cert/default.key"
  },
  "http": {
    "server": [{
      "location": [{
        "url": "/",
        "root": "./httpdoc",
        "symlink_policy": "check-at-load",
        "preserve_host": true,
        "forwarded_for": {
          "max_hops": 3,
          "trusted_proxies": ["127.0.0.1", "10.0.0.0/8"]
        },
        "compress": {
          "min_length": 1024,
          "skip_types": [".jpg", ".png", ".zip"]
        }
      }]
    }]
  }
}
```

`tls` 的两个字段必须成对配置，只写一个会被校验拒绝。

> ⚠️ 这些配置项目前**尚未写入 [usage.md](../usage.md)**，属于已知缺口，见第 5 节。

## 4. 验证方式

完整命令见两份计划的验收段。最短自检路径：

```bash
go build ./... && go vet ./...
go test ./config ./runtime/events ./runtime/server -count=1
go test ./modules/proxy ./modules/static ./runtime/listener -count=1
go test ./tests/client_test -count=1
go test -p 1 ./... -count=1
```

性能基线部分：

```bash
go build -o .perf/fast-https .
go run ./tests/perf -binary .perf/fast-https -scenario all \
  -duration 10s -warmup 1s -concurrency 16 -out .perf/baseline.json
```

Windows 下二进制改 `.\.perf\fast-https.exe`，长稳与 PGO 分别用
`$env:FASTHTTPS_PERF_LONG_RUN="1"` 与 `.\tests\perf\pgo.ps1`。

## 5. 本次未处理的部分

| 项 | 状态 | 说明 |
| --- | --- | --- |
| `fast-https/cmd` 的 `TestSiteAddDuplicateCLI` | 既有失败 | 重复站点退出码，来自早前 CLI 提交；干净 HEAD 上同样失败，与本轮无关 |
| `fast-https/tests/arch` 的 `TestNoExecInProduction` | 既有失败 | `cmd/` 下 `os/exec` 白名单只放行 `daemon_unix.go`，未覆盖 `txn.go`、`daemon_windows.go` |
| `docs/usage.md` 未记录新增配置项 | 已知缺口 | 计划要求写入，尚未补；补齐后需 `go run ./tools/docgen` 重生成 HTML |
| R-03 `tls.default_certificate` 无用例 | 测试缺口 | 计划验收要求"配置默认证书时未知 SNI 返回该证书"，`loadDefaultCertificate` 目前无测试引用 |
| R-04 多证书按客户端能力选择无用例 | 测试缺口 | 计划验收要求"多证书场景补一条用例"，当前无 `SupportsCertificate` / `SignatureSchemes` 相关测试 |
| R-08 `resetEventState` 无独立单测 | 测试缺口 | 仅由 `TestKeepAliveTwoRequests` / `TestKeepAliveNoStaleStatus` 端到端间接覆盖 |
| R-09 并发 reload 无用例 | 测试缺口 | 计划要求 `-race` 下并发触发 10 次 reload，该用例尚未编写 |
| R-09 在途请求的配置版本钉住 | 未实现 | 当前语义是每次读取最新完整快照，只做了 reload 串行化 |
| R-09 reload 新增端口冲突回滚 | 未实现 | 归属 [cli-monitor-followup.md](plans/cli-monitor-followup.md) 的 F6 |
| `default.pgo` | 未生成 | 需实测收益达标并人工复核后才复制，未达标则保留报告作为不采用结论 |

## 相关文档

- 功能需求与验收：[edge-case-hardening-plan.md](plans/edge-case-hardening-plan.md)、[v1.5.0-plan.md](plans/v1.5.0-plan.md)
- 缺陷核验记录：[4-edge-case-coverage.md](../test/4-edge-case-coverage.md)
- 代理行为说明：[7-proxy.md](../feature/7-proxy.md)
- 性能基线与基线表：[tests/perf/README.md](../../tests/perf/README.md)
- 测试体系与门禁：[1-testing.md](1-testing.md)
