# 1. 边界加固实测清单

对应计划：[edge-case-hardening-plan.md](../plans/edge-case-hardening-plan.md)（R-01 ~ R-13）

这份清单只列**必须真实环境执行**的验证项：单元测试覆盖不到、依赖真实配置、
真实客户端或真实证书的部分。单元测试由维护者执行，不在本文范围。

每项按「准备 → 操作 → 判定」三步，验证完在文末记录表里填结果。

## 前置准备

一台可修改配置的测试环境，站点需同时具备：

| 条件 | 用途 |
| --- | --- |
| 一个静态站点根，里面放一个大于 1 KB 的 `.txt` 和一个 `.png` | R-07 压缩验证 |
| 一个上游服务，能把收到的请求头回显（任何 echo 服务即可） | R-05 / R-06 验证 |
| 静态站点根内一个指向根外的符号链接 | R-01 验证 |
| 一张证书 + 私钥，与站点现有证书**不同** | R-03 验证 |
| 日志可检索（`fast-https logs query`） | R-10 验证 |

需要新增的配置字段（只列片段，字段位置以现有配置为准）：

```json
{
  "tls": {
    "default_certificate": "./config/cert/default.crt",
    "default_certificate_key": "./config/cert/default.key"
  }
}
```

```json
{
  "url": "/",
  "root": "./httpdoc",
  "zip": ["gzip"],
  "symlink_policy": "reject",
  "compress": { "min_length": 1024 }
}
```

```json
{
  "url": "/api",
  "proxy_pass": "http://127.0.0.1:9001",
  "preserve_host": true,
  "forwarded_for": {
    "max_hops": 3,
    "trusted_proxies": ["127.0.0.1"]
  }
}
```

## 逐项验证

### R-02 Windows 路径语义

**准备**：Windows 环境，静态站点监听可访问。

**操作**：

```powershell
curl.exe -v "http://127.0.0.1:8080/CON"
curl.exe -v "http://127.0.0.1:8080/file."
curl.exe -v "http://127.0.0.1:8080/a./b"
```

**判定**：三条全部被拒（400 或 404），**任何一条返回了文件内容都算失败**。
特别确认 `/CON` 不会读出 `CON` 设备或同名文件。

### R-01 符号链接策略 · check-at-load

**准备**：站点根内放一个指向根外目录的符号链接；`symlink_policy` 不写（走默认）。

**操作**：

```powershell
fast-https check
```

**判定**：配置校验**失败**，报错信息里包含该链接路径。若校验通过，
说明启动期扫描没生效。

### R-01 符号链接策略 · reject

**准备**：同上，配置改成 `"symlink_policy": "reject"`，正常启动。

**操作**：请求该符号链接对应的 URL，然后查日志。

```powershell
fast-https logs query --reason path_traversal
```

**判定**：响应 404；日志能按 `reject_reason` 检索到该次拒绝。

> 本项**必须在 Linux 或 macOS 执行**。Windows 创建符号链接需要额外权限，
> 单测里该用例会被 Skip。

### R-11 header 超限返回 431

**准备**：知道 `max_header_size` 的当前值（默认值以配置文档为准）。

**操作**：

```powershell
$big = "a" * 20000
curl.exe -v -H "X-Big: $big" "http://127.0.0.1:8080/"
```

**判定**：状态行是 **431 Request Header Fields Too Large**。
若仍是 400，说明 R-11 没生效；若连接被直接断开，记录实际现象。

### R-13 限额与 100-continue

**准备**：一个体积明显大于 `max_body_size` 的文件 `bigfile.bin`；
或把 `max_body_size` 调小以便测试。

**操作**：

```powershell
curl.exe -v -H "Expect: 100-continue" --data-binary "@bigfile.bin" "http://127.0.0.1:8080/upload"
```

**判定**：`-v` 输出里**不出现** `HTTP/1.1 100 Continue`，直接是 413。
出现 100 就说明早拒绝没生效，客户端会白传一遍 body。

### R-07 压缩 Content-Length

**准备**：静态站点根里放 `big.txt`（> 1 KB 且可压缩）和一个 `pic.png`。

**操作**：

```powershell
curl.exe -sI -H "Accept-Encoding: gzip" "http://127.0.0.1:8080/big.txt"
curl.exe -s -H "Accept-Encoding: gzip" -o NUL -w "%{size_download}`n" "http://127.0.0.1:8080/big.txt"
curl.exe -sI -H "Accept-Encoding: gzip" "http://127.0.0.1:8080/pic.png"
```

**判定**：

1. `big.txt` 的 `Content-Length` 必须**等于**第二条命令的 `size_download`；
2. `big.txt` 小于 `min_length` 时**不带** `Content-Encoding`；
3. `pic.png` **不带** `Content-Encoding`（默认跳过已压缩类型）。

第一条是本次修复的核心，修复前这里写的是原始文件大小。

### R-05 X-Forwarded-For 策略

**准备**：上游 echo 服务，记录收到的 `X-Forwarded-For`。

**操作**：

```powershell
curl.exe -H "X-Forwarded-For: 1.2.3.4" "http://127.0.0.1:8080/api/echo"
```

**判定**：

| 场景 | 上游应看到 |
| --- | --- |
| 客户端自带伪造 XFF，来源**不在** `trusted_proxies` | 只有真实客户端地址，`1.2.3.4` 被丢弃 |
| 来源**在** `trusted_proxies` | `1.2.3.4, <真实地址>` 追加 |
| 链路跳数已达 `max_hops` | 不再追加，日志出现 `xff_max_hops` |

### R-06 hop-by-hop 头剥离

**准备**：同上，上游 echo 服务要能列出全部请求头。

**操作**：

```powershell
curl.exe -H "Connection: X-Hop" -H "X-Hop: 1" -H "TE: trailers" `
  -H "Proxy-Authorization: Basic Zm9vOmJhcg==" "http://127.0.0.1:8080/api/echo"
```

**判定**：上游**收不到** `Connection`、`X-Hop`、`TE`、`Proxy-Authorization`。
`X-Hop` 是最关键的一条——它由 `Connection` 点名，必须一并剥离。

另需确认 WebSocket 未被误伤：客户端发起 Upgrade 握手，应能正常建立。

### R-03 默认证书 + R-10 日志可检索

**准备**：`tls.default_certificate` / `default_certificate_key` 指向一张
与站点现有证书**不同**的证书。

**操作**：

```powershell
openssl s_client -connect 127.0.0.1:443 -servername unknown.example.com 2>&1 | Select-String "subject="
```

**判定**：返回的是**默认证书**的主体。未配置默认证书时应回落列表第一张，
且日志出现 `unknown_sni`。两种情况都要各测一次，用来区分两种兜底路径。

## 执行记录

| 项 | 平台 | 结果 | 备注 |
| --- | --- | --- | --- |
| R-02 Windows 路径语义 | Windows | 待填 | |
| R-01 check-at-load | 任意 | 待填 | |
| R-01 reject | Linux / macOS | 待填 | Windows 会 Skip |
| R-11 431 | 任意 | 待填 | |
| R-13 100-continue | 任意 | 待填 | |
| R-07 压缩长度 | 任意 | 待填 | 核心回归项 |
| R-05 XFF | 任意 | 待填 | 三种场景分开记 |
| R-06 hop-by-hop | 任意 | 待填 | 含 WebSocket 回归 |
| R-03 默认证书 | 任意 | 待填 | 配置/未配置各一次 |

## 已知未覆盖

| 项 | 说明 |
| --- | --- |
| R-03 `default_certificate` | 无单元测试，只靠本清单第 9 项验证 |
| R-04 多证书按客户端能力选择 | 无单元测试，需两个不同算法的证书做同域名配置 |
| R-08 `resetEventState` | 无独立单测，靠 keep-alive 连续请求间接观察 |
| R-09 并发 reload | 无单元测试，需并发触发 10 次 reload 观察是否错乱 |

记录完结果后同步到 [4-edge-case-coverage.md](../../test/4-edge-case-coverage.md)。
