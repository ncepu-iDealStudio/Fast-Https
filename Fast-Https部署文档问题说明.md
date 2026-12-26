# Fast-Https 部署文档问题说明

复核日期：2026-12-24

测试方式：严格按文档原文操作，在全新的可写临时目录中分别使用 Fast-Https v1.7.0 与 Fast-Https v1.7.1（Windows 发布包）复现。全程未修改任何飞书文档。

说明：CLI 教程面向 Linux v1.7.0，GUI 教程面向 Windows v1.7.1。本次在 Windows 上用对应版本验证，下列问题均为配置与命令层面的确定性结果，与操作系统无关；真实公网 ACME 签发因缺少公网域名和 DNS 环境未验证。

拆出说明：原清单中的问题 1（localhost:80 冲突）、问题 2（HTTPS 站点未写证书路径）、问题 3（缓存命令与配置不匹配）、问题 5（功能介绍示例 JSON 校验失败）已单独拆分到桌面文档《Fast-Https问题原因与解决方法.md》（D:\Desktop\Fast-Https问题原因与解决方法.md），其中逐条写明了现象、产生原因和解决方法。本文件只保留其余问题，编号沿用原清单。

---

## 一、问题总览

本次清单保留 3 类问题、4 个具体缺陷（原编号 4、6-1、6-2）：

问题 4，ACME 非交互命令不能一键启用，严重程度中高，影响 v1.7.0 和 v1.7.1，表现为配置虽然写入了，但 ACME 仍是关闭状态，v1.7.1 还缺少 --yes。

问题 6-1，cert check 域名 的位置参数写法报错，严重程度低，影响 v1.7.1，表现为 unknown command。

问题 6-2，首次部署先 service reload 再 start 报错，严重程度低，影响 v1.7.0，表现为 service is not running。

建议修复优先级：问题 4 为 P1，问题 6 为 P3。

---

## 二、问题详情

### 问题 4：ACME 非交互命令不能一键启用

文档位置：

《ACME 证书自动化配置（CLI）》“如果希望在脚本或无人值守环境中一键配置”，链接：https://z4a5m1v2zb.feishu.cn/wiki/FFWew8ZhTiwlWSkNPavcOJpJnMe

《ACME 证书自动化配置（GUI）》“方式二：一条命令”，链接：https://z4a5m1v2zb.feishu.cn/wiki/MQRew3ZWfitTGpkz7epcf3xsnpg

文档原文：

```text
# 非交互方式一键启用并配置 ACME 自动签发
fast-https.exe acme setup --email ops@example.com --non-interactive
fast-https.exe acme show
fast-https.exe service reload
```

实际结果（v1.7.0）：

```powershell
.\fast-https.exe acme setup --email ops@example.com --non-interactive
```

输出与退出码：

```text
acme 配置已写入 ./config/fast-https.json
ACME 未启用，服务继续使用自签证书。
SETUP_EXIT=0
```

写入的配置：

```json
"acme": {
  "enabled": false,
  "email": "ops@example.com",
  "staging": false,
  "challenge": ["auto"],
  "renew_before_days": 30,
  "fallback_self_signed": true,
  "storage": "...\\config\\cert\\acme",
  "cas": [
    { "name": "letsencrypt", "directory": "https://acme-v02.api.letsencrypt.org/directory" }
  ]
}
```

acme show 输出：

```text
状态：关闭
邮箱：ops@example.com
将申请的域名：(无)
跳过 localhost：not a public domain name
```

实际结果（v1.7.1）：同一条文档命令直接失败：

```text
Error: fast-https acme setup 需要显式 --yes；可先用 --dry-run 预览
```

退出码为 2。加上 --yes 后可写入，但输出仍是“ACME 未启用，服务继续使用自签证书。”，acme show 仍显示“状态：关闭”。

影响：用户按“方式二：一条命令”操作后以为 ACME 已启用，但服务继续使用自签证书，公网访问仍会证书告警；v1.7.1 更是第一步就直接报错。

修复建议：

文档方面，明确 acme setup 只写入配置且默认 enabled=false，并给出真正启用的步骤（任选其一）。

第一步方式，运行交互向导 fast-https acme，在“启用开关”处选择启用。

第二步方式，编辑主配置，把 acme.enabled 改为 true，或者由程序为 acme setup 增加 --enable 且默认 enabled=true。

第三步方式，v1.7.1 的 acme setup 命令补上 --yes。

验证必须看到 acme show 的“状态：启用”，且“将申请的域名”中出现目标公网域名。

程序方面（建议），既然 acme setup --non-interactive 定位为“一键启用”，默认写入 enabled=true；--yes 与 v1.7.0 的行为保持版本一致，或者在文档显著标注 v1.7.1 必填。

---

### 问题 6-1：cert check 域名 的位置参数写法报错

文档位置：

《GUI 证书总览》“看当前证书状态”，链接：https://z4a5m1v2zb.feishu.cn/wiki/QCuQwKL7yi7ncEk2OvmcviLfnjh

《配置SSL自签名证书（GUI）》“验证”，链接：https://z4a5m1v2zb.feishu.cn/wiki/MF3RwXvQDickH9kayGSc3fHFnnd

文档命令：

```bat
fast-https.exe cert list
fast-https.exe cert check demo.local
fast-https.exe cert check localhost
```

实际结果（v1.7.1）：

```text
Error: unknown command "localhost" for "fast-https cert check"
```

退出码为 2。正确写法需要带 --domain：

```powershell
.\fast-https.exe cert check --domain localhost
# domain: localhost
# status: missing
# passed: false
# 退出码 0（无证书时也用数据字段表示失败）
```

修复建议：文档统一改为 cert check --domain 域名；程序也可兼容位置参数，并在报错中提示正确用法。

### 问题 6-2：首次部署先 service reload 再 start 报错

文档位置：

《配置网站重定向功能（CLI 命令行）》第 1 节：保存配置后执行 ./fast-https service reload，随后才执行 FASTHTTPS_FOREGROUND=1 ./fast-https start。链接：https://z4a5m1v2zb.feishu.cn/wiki/AzqIwvovRiLdHukoQF9c2Pn3nEg

同类写法也见于 GUI 自签证书“方式三”、GUI ACME“方式二”等服务未启动时先 service reload 的步骤。

实际结果（v1.7.0，服务未运行）：

```powershell
.\fast-https.exe service reload
# Error: service is not running
# 退出码 4
```

对照：fast-https reload（不带 service）在服务未运行时输出 fast-https is not running, nothing to reload (config ok)，退出码为 0，不会阻断首次部署。

影响：用户照重定向 CLI 教程在首次部署时先执行 service reload，会直接看到报错，误以为配置有问题。

修复建议：

文档方面，把 service reload 移到 start 之后；或者明确写“首次部署只需 start，修改已有运行中服务才执行 service reload 或 reload”。

程序方面（可选），service reload 在服务未运行时给出与 reload 相同的友好提示并成功退出。

---

## 三、复核后撤销或更正的说法

之前说法一：“全局限流实测返回 000，文档写 429 不符”。

复核结论：撤销。v1.7.1 实测连续 6 次请求返回 200、200、429、429、429、429，logs/safe.log 记录 rule 为 servers_limit.limit，与《配置限流与访问控制（CLI）》一致。000 是 v1.7.0 的行为差异，而该文档标注版本为 V1.7.1，不列为文档问题。文档链接：https://z4a5m1v2zb.feishu.cn/wiki/EAK0woygci2Er2k3gpkcPWzqnzf

之前说法二：“ACME 文档使用了不存在的命令（site update --acme、acme setup --enabled、acme request/list 等）”。

复核结论：更正。复核文档原文只使用了 acme、acme setup --email ... --non-interactive、acme show、cert list，这些命令均存在。真正的问题是问题 4：非交互 acme setup 不启用 ACME，且 v1.7.1 缺 --yes。

---

## 四、文档版本记录（复核时）

配置发布本地静态站点（GUI），revision 27。

配置SSL自签名证书（GUI），revision 22。

配置SSL自签名证书（CLI），revision 16。

GUI 证书总览，revision 13。

配置反向代理缓存（CLI），revision 9。

配置反向代理缓存（GUI），revision 11。

ACME 证书自动化配置（CLI），revision 126。

ACME 证书自动化配置（GUI），revision 25。

HTTPS 与证书 · 功能介绍，revision 52。

反向代理 · 功能介绍，revision 66。

配置网站重定向功能（CLI），revision 24。

配置限流与访问控制（CLI），revision 24。

---

## 五、建议的文档修改顺序

优先级 P1，问题 4：ACME 方式二补 --yes（v1.7.1），并增加“启用”步骤与 acme show 状态为“启用”的验收标准。

优先级 P3，问题 6：命令改为 cert check --domain 域名；首次部署流程去掉前置 service reload。

问题 1、2、3、5 的修改顺序见桌面文档《Fast-Https问题原因与解决方法.md》。
