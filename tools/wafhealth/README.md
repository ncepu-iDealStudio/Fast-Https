# WAF 本地健康摘要（开发工具）

从**测试或授权环境已导出**的原始 `/runtime` JSON（schema 1）读取一个快照，打印允许字段列表中的状态和计数。不读取日志或请求、不会访问网络或写配置，不安装进 Fast-Https 主程序或桌面端。不支持 `runtime status --json` 的 CLI 封套。

```sh
go run ./tools/wafhealth < runtime.json
```

`disabled` 表示明确关闭，`observe_only` 表示当前 monitor 不阻断，`enforcing` 只表示快照中的模式，`unknown` 表示状态字段缺失或相互矛盾。退出 0 不表示防护健康；无效 JSON、未知 schema、超过 1 MiB（含空白）的输入退出 1。输入只应来自可信的快照生产者；该工具不验证来源身份。计数按进程累计，切换模式不会清零。一次快照不能估算误报、拦截率或依赖漏洞。工具不触发自检或自动调参。

本地用合成样本验证，无须启动服务：
```sh
printf '%s\n' '{"schema_version":"1","waf":{"enabled":true,"mode":"monitor","inspected_total":4,"blocked_total":0,"monitored_total":2,"exclusions_count":1}}' | go run ./tools/wafhealth
```
