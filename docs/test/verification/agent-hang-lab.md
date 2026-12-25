# Agent 卡死恢复演练

2026-12-23 在 Windows amd64 上测试。真实 Server、Monitor、Agent 和守护进程使用临时目录、独立 SQLite 数据库及随机业务端口。未修改现有服务。配置方法见[卡死自动重启](../../feature/22-ai-agent.md#卡死自动重启)。

## Windows 守护进程验证

Monitor 每秒采集一次，管理接口超时 350 毫秒，业务探针超时 300 毫秒。测试等待 Agent 报告基线已验证，核实业务进程的映像路径属于当前临时目录，再暂停这个进程。暂停保留进程和监听端口，守护进程单独运行。测试等待真实 Agent 的审计、业务响应与 PID 变化。未使用模型或告警机器人。

| 场景 | 结果 |
|---|---|
| 暂停已就绪的 Server | 三次双通道失败后复查并提交重启。PID 由 17340 变为 21848，约 6.16 秒后静态站点正文正确 |
| 恢复确认 | 匹配同一事故，新实例连续两次通过管理和业务探测，审计出现 `verified` |
| 冷却期再次暂停新实例 | CLI 出现 `cooldown`，两轮事故合计只有一条 `requested`，清理时显式停止服务 |
| 原有崩溃恢复 | 异常退出后约 2.21 秒恢复，主动停服、重启等待期间取消、连续崩溃限次、配置损坏和显式前台模式回归通过 |

首轮网站恢复后，冷却中的重复探测跨越了 1 秒采样边界，CLI 丢失冷却判断。将持久化冷却检查提前到主动复查之前，复测能读到冷却状态。领取操作仍由事务防止并发重复执行。

## Ubuntu 用户级 systemd 验证

2026-12-23 在 VMware Ubuntu 虚拟机上实测，架构为 x86_64，systemd 版本为 259.5-0ubuntu3.4。使用普通用户、临时目录和独立状态库。启动前确认用户级和系统级均无同名服务，9088、9089 和 18989 端口空闲。Server 使用只监听回环地址的 `loadlab` 构建。Monitor 和 Agent 使用常规 Linux 构建。

临时用户单元 `fast-https.service` 设置 `Restart=no`，关闭 systemd 的崩溃自动拉起。Agent 使用 `manager_scope=user` 和 `auto_restart_hang=true`。两个组件的 `health_port` 均为 18989，采样间隔 1 秒，管理接口超时 350 毫秒。测试核对单元路径、主 PID、PID 文件、可执行文件和工作目录后，通过进程文件描述符发送 `SIGSTOP` 暂停 Server。

| 场景 | 结果 |
|---|---|
| 暂停在线实例 | 健康基线建立后暂停 PID 4442。Agent 提交重启请求，systemd 启动 PID 4561。从暂停到静态探针返回 HTTP 200 及预期正文耗时 5.144 秒 |
| 恢复确认 | 新实例连续两次通过管理和业务探测，审计进入 `verified`，随后指标返回 `no_fault` |
| 冷却期再次暂停 | 暂停 PID 4561，指标显示 `cooldown`，主 PID 不变。两轮事故的审计依次为 `claimed`、`requested`、`verified`，共一次重启请求 |
| 主动停止 | 显式停止临时单元，4 秒后状态仍为 `inactive`，重启请求总数仍为 1 |
| 清理 | Monitor、Agent 已退出，临时用户单元已移除，三个端口可重新绑定，临时目录已删除，SSH 退出码为 0 |

两种平台的耗时均为单次观测，包含轮询等待。默认采样间隔为 5 秒，不能直接套用本次耗时。持续严重过载也可能触发同样的双通道超时。Ubuntu 验证仅覆盖用户级 systemd，系统级安装包和专用服务账号的重启权限仍需单独验证。

## Windows 复现

在空闲 Windows 测试机上确保 9088、9089 未占用，从仓库根目录运行。

```powershell
go test ./agent -run TestHang -count=1
$env:FASTHTTPS_E2E_RUNTIME = '1'
go test ./tests/client_test -run 'TestWindowsAgentHangE2E|TestWindowsWatchdogE2E|TestRuntimeProcessRestartE2E' -count=1 -v -timeout 160s
```
