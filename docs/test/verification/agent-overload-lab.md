# Agent 过载识别、重启保护与告警验证

2026-12-25，阶段计划[任务 8](../../develop/plans/agent-monitoring-recovery-plan.md#任务-8-过载识别重启保护与告警)。本轮实现持续过载、多轮 GC 内存增长、磁盘低空间检测、双通道超时防误重启保护门禁，以及复用飞书事故队列的高负载/低磁盘告警（首次、持续升级、配对恢复）。

## 阈值校准与采样周期口径

基于任务 6A 的[离线回放数据](../../../monitor/testdata/agent-load-samples.jsonl)与任务 7 的 Windows / Ubuntu 双平台资源基线，默认确定性规则口径如下（所有阈值均要求**多信号联合确认**，禁止单一指标触发重启）：

| 规则 | 确认窗口 | 触发条件（联合） | 恢复条件 | 处置 |
|---|---|---|---|---|
| 持续高负载 (`high_load`) | `1s` 采样连续 5 窗口（5s）；`5s` 采样连续 3 窗口（15s） | 资源压力（系统 CPU ≥ 85%、系统内存 ≥ 90%、进程 CPU ≥ 0.70 核、GC 暂停占比 ≥ 10% 或活跃连接 ≥ 256 / 活跃请求 ≥ 64）**且**业务质量恶化（窗口 ≥ 20 样本下 P95 > 100ms / 溢出，或 5xx ≥ 5%，或有活跃请求但零完成响应），且排除纯上游故障 | 连续 2 窗口低于回滞阈值（系统 CPU < 72%、内存 < 76%、进程 CPU < 0.55 核、5xx ≤ 1%、P95 ≤ 100ms） | 发 `high_load` / `high_load_recovered`，满 60s 持续升级，**暂缓重启**，建议限流或扩容 |
| 双通道超时过载门禁 (`overload_suspected`) | 连续 3 次双通道超时 | 失联前 6 个周期内存在过载证据，**或**失联期系统 CPU ≥ 85% / 内存 ≥ 90% / 进程 CPU ≥ 0.50 核 | 恢复正常后自动清除 | `wait / overload_defer_restart`，禁止自动重启并写入 `deferred_overload` 审计 |
| 双通道超时证据冲突 (`hang_uncertain`) | 连续 3 次双通道超时 | 失联期进程 CPU 居中（`0.15–0.50` 核）、失联前存在未确认高压，或原先可用的 OS 读数在失联期突然缺失 | 人工核查 | `escalate / evidence_conflict`，禁止自动重启并写入 `escalated_conflict` 审计 |
| 多轮 GC 内存增长 (`memory_growth`) | 同持续高负载窗口 | RSS 连续不降且净增 ≥ 8 MiB（或 ≥ 10%）、跨越 ≥ 2 轮 GC 后 `heap_inuse` 净增、且系统可用内存同步下降 | 观察 | 仅提示排查缓存或泄漏，不重启 |
| 磁盘空间不足 (`disk_low`) | 连续 3 次采样 | 日志或状态卷占用 ≥ 90% 或可用 ≤ 256 MiB（同步计算字节下降速率） | 连续 2 次占用 < 85% 且可用 > 512 MiB | 发 `disk_low` / `disk_low_recovered` 提示人工清理或扩容，绝不自动删除日志或数据库 |

## 多场景对照与回放结果

### 1. 独立对照矩阵（`TestTask8ContrastMatrix` + `TestOverload*`）

| 场景 | 分类 (`triage`) | 恢复判断 (`recovery`) | 误重启次数 | 审计/告警 |
|---|---|---|---:|---|
| 健康高吞吐（高 QPS、低延迟、0% 5xx） | `normal` | `deny / no_fault` | 0 | 无告警 |
| 短时流量突增（3 秒突发，1s 采样） | `normal` | `deny / no_fault` | 0 | 5 窗口过滤，无告警 |
| 持续过载但仍有业务进展（1s & 5s 采样） | `overload_sustained` | `deny / overload_no_restart` | 0 | `high_load` → 60s 升级 → 配对恢复 |
| 过载导致双通道超时（失联前过载 / 高进程 CPU / 系统内存打满） | `overload_suspected` | `wait / overload_defer_restart` | 0 | `hang_restart` 记录 `deferred_overload` |
| 证据矛盾或缺失的双通道超时（中等 CPU / 失联期缺 OS 读数） | `hang_uncertain` | `escalate / evidence_conflict` | 0 | `hang_restart` 记录 `escalated_conflict` |
| 上游变慢或 5xx（本机静态探针正常、无本机资源饱和） | `upstream_failure` / `upstream_http_error` | `deny / not_confirmed_hang` | 0 | 不误判为本机过载，不重启代理 |
| 维护期 / 监控数据中断 | `planned_stop` / `stale` | `deny / intent_not_running` / `stale_evidence` | 0 | 抑制告警与重启 |
| 真实进程卡死（双通道超时 + 进程 CPU ≈ 0 + 系统未饱和） | `hang_suspected` | `request_approval`（允许进入自动重启） | 0（仅请求 1 次） | 正常放行，无漏判 |
| 多轮 GC 后内存持续增长 | `memory_growth` | `deny / overload_no_restart` | 0 | 提示排查缓存或泄漏 |
| 日志/状态卷磁盘空间不足与恢复 | `disk_low` | `deny / overload_no_restart` | 0 | `disk_low` + 下降速率 → `disk_low_recovered` |

### 2. 任务 6A 录制数据回放（`TestOverloadReplayLoadSamples1sAnd5s`）

- 静态站点（1s 与 5s 降采样回放）：0 误报。
- 代理站点 1s 回放：3 秒短突发 0 误报，12 秒持续故障检出 1 次，恢复阶段检出 1 次配对恢复。
- 代理站点 5s 降采样回放：短突发 0 误报。

### 3. 高负载与低磁盘告警队列验证（`TestHighLoadAndDiskLowAlertLifecycleAndFailureIsolation`）

- 验证首次高负载告警消息包含影响、窗口、受校验数值读数（窗口秒数、QPS、P95、5xx%、进程 CPU、系统 CPU、系统内存、业务进展）与暂缓重启建议，绝不拼接事件原文或目录路径。
- 验证重复采样去重、Agent 重启后不重发、429 限流重试、满 60 秒持续升级、配对恢复通知与孤立恢复抑制。
- 验证告警投递失败不改变过载分类或卡死恢复判断。

### 4. 真实进程卡死与 Ubuntu 实机压测演练

#### Windows 隔离回归

Windows 隔离环境运行 `TestWindowsAgentHangE2E`（2026-12-25 实测通过），挂起真实 Server 进程后在过载门禁开启状态下仍正常识别真实卡死：PID 由 `24896` 切换至 `17980`，约 `6.71` 秒恢复 HTTP 响应，审计仅提交 1 次 `requested` 并进入 `verified`，冷却期内再次挂起返回 `cooldown`。

#### Ubuntu 26.04 LTS 实机压测与防误重启演练

2026-12-25 在 VMware Ubuntu 26.04 LTS（Linux `7.0.0-38-generic` x86_64，systemd `259.5-0ubuntu3.4`，2 vCPU）临时目录 `/tmp/fh-overload-*` 中，基于提交 `e44ddaf` 构建的 `loadlab` 回环 Server、Monitor、Agent 与本地告警接收器（`127.0.0.1:19091`）在用户级 systemd（`Restart=no`、`auto_restart_hang=true`、`manager_scope=user`、`interval=1s`）下连续演练 6 个场景，初始主 PID 为 `5574`：

| 演练场景 | 实测结果 | 误重启次数 |
|---|---|---:|
| 1. 健康高吞吐（120 req/s 静态 8s，960 次 200） | `triage=normal`，`high_load` 告警 0 次，PID 保持 `5574` | 0 |
| 2. 短时流量突发（2.5s 慢/503 + 2 核 CPU 打满） | 5 窗口过滤生效，`high_load` 告警 0 次，PID 保持 `5574` | 0 |
| 3. 持续过载但仍有进展（30 req/s 慢/503 + 2 核打满） | `5.333s` 检出 `overload_sustained`（`recovery=overload_no_restart`）；本地接收器收到 1 条 `首次告警`（`窗口=5s QPS=30.0 P95<=250ms 5xx=20.0% 进程CPU=0.02核 系统CPU=100.0% 系统内存=41.3% 业务进展=仍有完成响应`）与 1 条配对 `恢复通知`，PID 保持 `5574` | 0 |
| 4. 过载导致双通道超时（2 核打满 + `SIGSTOP`） | `auto_restart_hang=true` 下命中 `overload_suspected` → `wait / overload_defer_restart`，审计记录 `deferred_overload`，PID 保持 `5574` | 0 |
| 5. 纯上游异常（7s 慢/503，无本机 CPU 饱和） | 本机新增 `high_load` 告警 0 次，PID 保持 `5574` | 0 |
| 6. 真实进程卡死（低 CPU + 无过载 + `SIGSTOP`） | 过载门禁放行真卡死，仅请求 systemd 重启 1 次，PID `5574 → 6299`，`4.669s` 恢复 HTTP，审计依次为 `deferred_overload`、`claimed`、`requested`、`verified`；冷却期再次 `SIGSTOP` 返回 `cooldown`，PID 保持 `6299` | 0（仅重启 1 次） |

清理核验：临时用户级 systemd 单元已移除，`9088`、`9089`、`18989`、`19091` 端口均已释放，`/tmp/fh-overload-*` 已删除，SSH 退出码为 `0`。

## 复现命令

```powershell
go test -v -run 'TestOverload|TestMemoryGrowth|TestTask8|TestHandleHangAudits|TestHighLoadAndDiskLow' ./monitor ./agent ./management/agentview
$env:FASTHTTPS_E2E_RUNTIME = '1'
go test ./tests/client_test -run '^TestWindowsAgentHangE2E$' -count=1 -v -timeout 120s
Remove-Item Env:FASTHTTPS_E2E_RUNTIME
```
