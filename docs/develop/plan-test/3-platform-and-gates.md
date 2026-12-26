# 3. 平台复跑与门禁清单

对应计划：[edge-case-hardening-plan.md](../plans/edge-case-hardening-plan.md)、
[v1.5.0-plan.md](../plans/v1.5.0-plan.md) 阶段 6（发布收口）

前两份清单是功能与数据验证，这一份是**跨平台一致性**和**打 tag 前的硬门槛**。
这两项不通过，两份计划都不能归档。

## 1. Linux / macOS 复跑

Windows 上有一部分用例会因为权限或文件系统语义而被跳过，跳过不等于通过。

| 要复跑的项 | 为什么必须换平台 |
| --- | --- |
| `go test ./modules/static -run TestSymlink` | Windows 创建符号链接需要额外权限，相关用例会 Skip |
| `go test ./runtime/request -run TestNormalizePathWindowsReservedNames` | 反向验证：非 Windows 上应**全部 Skip**，确认没有误伤 Linux 的文件名语义 |
| `go test -p 1 ./...` | 路径分隔符、文件名大小写敏感性、`EvalSymlinks` 行为在不同平台不一致 |
| [1-edge-case-hardening.md](1-edge-case-hardening.md) 的 R-01 `reject` 项 | 该分支在 Windows 上无法验证 |

命令：

```bash
go test ./modules/static -run TestSymlink -count=1 -v
go test ./runtime/request -run TestNormalizePathWindowsReservedNames -count=1 -v
go test -p 1 ./... -count=1
```

**判定**：

1. 符号链接用例在 Linux 上是 **PASS 而不是 SKIP**；
2. Windows 路径语义用例在 Linux 上是 **SKIP**；
3. 全量结果与 Windows 一致（除两个已知既有失败）。

## 2. `-race` 全量

```bash
go test -race ./... -count=1
```

**前置**：需要 gcc。Windows 未装 MinGW 时该命令直接失败，属环境问题不是代码问题。

**判定**：无 data race 报告。这是 v1.5.0 阶段 6 打 tag 的硬门槛之一。

重点关注本次改动引入的并发点：

| 位置 | 关注点 |
| --- | --- |
| `runtime/server` 的 `reloadMu` | 并发 reload 下是否有状态错乱 |
| `runtime/listener/certs.go` 的证书集 | reload 替换证书与握手并发读取 |
| `runtime/events` 的 `resetEventState` | keep-alive 复用下是否清干净 |

> R-09 的"并发触发 10 次 reload"目前没有专门用例。建议在跑 `-race` 时
> 用 CLI 并发执行 `reload` 做一次手工观察，或先补测试再跑。

## 3. 两个既有失败的处理决策

这两项与本次改动无关，在干净 HEAD 上同样失败，但它们是阶段 6
`go test ./tests/arch/` 全绿门槛的阻塞项，**必须做一次决策**。

| 失败 | 位置 | 现状 | 可选处理 |
| --- | --- | --- | --- |
| `TestSiteAddDuplicateCLI` | `fast-https/cmd` | 重复 `server_name` 时期望退出码 10，实际 0 | 修 CLI 判定逻辑，或调整用例期望 |
| `TestNoExecInProduction` | `fast-https/tests/arch` | 白名单只放行 `daemon_unix.go`，未覆盖 `cmd/internal/cli/txn.go`、`cmd/internal/servicecmd/daemon_windows.go` | 确认这两处 `os/exec` 用途正当后加进白名单，或改造掉 |

两项都不属于边界加固或性能基线的内容，处理时应当**单独提交**，
不要混进本轮改动。

**决策记录**：

| 项 | 决策 | 理由 |
| --- | --- | --- |
| `TestSiteAddDuplicateCLI` | 待填 | |
| `TestNoExecInProduction` | 待填 | |

## 4. 门禁总表

打 tag 前逐项确认：

- [ ] Linux/macOS 复跑通过，符号链接用例为 PASS 而非 SKIP
- [ ] Windows 路径语义用例在非 Windows 上全 SKIP
- [ ] `go test -race ./...` 无 race 报告
- [ ] `go test ./tests/arch/` 通过（需先解决上表两项）
- [ ] `go build ./...`、`go vet ./...`、`go vet -tags=rpm ./...` 全绿
- [ ] `go run ./tools/docgen` 后 `docs/usage.html` 无未提交差异
- [ ] 阶段 5 的三项验收（见 [2-v1.5.0-performance.md](2-v1.5.0-performance.md)）已满足

## 参考

- 测试体系与门禁约定：[1-testing.md](../1-testing.md)
- 发布流程与清单：[5-release.md](../5-release.md)
- 本轮变更与影响：[6-hardening-impact.md](../6-hardening-impact.md)
