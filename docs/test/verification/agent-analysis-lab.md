# 任务 6C 辅助分析回放

2026-12-23 在 Windows 开发机上验证，基线为 `ccd4b5a`。规则分类符合全部 12 项预期。向指定的 OpenAI 兼容服务请求 `qwen4-35b-a3b` 分析 10 项，10 项都通过结构校验，首选原因与预设假设一致 8 项。另有 2 项按规则跳过。

## 方法与结果

用 [固定样本](../../../agent/analysis_replay_test.go) 重建采集失败、进程、探针、5xx 和证书场景。事先分别标注规则分类与希望优先排查的原因。模型可见规则分类和脱敏证据，无法看到参考答案。两个 5xx 案例均为窗口内 120 个请求、12 个 5xx，复查时的上游信号不同。

| 场景 | 规则分类 | 参考首选 | 模型首选 | 耗时（毫秒） |
|---|---|---|---|---:|
| 管理接口失联，业务探针正常 | management_unavailable | management_path | management_path | 587 |
| 同一进程存活，业务探针持续失败 | hang_suspected | resource_pressure | resource_pressure | 512 |
| 探针内容不符 | probe_invalid | probe_config | probe_config | 521 |
| 意图未知且缺少 PID 文件 | unavailable_unknown | undetermined | **process_exit** | 495 |
| 应运行且连续缺少 PID 文件 | process_missing | process_exit | process_exit | 491 |
| 采集返回错误格式 | monitor_fault | monitor_protocol | monitor_protocol | 470 |
| 一个上游网络不健康 | http_5xx_spike | upstream_network | **upstream_http** | 536 |
| 网络健康，上游返回 503 | http_5xx_spike | upstream_http | upstream_http | 474 |
| 证书将到期 | certificate_expiring | certificate_expiry | certificate_expiry | 460 |
| 证书读取失败 | certificate_read_error | certificate_read | certificate_read | 526 |
| 计划维护 | planned_stop | 跳过 | 跳过 | — |
| 短暂采集错误 | collection_warning | 跳过 | 跳过 | — |

最终回放用时 5.08 秒。此前在 5 秒和 30 秒预算下遇到超时，单独的短请求曾耗时约 52 秒。最终将后台分析的总预算设为 90 秒，要求 JSON 输出、温度为 0、生成上限为 256 个 token，并对 Qwen 请求关闭思考模式。两次测试时段不同，无法把耗时变化归因于单一参数。

首轮发现的两处分歧，在补充信号定义后仍然存在。缺少 PID 文件不能排除计划停机，需要核对运行意图和托管器记录。复查时网络不健康也不能证明事发时有应用响应，应分开检查连接和 HTTP 记录。两例均保留规则结论。模型只提出假设，未参与分级、阈值选择、告警内容、重启或审批。

样本是根据实验场景重建的合成输入。首选一致率只反映这组样本上的排序，不能推算生产故障定位准确率。规则分类已作为输入，且提示语调整与验证使用了同一批样本。后续若评估增益，应另取独立样本，核对真实根因和排查建议的有效性。

## 复现与隔离

普通测试使用本地模拟接口，不会请求校园模型。以下命令分别验证规则、模型路由、CLI 和离线回放。

```powershell
go test ./agent ./agent/model ./cmd -run 'TestAnalysis|TestAgentTaskAnalysis' -count=1
go test ./agent -run '^TestAnalysisLabeledReplay$' -count=1 -v
```

真实回放需显式传入 `-analysis-live`。在隔离进程中提供 `FASTHTTPS_AGENT_MODEL_URL`、`FASTHTTPS_AGENT_MODEL` 和服务要求的 `FASTHTTPS_AGENT_MODEL_KEY`。建议使用 HTTPS。不要将密钥放进命令行、配置示例或测试输出。

```powershell
go test ./agent -run '^TestAnalysisLabeledReplay$' -count=1 -v -timeout 20m -args -analysis-live
```

测试分别统计分类通过数、跳过数、请求数、结构有效数和首选匹配数。标签分歧会打印出来，模型请求失败或结构无效会使真实回放失败。测试不读取现场事件、日志或机器人凭据，不发送群消息。

本地回归覆盖了旧库查询、输入脱敏、非法字段与重复键、备用模型、审批记录不变、调用失败时首次告警仍在队列、单次运行心跳、分析期间任务关闭以及中断清理。配置与查看方式见 [Agent 使用说明](../../feature/22-ai-agent.md)。本次未部署到生产环境。
