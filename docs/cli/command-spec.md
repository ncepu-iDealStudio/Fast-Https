# fast-https CLI 命令契约

本文是管理类命令的稳定契约索引：命令标识、优先级、JSON 封套、错误码与退出码。人类可读说明见 [usage.md](../usage.md) 第 10 节；实现细节见 [feature/18-cli-service.md](../feature/18-cli-service.md)；逐命令的 `data` 字段形状见 [cli-json-shapes.md](cli-json-shapes.md)。

## JSON 封套

成功时 stdout 为单个 JSON 对象：

```json
{
  "ok": true,
  "command": "<stable.id>",
  "request_id": null,
  "data": {},
  "warnings": []
}
```

失败时：

```json
{
  "ok": false,
  "command": "<stable.id>",
  "request_id": null,
  "error": {
    "code": "<CODE>",
    "message": "...",
    "details": []
  }
}
```

全局标志：`--json`（机器输出）、`--timeout`、修改类命令的 `--request-id`；破坏性写操作在脚本/非终端中需 `--yes`，在终端里会先提示并读取 `y/N`，`--dry-run` 不写生产状态、也不要求确认。`--yes` 是唯一确认标志；终端里选择取消时返回 `CANCELLED`（退出码 1）。

## 退出码（管理类命令）

| 码 | 典型 `error.code` | 含义 |
|---:|---|---|
| 0 | — | 成功 |
| 1 | `INTERNAL`、`CANCELLED` 等 | 未分类内部错误 / 用户在确认提示中取消 |
| 2 | `USAGE` | 参数或用法错误 |
| 3 | `PERMISSION_DENIED` | 权限不足 |
| 4 | `SERVICE_UNREACHABLE` | 服务未运行或端点不可达 |
| 5 | `CONFIG_INVALID` | 配置校验失败 |
| 6 | `OPERATION_FAILED` | 操作执行失败 |
| 7 | `OPERATION_UNKNOWN` | 状态未知，应查 operation |
| 8 | `TIMEOUT` | 超时 |
| 9 | `NOT_FOUND`、`LOG_SOURCE_UNAVAILABLE` | 资源不存在 / 日志不可用 |
| 10 | `CONFLICT`、`REQUEST_ID_CONFLICT` | 冲突或幂等键冲突 |
| 11 | `UNMET_DEPENDENCY`、`NOT_SUPPORTED` | 依赖不满足 / 未实现 |

旧顶层 `start`、`stop`、`reload`、`status` 仍使用原文案与非表内退出码；见 `cmd/compat_test.go`。

## P0 命令

| 命令 | `command` 字段 | 状态 |
|---|---|---|
| `service status` | `service.status` | 已实现 |
| `service version` | `service.version` | 已实现 |
| `runtime status` | `runtime.status` | 已实现（需本机 `/runtime`） |
| `runtime stats` | `runtime.stats` | 已实现；`--since`/`--domain` → `NOT_SUPPORTED` |
| `config show` | `config.show` | 已实现 |
| `config tls` / `config tls show` | `config.tls` | 已实现（只重写 tls 段） |
| `config proxy` / `config proxy show` | `config.proxy` | 已实现（只重写 proxy 段） |
| `config validate` | `config.validate` | 已实现 |
| `config diff` | `config.diff` | 已实现 |
| `config apply` | `config.apply` | 已实现（事务 + operation） |
| `config versions` | `config.versions` | 已实现 |
| `config rollback` | `config.rollback` | 已实现 |
| `operation list` | `operation.list` | 已实现 |
| `operation get` | `operation.get` | 已实现 |
| `logs error` | `logs.error` | 已实现 |
| `diagnose` | `diagnose` | 已实现 |

## P1 命令

| 命令 | `command` 字段 | 状态 |
|---|---|---|
| `site list` … `site disable` | `site.*` | 已实现（写操作走事务） |
| `cert list` / `cert check` | `cert.list` / `cert.check` | 已实现 |
| `cert renew` | `cert.renew` | 已实现。本机 `127.0.0.1:9089`，令牌文件 `renew.token`，必须 `--yes` |
| `logs access` / `logs query` | `logs.*` | 按规范范围实现情况见 usage §10 |
| `monitor status` | `monitor.status` | 已实现（只读文件；无 Monitor 时为 `not_installed`） |
| `monitor events` | `monitor.events` | 已实现 |
| `upstream drain` / `upstream undrain` | `upstream.drain` / `upstream.undrain` | 已实现（需 `--yes`，写摘除名单与 operation） |
| `agent status` / `agent metrics` / `agent metrics history` | `agent.status` / `agent.metrics` / `agent.metrics.history` | 已实现（只读 `agent.db` 与 `metrics.db`） |
| `agent tasks` / `agent task get` / `agent approvals` | `agent.tasks` / `agent.task.get` / `agent.approvals` | 已实现（只读任务与待审批计划） |
| `agent approve` / `agent reconcile` / `agent reject` | `agent.approve` / `agent.reconcile` / `agent.reject` | 已实现（需 `--yes`，审批执行/核对/拒绝上游摘除或恢复） |
| `agent audit` / `agent escalations` / `agent resolve` | `agent.audit` / `agent.escalations` / `agent.resolve` | 已实现（审计查询、待人工处理清单与人工结案） |

### Agent 限流、维护和暂停

- `agent adjustments evaluate` 的 `evaluated_rows` 只计入当前运行实例的最新连续采样段。`created` 只包含本次实际新增的建议，重复评估时可以为空。
- `agent permissions set` 的 `--auto-rate-limit` 和 `--auto-revoke-rate-limit` 控制演练。只支持 `--auto-dry-run=true`。演练能力显示为 `dry_run` 且 `effective=false`，不会下发限流操作。
- `agent automation status|pause|resume` 的 `active_adjustments` 返回全部进行中的策略。退出维护前必须成功查询这些记录。暂停只约束 Agent，系统守护程序仍独立运行。

### 桌面托管的独立程序接口

主程序 `agent status --json` 在在线心跳含有进程号时增加可选整数 `data.pid`。只用来交叉核实归属，不能单独用来停止进程。

独立程序不经过主程序命令树。以下查询成功时直接返回 JSON，协议版本为 `Protocol=1`。

- `fast-https-agent -desktop-info` 查看目录、本机接口标记和已有模型、通知、恢复开关。输出不包含端点与密钥。
- `fast-https-monitor -settings` 查看间隔、目录及启动偏好。使用 `-interval-seconds` 或 `-agent-start` 预览，再带相同参数、`-yes` 和 `-revision` 保存。详见[采集设置](../feature/21-monitor.md#桌面采集设置)。
- 两个程序的 `-desktop-session` 由管理端生成，用于识别这一轮进程的协作停止请求。桌面 Agent 固定使用只读运行策略。

## 环境与路径

| 变量 | 作用 |
|---|---|
| `FASTHTTPS_STATE_DIR` | 状态目录（锁、配置版本、operation） |
| `FASTHTTPS_RUNTIME_URL` | 覆盖默认 `http://127.0.0.1:9088/runtime` |
| `FASTHTTPS_RENEW_URL` | 覆盖默认 `http://127.0.0.1:9089/renew` |
| `FASTHTTPS_MONITOR_DIR` | 覆盖 Monitor 状态目录（默认 `<log_root>/monitor`） |
| `FASTHTTPS_AGENT_DIR` | 覆盖 AI Agent 状态目录（默认 `./state/agent`，包布局为 `/var/lib/fast-https/agent`） |
| `FAST_HTTPS_LANG` / `--lang` | `en` / `zh` 帮助与部分文案 |

包布局下状态目录为 `config.STATE_DIR`（`/var/lib/fast-https`）；归档布局为 `./state`。

## operation 与 `--request-id`

适用：`service reload`、`config apply`、`config rollback`、`site add/update/delete/enable/disable`、`site location add/update/delete/set`、`upstream drain`、`upstream undrain`、`cert renew`。`cert renew` 的幂等记录写在 Server 进程里：同一个 `request_id` 不会向 CA 发第二次。

- 相同 `request_id` + 相同参数：返回已有记录，不重复副作用。
- 相同 `request_id` + 不同参数：退出码 10，`REQUEST_ID_CONFLICT`。
- 未传时 CLI 生成并在 JSON 中回显。
- Unix 事务期间忽略 `SIGHUP`/`SIGPIPE`，便于 SSH 断线后 `operation get` 对账。

## 安全与数据边界

- 输出经 `management/redact` 脱敏；站点 JSON 非 `--json` 模式可能含明文口令。
- 日志查询只返回数据，不执行日志内文本；见 `tests/arch` 与 `cli_s2_test.go`、`cli_s12_test.go`。
- `management/` 不依赖 `runtime/` 或 `core`；`/runtime` 经 `management/rtclient`。

## 测试映射（节选）

| 验收主题 | 测试 |
|---|---|
| JSON 封套与退出码 | `cmd/cli_test.go` |
| 旧命令兼容 | `cmd/compat_test.go` |
| 只读与脱敏 | `cmd/cli_s2_test.go` |
| 事务与 apply | `cmd/cli_s8_test.go`、`management/txn` |
| runtime / reload 验证 | `cmd/cli_s11_test.go`、`management/svcctl`、`management/rtclient` |
| monitor 文件视图 | `cmd/cli_s12_test.go`、`management/monview` |
| 无 exec | `tests/arch` `TestNoExecInProduction` |

完整列表见 [18-cli-service.md](../feature/18-cli-service.md#测试)。
