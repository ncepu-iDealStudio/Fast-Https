# 性能基线与 PGO 对照

这里的工具使用 Go 标准库启动真实 `fast-https` 二进制和临时上游，不依赖 wrk、hey、goleak，也不修改仓库内的 `config/fast-https.json`。每次运行在系统临时目录创建独立配置、静态站点、日志和上游服务。

## 端到端场景

先构建被测二进制：

```powershell
New-Item -ItemType Directory -Force .\.perf | Out-Null
go build -o .\.perf\fast-https.exe .
```

运行静态、代理和混合场景：

```powershell
go run ./tests/perf -binary .\.perf\fast-https.exe -scenario all -duration 10s -warmup 1s -concurrency 16 -out .\.perf\baseline.json
```

Linux/macOS 对应命令：

```bash
mkdir -p .perf
go build -o .perf/fast-https .
go run ./tests/perf -binary .perf/fast-https -scenario all -duration 10s -warmup 1s -concurrency 16 -out .perf/baseline.json
```

场景定义：

| 场景 | 请求 | 验证 |
| --- | --- | --- |
| `static` | `GET /index.html` | HTTP 200，响应完整读取 |
| `proxy` | `GET /api/health` | 经真实代理到临时上游，HTTP 200 |
| `mixed` | 静态与代理交替 | 两条路径均为 HTTP 200 |

报告包含请求数、错误数、QPS、P50/P99、二进制大小、Go 版本和平台。任何请求错误都会让命令最终非零退出。

## 长稳与 goroutine 回落

测试在独立 Go 测试进程内启动真实服务，以禁用 keep-alive 的客户端完成 1000 次静态/代理混合请求。基线在监听已就绪后采集；结束后要求 goroutine 数回到基线 ±5，并连续三次采样稳定。

```powershell
$env:FASTHTTPS_PERF_LONG_RUN = "1"
go test -race ./tests/perf -run '^TestGoroutineStability$' -count=1 -v
Remove-Item Env:FASTHTTPS_PERF_LONG_RUN
```

```bash
FASTHTTPS_PERF_LONG_RUN=1 go test -race ./tests/perf -run '^TestGoroutineStability$' -count=1 -v
```

未设置门控变量时该测试跳过，不拖慢普通 `go test ./...`。

## PGO 对照

Windows PowerShell：

```powershell
.\tests\perf\pgo.ps1
```

Linux/macOS：

```bash
DURATION=10s CONCURRENCY=16 bash tests/perf/pgo.sh
```

脚本执行以下步骤：

1. 构建普通二进制。
2. 对 `runtime/request` 运行基准，保存 allocs/op 和 CPU/内存 profile。
3. 使用同一份 CPU profile 构建 PGO 二进制。
4. 对两个二进制运行完全相同的 static/proxy/mixed 场景。
5. 以各场景 QPS 比值的几何平均计算收益，避免高吞吐场景掩盖其他场景。
6. 只有 QPS 收益至少 3% 且二进制增幅不超过 5% 时，报告才将 `recommend_pgo` 标为 true。

默认产物位于 `.perf/`：

- `request-bench.txt`：基准与 allocs/op；
- `request-cpu.pprof` / `request-mem.pprof`：剖析数据；
- `baseline.json` / `pgo.json`：原始端到端结果；
- `comparison.json`：QPS、P99、体积和采用建议。

脚本不会自动写入仓库根目录的 `default.pgo`。只有实测达标、人工复核后才复制 profile；未达标时保留报告作为不采用结论。

## 基线记录

机器信息和数值必须由实际执行者填写，不预置虚假数据：

| 项目 | 实测值 |
| --- | --- |
| 日期 | 待实测 |
| OS / CPU / 内存 | 待实测 |
| Go 版本 | 待实测 |
| 二进制提交 | 待实测 |
| static QPS / P50 / P99 | 待实测 |
| proxy QPS / P50 / P99 | 待实测 |
| mixed QPS / P50 / P99 | 待实测 |
| goroutine 基线 → 结束后 | 待实测 |
| 普通 / PGO 二进制大小 | 待实测 |
| PGO 结论 | 待实测 |
