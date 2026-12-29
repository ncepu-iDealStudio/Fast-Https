# tools/wafverify — 本地隔离 WAF 安全验证与证据采集工具

本工具仅在本地回环（`127.0.0.1` 随机端口）启动受控模拟后端与 Fast-Https 监听实例，不访问外部网络、不改动线上配置，用于安全开发人员自测与测试团队独立验收复现。

## 使用方法

```bash
go run ./tools/wafverify --out docs/research/security-evidence
```

快速模式（跳过并发性能压测）：

```bash
go run ./tools/wafverify --out /tmp/waf-check --skip-perf
```

## 输出目录结构

- `environment/env.json`：运行环境、Fast-Https 版本、Commit SHA 与配置快照
- `results/matrix.csv`、`results/matrix.json`、`results/summary.json`：全量测试矩阵、三模式对照与检测率/误报率统计
- `logs/safe.log`、`logs/backend_received.jsonl`：Fast-Https 原始安全日志与模拟后端请求接收记录
- `benchmarks/perf.csv`、`benchmarks/perf.json`：四档并发性能对照结果
- `manifest.json`：全部证据文件的字节数与 SHA256 校验清单
