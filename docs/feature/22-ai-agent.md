# 22. 独立 AI Agent

状态：✅ 已实现只读诊断，以及经人工批准的 `upstream drain` / `upstream undrain`。证书续期不能由 Agent 批准。

## 功能

`agent` 是独立于 Server 的进程。它尾读 Monitor 的 `events.jsonl`，用固定参数调用本机 `fast-https` 的只读命令，并直接 `GET /runtime`。然后按事件类型写诊断和计划。

模型只改写诊断说明。`config apply`、`service reload`、证书续期和重启仍是 `DENY`。有一条合法摘除或恢复步骤时任务进入 `WAITING_APPROVAL`，要用 `agent approve <plan-id> --yes` 才会执行。没有可执行步骤时进入 `WAITING_HUMAN`，不进审批队列。

停掉 Agent 不影响业务端口和 `/runtime`。Server 不 import `agent`。

| Monitor `type` | 结果 |
| --- | --- |
| `5xx_ratio`、`port_probe` | 恰好一个未摘除地址明确为 `unhealthy`，且每个使用它的代理组都还有明确 `healthy` 的未摘除备用节点时，才生成 `upstream drain` 计划。其他组的健康节点不能充当备用。快照缺少分组等必要证据时，任务进入 `WAITING_HUMAN`，步骤为空 |
| `stuck_suspected`、`certificate_expiring` | `WAITING_HUMAN`，没有可执行步骤 |
| `unreachable`、`collect_error`、无法识别的类型 | `ESCALATED` |
| `recovered` | 只关闭同一 `started_at` 下恰好一条更早的 `unreachable`。多于一条时都不关闭，恢复任务进入 `WAITING_HUMAN` |
| `restarted` | 只记录，`COMPLETED` |

`days_left` 低于 30 时，若事件文件里还没有这张证书的 `certificate_expiring`，Agent 会用 `cert list --json` 补一条。`cert list` 失败只记审计。

## 使用

```powershell
go run ./agent -once -monitor-dir .\logs\monitor -state-dir .\state\agent

go run ./agent -monitor-dir .\logs\monitor -state-dir .\state\agent
```

状态库默认是 `./state/agent/agent.db`。配置文件是 Agent 自己的 `agent.json`，不读 `fast-https.json`。文件不存在时按环境变量和默认值运行。优先级：命令行 > `agent.json` > 环境变量 > 默认值。

```json
{
  "monitor_dir": "logs/monitor",
  "state_dir": "state/agent",
  "fast_https_bin": "fast-https",
  "runtime_url": "http://127.0.0.1:9088/runtime",
  "cert_warn_days": 30,
  "model_url": "http://127.0.0.1:11434/v1",
  "model": "local"
}
```

`model_url` 留空则不调用模型。`model_key` 可以写在文件里，也可以只用环境变量 `FASTHTTPS_AGENT_MODEL_KEY`，避免把令牌提交进仓库。

```powershell
go run ./agent -once -config .\agent.json
```

查询不启动 Agent：

```powershell
fast-https agent status --json --state-dir .\state\agent
fast-https agent tasks --json
fast-https agent task get t_<event_id> --json
fast-https agent approvals --json
```

库文件不存在或没有心跳时 `agent status` 为 `unknown`，退出码 0。心跳在 30 秒内是 `online`，更旧是 `offline`。

### 安装包里的进程

deb / rpm / apk 和归档都带独立二进制 `fast-https-agent`。它和 Server、Monitor 是三个进程。Server 不启动它，它也不声明对 `fast-https.service` 的依赖。停掉 Agent 不影响业务端口和 `GET /runtime`。

安装脚本只 `daemon-reload`，不执行 `systemctl enable`。装完要自己启用：

```bash
sudo systemctl status fast-https-agent
sudo systemctl enable --now fast-https-agent
sudo systemctl stop fast-https-agent
sudo journalctl -u fast-https-agent -f
```

包内路径：

| 内容 | 路径 |
| --- | --- |
| 程序 | `/usr/bin/fast-https-agent` |
| 单元 | `fast-https-agent.service` |
| 配置 | `/etc/fast-https/agent.json` |
| 状态库 | `/var/lib/fast-https/agent` |
| Monitor 事件 | `/var/log/fast-https/monitor` |

Agent 读 Monitor 的事件文件，并用 `/usr/bin/fast-https` 的只读命令和 `GET /runtime` 采集上下文。`apt remove` 保留配置和状态库。`apt purge` 或 `rpm -e` 会删掉 `/etc/fast-https/agent.json`，状态库随 `/var/lib/fast-https` 一起清掉。升级不动这些文件。

## 实现方案

- `agent/` 只引用自己的子包、标准库和 `modernc.org/sqlite`。事件 ID 与 Monitor 的算法一致：已有 32 位十六进制就用，旧行按类型、级别、说明和快照里的 pid、`started_at` 补齐。
- 上下文写入 `agent_task.context_json`。`/runtime` 的 `schema_version` 不是 `"1"` 时记为 `unavailable`。CLI 参数必须整表命中白名单，不经过 Shell。
- `management/agentview` 用 SQLite 只读模式打开库，供 `cmd/agent.go` 查询。

## 测试

`go test ./agent/`：收件幂等、断点续读、坏行跳过、上下文白名单、证书阈值、诊断映射、注入文本不成为步骤、`recovered` 关闭对应的 `unreachable`。

`cmd/cli_agent_test.go`：库不存在、审批脱敏、任务 JSON。`tests/arch` 的 `TestAgentDoesNotImportServer` 拒绝 Agent 引用 `runtime`、`cmd`、`core`、`management`。

## 已知限制

- 支持的写动作只有人工批准后的一条 `upstream drain` 或 `upstream undrain`。批准会重算计划哈希，在同一 SQLite 事务中占用审批并更新任务，再写 operation 和摘除名单。重复批准执行中的计划只返回冲突，不接管或重放操作。验证通过后，审批 `approved` 与任务 `COMPLETED` 一起提交；若执行中断，先核对 operation 和实际名单，不要自动重试。`undrain` 后快照不是 `healthy` 时停在 `WAITING_HUMAN`。不能批准证书续期。
- 模型可选。设置 `FASTHTTPS_AGENT_MODEL_URL`（以及可选的 `FASTHTTPS_AGENT_MODEL_EXTERNAL_URL`）后，只重写诊断说明。没配置、超时，或说明里出现写命令时，仍用规则原文。策略和步骤不交给模型。
- deb / rpm / apk 带上 `fast-https-agent` 和 `fast-https-agent.service`。单元不依赖 Server。配置在 `/etc/fast-https/agent.json`，状态库在 `/var/lib/fast-https/agent`。归档包里也有这个二进制。
- 待审批可以查看。`agent approve <plan-id> --yes` 只执行计划里唯一的 `upstream drain` 或 `upstream undrain`。哈希对不上，或会摘掉最后一个地址时，名单不变。不能批准证书续期或其他写命令。
