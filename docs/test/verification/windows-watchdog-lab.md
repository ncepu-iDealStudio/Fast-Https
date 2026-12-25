# Windows Server 崩溃恢复演练

2026-12-23 在 Windows amd64 上从当前工作区构建并运行。测试使用临时目录、独立配置和随机业务端口。每次注入故障前，核对临时 PID 文件与本机 `/runtime` 返回的 PID，只终止该临时 Server。守护进程与 Server 来自同一个可执行文件，全程无需 Agent、模型或管理员注册服务。

## 测试结果

| 场景 | 观测 |
|---|---|
| 正常监听后强制终止 Server | PID 从 27636 变为 21484，约 2.21 秒后 GET 返回 200，正文与测试页一致。计时包含 2 秒等待和测试轮询 |
| 恢复后执行 `stop` | PID 文件清理，超过重启等待时间后端口仍关闭 |
| 等待重启时再次执行 `start`，随后执行 `stop` | 重复启动被拒绝，等待中的重启成功取消 |
| 60 秒内连续终止四次 | 前三次均恢复 HTTP 服务，第四次记录 `restart limit reached` 后停止。随后可手动启动 |
| 运行中破坏临时配置后终止 Server | 重启校验失败，日志记录 `failed before ready`，修复配置后未自行反复启动 |
| 显式前台模式 | 原有的前台启停、PID 变更及运行时状态测试通过 |

## 复现

在空闲的 Windows 测试机上确保 9088、9089 可用，从仓库根目录运行。测试会在本机启动临时静态站点。以下环境变量仅在本次 PowerShell 会话中启用进程测试。

```powershell
go test ./cmd/internal/servicecmd -count=1
$env:FASTHTTPS_E2E_RUNTIME = '1'
go test ./tests/client_test -run 'TestWindowsWatchdogE2E|TestRuntimeProcessRestartE2E' -count=1 -v -timeout 150s
```

本轮覆盖 CLI 启动、停止和崩溃恢复。桌面端复用相同的 CLI 入口，未在安装后的图形界面手动点击验证。单次恢复时间仅供参考。进程仍然存在的卡死、守护进程被终止、系统重新启动、Agent 和 Monitor 的进程恢复不在此机制的范围内。
