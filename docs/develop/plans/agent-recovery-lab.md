# Agent 受控重启决策与隔离演练

2026-12-21，基于 `fast-https-ai-agent` 的 `66df25c` 工作区，验证[任务 5](../../superpowers/plans/2026-12-20-agent-monitoring-recovery.md)。目标是确认什么时候应等待 systemd、拒绝、转人工或给出模拟建议。Agent 没有执行重启的接口，也不创建真实审批单。

## 复现条件

1. 在 VMware Ubuntu 26.04 LTS 的独立临时目录放入 Linux amd64 归档版 Server、Monitor、Agent。使用普通用户，确认用户级 `fast-https.service` 不存在，9088、9089 和 18989 均空闲。实验不涉及系统级同名单元。
2. 在用户运行目录独占创建临时单元，前台运行 `fast-https start`，使用 `Restart=on-failure`、`RestartSec=2s`。为测试启动失败，将启动次数限制设为 10 秒内 2 次。Agent、Monitor 单独运行，工作目录相同。Agent 的 `manager_scope` 为 `user`，`fast_https_bin` 指向实验目录的 CLI，关闭模型调用。
3. 静态站点在 18989 端口提供正文为 `fast-https-ok` 的 `/fast-https-health.txt`。Monitor 的 `service_intent` 为 `running`，`health_port` 为 18989，采样周期 5 秒，采集超时 700 毫秒，关闭额外 TCP 和卡死提示规则。服务的管理接口使用 9088，9089 留给续期端点。
4. 由外部实验脚本核对进程主 PID、可执行文件和工作目录，通过进程文件描述符注入异常退出或暂停。只有脚本操作临时服务。Agent 只运行固定的 `systemctl show` 查询及只读 CLI。以独立 HTTP 请求、Monitor 事件、Agent 指标和 SQLite 审计相互核对。

## 实测结果

以下时间为虚拟机本地时间（UTC+8），对应最后一次从空状态库开始的演练。探测以独立 GET 成功读到预期正文为准。时间为单次读数，不作为性能保证。

| 场景 | systemd 和业务证据 | Monitor 与 Agent 结果 |
|---|---|---|
| 异常退出 | 14:57:56.203 读到 `activating/auto-restart`、`Result=signal`、退出字段 2/9。PID 从 6102 变为 6158，自动重启计数从 0 增至 1。注入后 2.299 秒静态请求恢复 | Agent 在旧样本仍为正常时已给出 `wait/manager_busy`。14:58:00.030 Monitor 记录 `restarted`，两次采样之间恢复，没有产生持续不可达事件 |
| 服务卡死 | 暂停实例 `6158:57740`。systemd 仍为 `active/running`，管理与业务探测均失败 | 14:58:10.030 首次 `collect_error`，14:58:20.034 确认 `unreachable`。14:58:21 审计登记唯一模拟建议。重启 Agent 后仍为同一事故，到期时间仍为 15:03:21.540 |
| 卡死后由托管器恢复 | 外部脚本使暂停进程异常退出。14:58:24.362 观察到 systemd 再次接管。新实例为 `7016:60576`，自动重启计数增至 2 | 同一模拟记录由 `pending` 进入 `verifying`。14:58:30.030 首次双通道成功，仍为 `wait`。14:58:35.035 第二次成功，Monitor 发出 `recovered`，Agent 才记为 `recovery_verified` |
| 冷却期重复故障 | 暂停新进程，业务再次不可用。脚本恢复原进程运行，PID 不变 | 14:58:50.034 不同事故再次确认不可达，返回 `wait/cooldown`。14:59:00.034 恢复，未产生第二条建议 |
| 手动停止 | 14:59:01.820 读到 `inactive/dead`、`Result=success`、主 PID 为 0，业务不可用。5.3 秒后仍未启动 | 尽管期望运行，Agent 仍返回 `deny/manager_stopped`，未干预 |
| 无效配置启动 | 仅破坏临时配置副本后由脚本发起启动。14:59:11.920 读到 `failed/failed`、`Result=exit-code`、退出字段 1/1、自动重启计数 2。业务仍不可用 | 模拟审计从 `managed` 转为 `blocked`，返回 `escalate/manager_failed`。14:59:15.030 Monitor 确认不可达，未产生重启建议 |

最终审计共有 5 条状态变更，全部为 `action=dry_run` 和 `executable=false`。SQLite 与 `agent approvals --json` 均确认真实审批为 0。脚本恢复配置并停止实验进程，移除临时用户单元。清理后 `LoadState=not-found`，三个端口均无监听，实验目录已删除。

## 回归验证

- Windows 下 `go test -p 2 ./...` 和 `go test -p 4 -race ./...` 各 65 个包通过。默认及 `rpm` 标签的 `go vet`、Windows 默认构建、Linux amd64 默认及 `rpm` 构建均通过。临时构建目录放在仓库外，避免架构测试扫描 Go 自动生成的测试入口。
- 在 Ubuntu 运行交叉编译的 Agent、Monitor 相关测试，覆盖手动停机、托管器接管、过期、进程身份变化、并发去重、Agent 重启后冷却、异常输入和恢复关联。通过可控时间验证 5 分钟到期和 10 分钟冷却结束，虚拟机实测覆盖有效期内与冷却期内的行为。
- Windows 归档版使用无响应的本机测试端点，输出 `deny/manager_unavailable`，真实审批列表为空。

## 运维查询

```sh
fast-https agent metrics --json
fast-https agent audit --kind recovery_simulation --json
fast-https agent approvals --json
```

指标中的 `data.recovery` 是实时判断。审计中的 `outcome` 反映持久化状态。首次建议绑定固定单元、托管范围、事故编号、进程身份、重启计数和 5 分钟有效期。重复读取不续期。仅一条建议消耗 10 分钟冷却窗口，SQLite 事务同时保存状态、审计和指标。超期、复查失败、再次重启或丢失可验证的事故关联时，旧建议不能复活。即使发生过 PID 变化，也必须在新实例上连续两次确认管理面和静态业务正常。

## 验证边界

- `config validate` 只说明当前磁盘配置通过校验。搭建实验时曾因未放入 `config/mime.json` 和选用已保留的 9089 端口而启动失败。配置校验无法替代启动后的健康探测。实验只在临时目录修改配置并保留原始副本，Agent 不改配置、不自动回滚。
- 早期实测中，在 systemd 等待重启期间采到了一条进程身份未知的失败样本。随后 systemd 已有新 PID，Monitor 仍未刷新，导致模拟建议过早锁定。修复后只在确认发生一次自动重启且能核对新进程时继续等待，禁止旧建议重新生效。另一次并发查询短暂返回 `SQLITE_BUSY`，只读连接现允许最多等待一秒。
- Ubuntu 验证覆盖归档版和用户级 systemd。系统级安装包、服务专用账号的目录权限、升级和回滚仍需单独验收。维护意图仍由 Monitor 显式配置，不能由退出码推断。模拟建议仍需人工排查过载和探针配置错误。
