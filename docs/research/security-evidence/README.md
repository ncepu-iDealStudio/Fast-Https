# Fast-Https WAF 本地隔离安全验证证据库

本目录归档由 `go run ./tools/wafverify --out docs/research/security-evidence` 在本地隔离回环环境中实测生成的全部原始安全证据（Fast-Https `V1.7.1`，基线 Commit `19a94bd`，验证日期 `2026-12-29`）。

## 目录索引

- `environment/env.json`：操作系统、CPU、Go 版本、Fast-Https 版本、Commit SHA 与 WAF 配置快照。
- `results/matrix.csv` / `results/matrix.json` / `results/summary.json`：60 项测试矩阵完整结果（12 类攻击 × 三模式对照 + 12 项正常业务误报集 + 12 项协议/ACL/限流/日志/配置/性能核查）。
- `logs/safe.log`：Fast-Https 真实写出的 JSON 结构化安全事件日志（验证无查询参数凭证泄露与无原始控制字符注入）。
- `logs/backend_received.jsonl`：受控模拟后端真实接收请求记录（证明 `enforce` 模式下 12/12 被拦截攻击均未穿透至后端）。
- `benchmarks/perf.csv` / `benchmarks/perf.json`：四档并发性能对照数据（`waf_disabled`、`waf_monitor_13`、`waf_enforce_6`、`waf_enforce_13`）。
- `screenshots/`：8 张基于上述真实日志与结果渲染的高清证据截图。
- `manifest.json`：全部证据文件的字节数与 SHA256 校验值。

## 一键复现

```bash
go run ./tools/wafverify --out /tmp/wafverify-repro
```
