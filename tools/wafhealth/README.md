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

## 离线复核一条已保存的 JSONL 事件

    go run ./tools/wafhealth --request-id "$ID" < safe.log

新增模式只读标准输入（16 MiB 上限，单行小于 64 KiB），匹配唯一的 kind=safe 记录。输出固定裁决、总分、已知检测器、文档复核标记与前窗抑制数。不回显 ID、路径、IP、正文或未知字段。总分不是单项分数；文档复核时为初检分。缺失、重复或输入损坏时非零退出，查无记录不代表放行。部分前置事件没有 ID，无法按 ID 关联。原快照模式增加两个可选累计字段：log_quota_suppressed_total（已有键配额）和 log_capacity_suppressed_total（未接纳新键），均不表示请求被阻断。
