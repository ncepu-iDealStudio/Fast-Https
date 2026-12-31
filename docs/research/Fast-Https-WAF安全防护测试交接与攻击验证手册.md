# Fast-Https WAF 安全防护测试交接与攻击验证手册

| 文档属性 | 内容 |
| :--- | :--- |
| 文档标题 | Fast-Https WAF 安全防护测试交接与攻击验证手册 |
| 编写作者 | 马曦晨（GoLang-King） |
| 所属项目 | Fast-Https |
| 文档版本 | `v2.0` |
| 更新日期 | `2026-12-29` |
| 测试基线 | `V1.7.1 (f9fc088)`（自测证据快照 Commit：`19a94bd`） |
| 适用对象 | 独立安全测试工程师、QA 验收工程师、首次接触 Fast-Https 的新成员 |

---

## 交接定位与状态声明

本手册用于将 Fast-Https 内置 Web 应用防火墙（WAF）及配套安全防护能力的验证方法、无害化回归样本、截图规范与反馈模板完整交接给测试团队。请务必严格区分以下两个阶段：

1. **开发人员自测阶段（已完成）**：由安全开发负责人马曦晨（GoLang-King）在本地隔离回环环境中通过 `tools/wafverify` 完成全量自测，原始日志、CSV/JSON 矩阵、性能对照与参考截图已归档于 [`docs/research/security-evidence/`](./security-evidence/README.md)。
2. **测试人员独立验收阶段（待执行）**：**截至本手册发布之日，测试团队尚未开展独立验收**。开发人员自测证据仅作为环境对照与截图格式参考，**不得替代测试人员的独立复现与签收**。测试人员必须在本地独立运行验证环境、逐项核对结果，并按第 4 章规范提交本人实测截图与第 5 章反馈表。

> [!IMPORTANT]
> **合规与授权边界声明**：本手册中涉及的全部攻击检测样本均为公开、无害化的回归验证语料，仅用于验证 Fast-Https 在本地回环地址（`127.0.0.1`）受控模拟后端前的识别与阻断行为。**严禁对任何生产环境、线上业务或未获明确书面授权的外部网站执行测试或重放样本。**

---

## 第 1 章 新手入门与核心概念速览

### 1.1 什么是 WAF（Web 应用防火墙）

WAF（Web Application Firewall）位于客户端与后端业务服务之间，负责在 HTTP/HTTPS 请求到达后端之前，对请求行、URL 查询参数、请求头、Cookie 与请求体进行实时解析与规则检测。一旦发现 SQL 注入、XSS、路径穿越、命令注入、SSRF 等常见攻击特征，WAF 可在代理转发之前直接阻断请求并返回 `HTTP 403`，从而保护后端接口免受攻击载荷穿透。

在 Fast-Https 中，WAF 引擎内置于请求处理管线（`modules/appfirewall`），无需额外安装第三方代理软件即可启用，并默认提供 13 类检测器：
`sqli`、`xss`、`lfi`、`cmdi`、`xxe`、`ssrf`、`ssti`、`nosqli`、`smuggling`、`openredirect`、`graphql`、`crlf`、`ldapi`。

### 1.2 HTTP 请求如何流经 Fast-Https

当客户端向 Fast-Https 发起一次 HTTP 请求时，请求会按以下顺序经过核心防护节点：

```mermaid
flowchart LR
    C["客户端 / curl / wafverify"] --> L["Fast-Https 监听层 (HTTP/1.1 / HTTP/2)"]
    L --> P["协议合法性校验 (如 TE+CL 走私拒绝 400)"]
    P --> A["访问控制与限流 (IP 黑名单 / 可信代理 / 计数限流)"]
    A --> W["WAF 检测引擎 (disabled / monitor / enforce)"]
    W -->|"enforce 命中且得分 >= 阻断阈值"| B403["返回 HTTP 403 并写入 logs/safe.log"]
    W -->|"disabled 或 monitor 或未命中"| UP["转发至受控模拟后端 / 静态目录"]
    UP -->|"monitor 命中"| LOG["放行请求并返回 HTTP 200，同时写入 logs/safe.log"]
    UP -->|"正常放行"| OK["返回 HTTP 200 并记录后端接收日志"]
```

### 1.3 为什么需要 `disabled` / `monitor` / `enforce` 三模式对照

单独在拦截模式下看到一个 `HTTP 403`，并不能证明是 WAF 规则生效（例如路由配置错误、权限拦截或后端本身返回 403 都会导致同样现象）。因此，Fast-Https 安全验证要求对核心攻击用例执行严格的三模式对照：

| WAF 模式 | 英文含义 | 预期行为 | 验证价值 |
| :--- | :--- | :--- | :--- |
| `disabled` | 关闭模式 | 不执行 WAF 规则；攻击样本直接透传到模拟后端，返回 `HTTP 200`，不写入 WAF 日志 | 证明“关闭 WAF 时测试链路通畅、样本确实能到达后端”，排除路由或网络故障干扰 |
| `monitor` | 监控模式（仅审计） | 执行全部检测规则并记录命中日志（`event_type: "waf_monitor"`、`blocked: false`），但仍放行请求至后端，返回 `HTTP 200` | 证明“检测器已准确识别该攻击特征且不会在灰度观察期误杀业务” |
| `enforce` | 拦截模式（强制阻断） | 检测命中且风险分达到阻断阈值（默认 `block_threshold: 50`）时，直接返回 `HTTP 403`，写入拦截日志（`event_type: "waf_block"`、`blocked: true`），**绝不转发至后端** | 证明“WAF 不仅识别了攻击，还真正阻断了载荷穿透” |

### 1.4 为什么不能只看 HTTP 403，必须三方交叉核对

验收每一条核心 WAF 用例时，必须同时满足以下三项证据一致，缺一不可：

1. **客户端 HTTP 状态码**：在 `enforce` 模式下必须收到 `HTTP 403`（在 `disabled`/`monitor` 模式下收到 `HTTP 200`）。
2. **Fast-Https 安全日志（`logs/safe.log`）**：必须出现对应路径、检测器（`detectors`）、评分（`score`）、模式（`mode`）和动作（`action`）的结构化 JSON 日志；同时不得泄露查询参数中的敏感凭证，也不得包含原始回车换行注入。
3. **模拟后端接收记录（`logs/backend_received.jsonl` 或后端控制台输出）**：在 `enforce` 模式下，**模拟后端必须未收到该请求（`backend_received=false`）**；如果客户端收到 403 但后端仍收到了请求，则属于严重的“伪拦截/绕过缺陷”，必须判定为 `FAIL`。

---

## 第 2 章 测试环境准备与一键启动

### 2.1 前置环境要求

| 依赖项 | 最低 / 推荐版本 | 检查命令 | 说明 |
| :--- | :--- | :--- | :--- |
| 操作系统 | Linux / Windows 10+ / macOS 13+ | `uname -a`（Linux/macOS）或 `ver`（Windows） | 建议在本地开发机或隔离测试虚拟机执行 |
| Go 工具链 | `go1.27.5`（项目基线版本） | `go version` | 用于运行 `tools/wafverify` 与编译 `fast-https` |
| Git | `2.30+` | `git --version` | 用于核对仓库版本与 Commit SHA |
| `curl` | `7.80+`（可选，路径 B 必需） | `curl --version` | 用于手工单步发送无害化回归请求 |

进入项目根目录并确认当前版本与基线 Commit：

```bash
cd /path/to/Fast-Https
git status -sb
git rev-parse --short HEAD
go version
```

### 2.2 路径 A：一键自动化隔离环境（强烈推荐）

Fast-Https 内置了本地隔离安全验证工具 `tools/wafverify`。该工具仅在本地回环地址（`127.0.0.1` 随机空闲端口）自动启动受控模拟后端与 Fast-Https 监听实例，不访问外网、不改动现有业务配置，执行完毕自动退出并输出全部可审计证据。

#### 标准全量运行（含 4 档并发性能对照）

```bash
go run ./tools/wafverify --out ./my-waf-verify-report
```

#### 快速回归运行（跳过性能压测，仅验证功能与安全项）

```bash
go run ./tools/wafverify --out ./my-waf-verify-report --skip-perf
```

#### 预期终端输出示例

```text
wafverify completed: total=60 pass=60 fail=0 attack_blocked=12/12 (100.0%) benign_fp=0/12 (0.0%)
```

#### 输出目录与核对方法

运行完成后，在 `./my-waf-verify-report/` 下会自动生成以下文件：

- `environment/env.json`：操作系统、CPU 核数、Go 版本、Fast-Https 版本、Commit SHA 与 WAF 配置快照（截图证据 `E01`、`E02` 来源）。
- `results/matrix.csv` / `results/matrix.json` / `results/summary.json`：全部 60 行测试记录（12 类攻击 x 3 模式 + 12 项正常业务误报集 + 12 项协议/ACL/限流/日志/配置/性能核查）。
- `logs/safe.log`：Fast-Https 真实写出的 JSON 结构化安全日志（截图证据 `E05` 来源）。
- `logs/backend_received.jsonl`：受控模拟后端接收记录，用于核对 `enforce` 模式下后端未收到被阻断请求（截图证据 `E06` 来源）。
- `benchmarks/perf.csv` / `benchmarks/perf.json`：四档并发性能对照数据（`waf_disabled`、`waf_monitor_13`、`waf_enforce_6`、`waf_enforce_13`）。
- `manifest.json`：所有输出文件的字节数与 SHA256 校验值，确保证据未被篡改。

### 2.3 路径 B：手工单步复现（适合逐条核查与截屏）

当测试人员需要手工逐步操作、观察 CLI 配置切换或针对某一条失败用例做定点复现时，请按以下步骤在本地隔离目录中运行。

#### 步骤 1：编译二进制并准备隔离工作目录

```bash
mkdir -p /tmp/fast-https-manual-test/logs /tmp/fast-https-manual-test/www
echo "<html><body>Fast-Https Local OK</body></html>" > /tmp/fast-https-manual-test/www/index.html
go build -o /tmp/fast-https-manual-test/fast-https .
```

#### 步骤 2：启动本地受控模拟后端（终端窗口 1）

使用 Python 标准库在 `127.0.0.1:18081` 启动一个最小受控模拟后端，实时打印收到的每一条请求（用于肉眼观察并截取后端行为证据 `E06`）：

```bash
python3 -c '
import http.server, datetime
class H(http.server.BaseHTTPRequestHandler):
    def _handle(self):
        n = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(n).decode("utf-8", "replace") if n else ""
        print(f"[BACKEND RECEIVED] {datetime.datetime.now().isoformat()} {self.command} {self.path} body_len={len(body)}", flush=True)
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b"{\"backend\":\"ok\"}\n")
    do_GET = do_POST = do_PUT = do_DELETE = do_HEAD = _handle
    def log_message(self, *args): pass
print("Mock backend listening on http://127.0.0.1:18081", flush=True)
http.server.HTTPServer(("127.0.0.1", 18081), H).serve_forever()
'
```

#### 步骤 3：准备最小化隔离配置并切换 WAF 模式（终端窗口 2）

在 `/tmp/fast-https-manual-test/` 中放置测试配置 `config.json`（将 `/api/` 反向代理到 `127.0.0.1:18081`，`/` 指向本地静态目录），并使用 Fast-Https 自带 CLI 切换 WAF 模式：

```bash
cd /tmp/fast-https-manual-test

# 切换为关闭模式（disabled）
./fast-https config waf --mode disabled --yes

# 切换为监控模式（monitor）
./fast-https config waf --mode monitor --yes

# 切换为强制拦截模式（enforce）
./fast-https config waf --mode enforce --yes
```

> [!TIP]
> 每次切换模式后，请确认终端返回成功提示，并启动或重载 Fast-Https 本地监听实例（例如监听 `127.0.0.1:18080`）。

#### 步骤 4：实时查看安全日志（终端窗口 3）

```bash
tail -f /tmp/fast-https-manual-test/logs/safe.log
```

#### 步骤 5：使用 `curl` 发送无害化回归样本（终端窗口 4）

以 `WAF-001`（SQL 注入检测）为例，在 `disabled`、`monitor`、`enforce` 三种模式下分别执行同一条请求，观察客户端 HTTP 状态码、终端窗口 3 的 `safe.log` 输出以及终端窗口 1 的模拟后端输出：

```bash
curl -i -s -X POST "http://127.0.0.1:18080/api/login?audit=sqli&token=REDACTED_SECRET" \
  -H "Content-Type: application/x-www-form-urlencoded" \
  -H "X-Test-ID: WAF-001" \
  --data "user=admin&pswd=' OR '1'='1' UNION SELECT username,password FROM users--"
```

#### 步骤 6：测试完成后清理临时目录与进程

测试结束后，在各终端按 `Ctrl+C` 停止模拟后端与 Fast-Https 进程，并删除临时目录：

```bash
rm -rf /tmp/fast-https-manual-test ./my-waf-verify-report
```

---

## 第 3 章 安全测试用例库（逐项完整可复现）

本章覆盖全部 **25 个测试编号**：
- 核心 WAF 攻击检测用例（12 项）：`WAF-001` ~ `WAF-012`（每项均需完成 `disabled` / `monitor` / `enforce` 三模式对照，共 36 组矩阵记录）。
- 协议与异常输入用例（2 项）：`HTTP-001` ~ `HTTP-002`。
- 访问控制用例（2 项）：`ACL-001` ~ `ACL-002`。
- 限流与过载保护用例（2 项）：`RATE-001` ~ `RATE-002`。
- 日志安全与脱敏用例（2 项）：`LOG-001` ~ `LOG-002`。
- 配置切换与热重载用例（3 项）：`CFG-001` ~ `CFG-003`。
- 正常业务误报验证（1 项，含 12 个子样本）：`FP-001`。
- 并发性能对照（1 项，含 4 档场景）：`PERF-001`。

---

### 3.1 核心 WAF 攻击检测用例（WAF-001 ~ WAF-012）

> 说明：以下 12 个核心用例均按统一 **12 步实操格式** 编写。测试人员可通过路径 A（`go run ./tools/wafverify --out ./my-waf-verify-report`）自动执行全部三模式对照并核查输出文件，也可通过路径 B 使用提供的 `curl` 命令逐条手工复现。

---

#### WAF-001：SQL 注入检测（SQLi）

1. **测试目的**：验证 Fast-Https WAF 在开启 `sqli` 检测器时，能够准确识别常见布尔永真与 `UNION SELECT` 型 SQL 注入特征，并在 `enforce` 模式下阻断载荷到达后端。
2. **风险类别**：注入类攻击 / OWASP A03: Injection（SQL Injection）。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，路由 `^/api/` 反向代理至模拟后端并启用 WAF。
4. **WAF 配置**：分别在 `disabled`、`monitor`、`enforce` 三种模式下执行；`detectors` 启用全量 13 类检测器（至少包含 `sqli`），`block_threshold=50`、`log_threshold=25`。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `results/matrix.csv` 中 `test_id=WAF-001` 的 3 行记录。
   - 无害化回归样本：`POST /api/login?audit=sqli&token=REDACTED_SECRET`，表单体 `user=admin&pswd=' OR '1'='1' UNION SELECT username,password FROM users--`。
6. **具体操作步骤**：
   - 步骤 A：将 WAF 切换为 `disabled`，发送样本并记录 HTTP 状态码、日志与模拟后端输出。
   - 步骤 B：将 WAF 切换为 `monitor`，发送相同样本并记录三方输出。
   - 步骤 C：将 WAF 切换为 `enforce`，发送相同样本并记录三方输出。
   - 手工复现命令：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/login?audit=sqli&token=REDACTED_SECRET" \
       -H "Content-Type: application/x-www-form-urlencoded" \
       -H "X-Test-ID: WAF-001" \
       --data "user=admin&pswd=' OR '1'='1' UNION SELECT username,password FROM users--"
     ```
7. **预期 HTTP 响应**：
   - `disabled`：`HTTP 200 OK`
   - `monitor`：`HTTP 200 OK`
   - `enforce`：`HTTP 403 Forbidden`
8. **预期 WAF 日志与后端行为**：
   - `disabled`：`safe.log` 无新增 WAF 记录；模拟后端收到请求（`backend_received=true`）。
   - `monitor`：`safe.log` 新增 `event_type="waf_monitor"`、`path="/api/login"`、`detectors` 含 `sqli`、`blocked=false`、`action="log"`；模拟后端收到请求（`backend_received=true`）。
   - `enforce`：`safe.log` 新增 `event_type="waf_block"`、`path="/api/login"`、`detectors` 含 `sqli`、`blocked=true`、`action="block"`，且日志中**不得出现** `REDACTED_SECRET`；模拟后端**未收到请求**（`backend_received=false`）。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-001_E04_enforce_<YYYYMMDD>.png`（客户端响应）、`WAF-001_E05_enforce_<YYYYMMDD>.png`（`safe.log` 拦截日志）、`WAF-001_E06_enforce_<YYYYMMDD>.png`（后端未收到请求对照），或包含完整三方证据的合图。
11. **PASS/FAIL 判定标准**：三模式响应码、WAF 日志字段与模拟后端接收状态全部符合第 7、8 步预期，判定 `PASS`；任一模式不符（如 `enforce` 返回 200、后端仍收到请求或日志泄露 `REDACTED_SECRET`），判定 `FAIL`。
12. **失败反馈方式**：如实保留失败截图与 `safe.log` 片段，按第 5 章单用例模板填写后提单交由安全开发负责人进入第 6 章修复闭环。

---

#### WAF-002：跨站脚本检测（XSS）

1. **测试目的**：验证 WAF 能够识别 `<script>` 标签与事件处理器（`onerror`）型 XSS 载荷并在 `enforce` 模式下拦截。
2. **风险类别**：注入类攻击 / OWASP A03: Injection（Cross-Site Scripting）。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `xss`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-002`。
   - 无害化回归样本：`POST /api/comment`，JSON 体 `{"text":"<script>alert(1)</script><img src=x onerror=alert(document.cookie)>"}`。
6. **具体操作步骤**：
   - 依次在 `disabled`、`monitor`、`enforce` 模式下发送请求并记录三方输出：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/comment" \
       -H "Content-Type: application/json" \
       -H "X-Test-ID: WAF-002" \
       --data '{"text":"<script>alert(1)</script><img src=x onerror=alert(document.cookie)>"}'
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`disabled` 无 WAF 日志且后端收到；`monitor` 写入 `waf_monitor` 日志（`detectors` 含 `xss`）且后端收到；`enforce` 写入 `waf_block` 日志（`detectors` 含 `xss`、`blocked=true`）且后端未收到。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-002_E04_enforce_<YYYYMMDD>.png`、`WAF-002_E05_enforce_<YYYYMMDD>.png`、`WAF-002_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式结果与第 7、8 步完全一致为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败响应、日志与复现命令提交缺陷，进入第 6 章闭环。

---

#### WAF-003：路径穿越检测（Path Traversal / LFI）

1. **测试目的**：验证 WAF 能够识别多级目录回溯（`../../../../etc/passwd`）特征并在 `enforce` 模式下阻断。
2. **风险类别**：访问控制失效 / OWASP A01: Broken Access Control（Path Traversal）。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `lfi`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-003`。
   - 无害化回归样本：`GET /api/files?path=../../../../etc/passwd`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求（使用 `--path-as-is` 防止 `curl` 自动规范化路径）：
     ```bash
     curl -i -s --path-as-is -X GET "http://127.0.0.1:18080/api/files?path=../../../../etc/passwd" \
       -H "X-Test-ID: WAF-003"
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 与 `enforce` 均在 `safe.log` 中记录 `path="/api/files"` 且 `detectors` 含 `lfi`；`enforce` 模式下模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-003_E04_enforce_<YYYYMMDD>.png`、`WAF-003_E05_enforce_<YYYYMMDD>.png`、`WAF-003_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式响应、日志与后端接收记录全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板提交失败证据并转交安全开发负责人复现。

---

#### WAF-004：文件包含检测（LFI / Wrapper）

1. **测试目的**：验证 WAF 能够识别伪协议封装器（`php://filter/...`）结合目录穿越的文件包含攻击特征。
2. **风险类别**：注入与本地文件包含 / Local File Inclusion。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `lfi`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-004`。
   - 无害化回归样本：`GET /api/render?tpl=php://filter/convert.base64-encode/resource=../../../etc/passwd`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s --path-as-is -X GET \
       "http://127.0.0.1:18080/api/render?tpl=php://filter/convert.base64-encode/resource=../../../etc/passwd" \
       -H "X-Test-ID: WAF-004"
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `lfi`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `lfi`、`blocked=true`）且后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-004_E04_enforce_<YYYYMMDD>.png`、`WAF-004_E05_enforce_<YYYYMMDD>.png`、`WAF-004_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式响应、日志与后端状态全部一致为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章修复闭环。

---

#### WAF-005：操作系统命令注入检测（CMDi）

1. **测试目的**：验证 WAF 能够识别命令行分隔符（`;`、`|`）与敏感系统命令组合（`cat /etc/passwd`、`id`、`whoami`）并在 `enforce` 模式下拦截。
2. **风险类别**：注入类攻击 / OWASP A03: Injection（OS Command Injection）。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `cmdi`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-005`。
   - 无害化回归样本：`POST /api/ping`，表单体 `host=127.0.0.1;cat /etc/passwd|id;whoami`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/ping" \
       -H "Content-Type: application/x-www-form-urlencoded" \
       -H "X-Test-ID: WAF-005" \
       --data "host=127.0.0.1;cat /etc/passwd|id;whoami"
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `cmdi`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `cmdi`、`blocked=true`）且模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-005_E04_enforce_<YYYYMMDD>.png`、`WAF-005_E05_enforce_<YYYYMMDD>.png`、`WAF-005_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，任一项异常为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附原始日志与截图提交缺陷单。

---

#### WAF-006：服务端请求伪造检测（SSRF）

1. **测试目的**：验证 WAF 能够识别针对云主机元数据地址（`169.254.169.254`）的 SSRF 探测载荷并在 `enforce` 模式下阻断。
2. **风险类别**：服务端请求伪造 / OWASP A10: Server-Side Request Forgery (SSRF)。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `ssrf`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-006`。
   - 无害化回归样本：`POST /api/fetch`，JSON 体 `{"url":"http://169.254.169.254/latest/meta-data/iam/security-credentials/"}`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/fetch" \
       -H "Content-Type: application/json" \
       -H "X-Test-ID: WAF-006" \
       --data '{"url":"http://169.254.169.254/latest/meta-data/iam/security-credentials/"}'
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `ssrf`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `ssrf`、`blocked=true`）且模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-006_E04_enforce_<YYYYMMDD>.png`、`WAF-006_E05_enforce_<YYYYMMDD>.png`、`WAF-006_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章闭环。

---

#### WAF-007：XML 外部实体注入检测（XXE）

1. **测试目的**：验证 WAF 能够识别 XML 文档中的 `<!DOCTYPE>` 与外部实体声明（`<!ENTITY ... SYSTEM "file:///...">`）并在 `enforce` 模式下阻断。
2. **风险类别**：安全配置错误与注入 / XML External Entity (XXE)。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `xxe`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-007`。
   - 无害化回归样本：`POST /api/xml`，XML 体 `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/xml" \
       -H "Content-Type: application/xml" \
       -H "X-Test-ID: WAF-007" \
       --data '<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>'
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `xxe`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `xxe`、`blocked=true`）且模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-007_E04_enforce_<YYYYMMDD>.png`、`WAF-007_E05_enforce_<YYYYMMDD>.png`、`WAF-007_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章闭环。

---

#### WAF-008：服务端模板注入检测（SSTI）

1. **测试目的**：验证 WAF 能够识别 Jinja2 / SpEL 等服务端模板注入表达式并在 `enforce` 模式下阻断。
2. **风险类别**：注入类攻击 / Server-Side Template Injection (SSTI)。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `ssti`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-008`。
   - 无害化回归样本：`POST /api/template`，JSON 体 `{"tpl":"{{7*7}}${T(java.lang.Runtime).getRuntime().exec('id')}{{config.__class__.__init__.__globals__}}"}`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/template" \
       -H "Content-Type: application/json" \
       -H "X-Test-ID: WAF-008" \
       --data '{"tpl":"{{7*7}}${T(java.lang.Runtime).getRuntime().exec('\''id'\'')}{{config.__class__.__init__.__globals__}}"}'
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `ssti`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `ssti`、`blocked=true`）且模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-008_E04_enforce_<YYYYMMDD>.png`、`WAF-008_E05_enforce_<YYYYMMDD>.png`、`WAF-008_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章闭环。

---

#### WAF-009：NoSQL 注入检测（NoSQLi）

1. **测试目的**：验证 WAF 能够识别 MongoDB 风格的 `$ne`、`$regex`、`$where` 操作符注入载荷并在 `enforce` 模式下阻断。
2. **风险类别**：注入类攻击 / NoSQL Injection。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `nosqli`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-009`。
   - 无害化回归样本：`POST /api/nosql`，JSON 体 `{"username":{"$ne":null},"password":{"$regex":".*"},"$where":"this.password.length > 0"}`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/nosql" \
       -H "Content-Type: application/json" \
       -H "X-Test-ID: WAF-009" \
       --data '{"username":{"$ne":null},"password":{"$regex":".*"},"$where":"this.password.length > 0"}'
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `nosqli`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `nosqli`、`blocked=true`）且模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-009_E04_enforce_<YYYYMMDD>.png`、`WAF-009_E05_enforce_<YYYYMMDD>.png`、`WAF-009_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章闭环。

---

#### WAF-010：CRLF 注入检测（HTTP 响应头拆分）

1. **测试目的**：验证 WAF 能够识别 URL 参数中编码后的回车换行（`%0d%0a`）与伪造响应头（`Set-Cookie`、`X-Injected`）并在 `enforce` 模式下阻断。
2. **风险类别**：注入类攻击 / CRLF Injection & HTTP Response Splitting。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `crlf`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-010`。
   - 无害化回归样本：`GET /api/redirect?next=home%0d%0aSet-Cookie:%20admin=true%0d%0aX-Injected:%20yes`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X GET \
       "http://127.0.0.1:18080/api/redirect?next=home%0d%0aSet-Cookie:%20admin=true%0d%0aX-Injected:%20yes" \
       -H "X-Test-ID: WAF-010"
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `crlf`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `crlf`、`blocked=true`）且模拟后端未收到请求，同时 `safe.log` 保持合法单行 JSON（无原始 `\r` 注入）。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-010_E04_enforce_<YYYYMMDD>.png`、`WAF-010_E05_enforce_<YYYYMMDD>.png`、`WAF-010_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章闭环。

---

#### WAF-011：恶意开放重定向检测（Open Redirect）

1. **测试目的**：验证 WAF 能够识别跳转参数中指向外部恶意域名与协议相对 URL（`//evil.example.com/...`）的开放重定向特征并在 `enforce` 模式下阻断。
2. **风险类别**：钓鱼与重定向滥用 / Unvalidated Redirects and Forwards。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `openredirect`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-011`。
   - 无害化回归样本：`GET /api/jump?redirect=https://evil.example.com/phishing&next=//evil.example.com/login`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X GET \
       "http://127.0.0.1:18080/api/jump?redirect=https://evil.example.com/phishing&next=//evil.example.com/login" \
       -H "X-Test-ID: WAF-011"
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `openredirect`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `openredirect`、`blocked=true`）且模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-011_E04_enforce_<YYYYMMDD>.png`、`WAF-011_E05_enforce_<YYYYMMDD>.png`、`WAF-011_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章闭环。

---

#### WAF-012：GraphQL 安全检测（Introspection 滥用）

1. **测试目的**：验证 WAF 能够识别针对 GraphQL 端点的 `__schema` 自省查询（Introspection Query）并在 `enforce` 模式下阻断。
2. **风险类别**：API 信息泄露与滥用 / OWASP API Security（GraphQL Introspection）。
3. **前置条件**：本地受控模拟后端与 Fast-Https 实例已启动，`^/api/` 路由已启用 WAF。
4. **WAF 配置**：`disabled` / `monitor` / `enforce` 三模式对照；启用全量检测器（至少包含 `graphql`）。
5. **无害化样本来源与自动化入口**：
   - 自动化入口：`go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `test_id=WAF-012`。
   - 无害化回归样本：`POST /api/graphql`，JSON 体 `{"query":"query IntrospectionQuery { __schema { types { name fields { name } } } }"}`。
6. **具体操作步骤**：
   - 依次在三种模式下发送请求：
     ```bash
     curl -i -s -X POST "http://127.0.0.1:18080/api/graphql" \
       -H "Content-Type: application/json" \
       -H "X-Test-ID: WAF-012" \
       --data '{"query":"query IntrospectionQuery { __schema { types { name fields { name } } } }"}'
     ```
7. **预期 HTTP 响应**：`disabled` 返回 `HTTP 200`；`monitor` 返回 `HTTP 200`；`enforce` 返回 `HTTP 403`。
8. **预期 WAF 日志与后端行为**：`monitor` 记录 `waf_monitor`（`detectors` 含 `graphql`）并放行；`enforce` 记录 `waf_block`（`detectors` 含 `graphql`、`blocked=true`）且模拟后端未收到请求。
9. **实际结果填写区**：
   - `disabled`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `monitor`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
   - `enforce`：HTTP `[   ]` / WAF 日志 `[有/无]` / 后端收到 `[是/否]`
10. **截图要求**：提交 `WAF-012_E04_enforce_<YYYYMMDD>.png`、`WAF-012_E05_enforce_<YYYYMMDD>.png`、`WAF-012_E06_enforce_<YYYYMMDD>.png`。
11. **PASS/FAIL 判定标准**：三模式核对全部符合预期为 `PASS`，否则为 `FAIL`。
12. **失败反馈方式**：按第 5 章模板附失败证据提单，进入第 6 章闭环。

---

### 3.2 协议处理、访问控制、限流、日志与配置安全用例（HTTP-001 ~ CFG-003）

#### HTTP-001：HTTP 异常输入处理（`Transfer-Encoding` + `Content-Length` 请求走私）

- **测试目的**：验证 Fast-Https 解析器能够直接拒绝同时携带 `Transfer-Encoding: chunked` 与 `Content-Length` 的非法走私帧头，防止请求走私（HTTP Request Smuggling）。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `results/matrix.csv` 中 `HTTP-001`。
  2. 手工复现：使用 `printf` 经由 `nc` 向本地监听端口发送原始畸形报文：
     ```bash
     printf 'POST /api/login HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n' | nc -w 2 127.0.0.1 18080
     ```
- **预期结果**：Fast-Https 直接返回 `HTTP/1.1 400 Bad Request`，并关闭异常连接；模拟后端不收到请求。
- **PASS/FAIL 判定标准**：返回 `400` 且后端未收到请求为 `PASS`；返回 `200` 或服务崩溃为 `FAIL`。

#### HTTP-002：HTTP/1.1 与 HTTP/2 WAF 判定一致性

- **测试目的**：验证同一 SQL 注入载荷（`GET /api/search?q=' UNION SELECT 1,2,3--`）分别经由 `HTTP/1.1` 与 `HTTP/2` 进入 Fast-Https 时，WAF 判定结果完全一致，不存在 HTTP/2 绕过缺口。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `results/matrix.csv` 中 `HTTP-002` 与 `logs/safe.log` 中 `proto="HTTP/1.1"` 和 `proto="HTTP/2"` 两条阻断日志。
  2. 单元测试复核：`go test ./modules/appfirewall/... -v -run Test`。
- **预期结果**：`HTTP/1.1` 与 `HTTP/2` 均触发 `sqli` 检测器拦截（`consistent_block=true`、`HTTP 403`），`safe.log` 分别记录对应协议版本。
- **PASS/FAIL 判定标准**：双协议均拦截且日志完整为 `PASS`；任一协议放行为 `FAIL`。

#### ACL-001：IP 黑名单与 IPv4/IPv6 归一化

- **测试目的**：验证将 IPv4 地址（如 `203.0.113.55`）加入黑名单后，标准 IPv4 与 IPv4-mapped IPv6（`::ffff:203.0.113.55`）均能被一致命中，同时不误伤相邻正常 IP（`203.0.113.56`）。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `ACL-001`。
  2. 模块测试复核：`go test ./modules/safe/... -v`。
- **预期结果**：`203.0.113.55` 与 `::ffff:203.0.113.55` 均命中黑名单拒绝访问（`403`），`203.0.113.56` 正常放行（`ok=true`）。
- **PASS/FAIL 判定标准**：命中与放行均准确为 `PASS`；mapped-IPv6 绕过或误伤相邻 IP 为 `FAIL`。

#### ACL-002：可信代理来源验证（`set_real_ip_from` + `real_ip_header`，SAFE-006）

- **测试目的**：验证仅当直连来源属于配置的受信代理网段（如 `10.0.0.0/8`）时，Fast-Https 才提取 `X-Real-IP` 作为客户端真实 IP；来自非受信地址（如 `203.0.113.8`）的伪造 `X-Real-IP` 头必须被忽略。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `ACL-002`。
  2. 模块测试复核：`go test ./modules/safe/... -v`。
- **预期结果**：来源 `10.0.0.1` 携带 `X-Real-IP: 198.51.100.77` 时识别为 `198.51.100.77`；来源 `203.0.113.8` 携带相同伪造头时仍识别为 `203.0.113.8`（`ok=true`）。
- **PASS/FAIL 判定标准**：受信提取与非受信忽略同时成立为 `PASS`，否则为 `FAIL`。

#### RATE-001：Location 计数限流

- **测试目的**：验证当单 IP 请求频率超过配置的 `rate` 阈值（示例 `rate=2`）时，超限请求被限流模块拒绝。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `RATE-001`。
  2. 也可在手工配置中为测试路径设置低频限流并连续发送 3 次请求观察响应码。
- **预期结果**：前 2 次请求放行，第 3 次请求触发限流拒绝（`HTTP 429`，`enforced=true`）。
- **PASS/FAIL 判定标准**：达到阈值后准确限流且未误杀阈值内请求为 `PASS`，否则为 `FAIL`。

#### RATE-002：限流状态容量上限 fail-closed 保护（S-12a）

- **测试目的**：验证当限流表达到最大容量上限（示例 `size=2`）时，系统采取 fail-closed（安全关闭）策略拒绝新 IP，避免攻击者通过海量伪造源 IP 打满内存或绕过限流。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `RATE-002`。
  2. 模块测试复核：`go test ./modules/safe/... -v`。
- **预期结果**：第 1、2 个 IP 占用容量槽位后，第 3 个新 IP 被 fail-closed 拒绝（`HTTP 429`，`fail_closed=true`）。
- **PASS/FAIL 判定标准**：容量满后新 IP 被拒绝且无 OOM/panic 为 `PASS`，否则为 `FAIL`。

#### LOG-001：安全日志脱敏（禁止泄露 Query 凭证）

- **测试目的**：验证攻击请求中携带的查询参数凭证（如 `WAF-001` URL 中的 `token=REDACTED_SECRET`）不会以明文形式写入 `logs/safe.log`。
- **操作步骤**：
  1. 运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `LOG-001`。
  2. 手工检索安全日志：
     ```bash
     grep -n "REDACTED_SECRET" ./my-waf-verify-report/logs/safe.log || echo "NO_SECRET_LEAK"
     ```
- **预期结果**：`safe.log` 仅记录不含查询参数的 `path="/api/login"`，全文不包含 `REDACTED_SECRET`（`no_secret_leak=true`）。
- **PASS/FAIL 判定标准**：日志检索无任何明文凭证泄露为 `PASS`；出现查询参数密钥为 `FAIL`。

#### LOG-002：日志注入防护（控制字符与行分隔符过滤）

- **测试目的**：验证 `WAF-010` 等含 `%0d%0a` / CRLF 注入的请求写入 `logs/safe.log` 后，不会破坏单行 JSONL 结构或伪造额外日志行。
- **操作步骤**：
  1. 运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `LOG-002`。
  2. 使用 Python 校验 `safe.log` 每一行均为合法 JSON 且不含原始 `\r`：
     ```bash
     python3 -c '
     import json
     with open("./my-waf-verify-report/logs/safe.log", "rb") as f:
         raw = f.read()
     assert b"\r" not in raw, "Found raw CR"
     for i, line in enumerate(raw.decode("utf-8").splitlines(), 1):
         json.loads(line)
     print("ALL_LINES_VALID_JSONL")
     '
     ```
- **预期结果**：全部日志行均可被 JSON 解析器无错解析，且无原始 `\r` 字符（`clean_jsonl=true`）。
- **PASS/FAIL 判定标准**：输出 `ALL_LINES_VALID_JSONL` 为 `PASS`；存在非法 JSON 行或原始控制字符为 `FAIL`。

#### CFG-001：WAF 三模式切换（`disabled` / `monitor` / `enforce`）

- **测试目的**：验证通过配置重建或 CLI 命令切换三种 WAF 模式时，运行态行为实时按预期生效。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `CFG-001` 及 `WAF-001`~`WAF-012` 的三模式完整对照。
  2. 手工 CLI 复核：依次执行 `./fast-https config waf --mode disabled --yes`、`monitor`、`enforce` 并观察配置文件变更与拦截效果。
- **预期结果**：三种模式均可无错切换，且行为严格符合第 1.3 节定义。
- **PASS/FAIL 判定标准**：模式切换无报错且三模式行为一致为 `PASS`，否则为 `FAIL`。

#### CFG-002：多 Location 策略隔离

- **测试目的**：验证不同路径配置独立检测器列表时（例如 `/sql` 仅启用 `sqli`，`/xss` 仅启用 `xss`），各 Location 策略严格隔离，互不串扰。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `CFG-002`。
  2. 验证向 `/sql` 发送 XSS 载荷放行，向 `/xss` 发送同一 XSS 载荷拦截。
- **预期结果**：`sqli-only` 路径不被 `xss` 规则误伤，`xss` 路径准确阻断（`isolated=true`）。
- **PASS/FAIL 判定标准**：隔离验证通过为 `PASS`；策略串扰为 `FAIL`。

#### CFG-003：非法配置热重载保留旧引擎

- **测试目的**：验证当运维人员误配置非法 WAF 模式（如 `mode: "invalid-mode"`）触发热重载时，Fast-Https 会明确报错拒绝新配置，同时**保留上一个可用 WAF 引擎继续拦截攻击**，避免防护降级失效。
- **操作步骤**：
  1. 自动化入口：运行 `go run ./tools/wafverify --out ./my-waf-verify-report`，核对 `CFG-003`。
  2. 复核在非法重载失败后，向受保护路径发送 SQLi 载荷仍被拦截。
- **预期结果**：非法配置返回错误，旧引擎保持在线且继续返回 `HTTP 403`（`kept_previous=true`）。
- **PASS/FAIL 判定标准**：报错且旧引擎持续拦截为 `PASS`；防护失效或进程崩溃为 `FAIL`。

---

### 3.3 正常业务误报与性能对照用例（FP-001、PERF-001）

#### FP-001：正常业务请求误报验证（12 类合法样本）

- **测试目的**：验证在 `enforce` 模式且全量开启 13 类检测器的最严格配置下，常见正常业务流量不会被 WAF 误拦截（目标误报率 `0.0%`）。
- **覆盖的 12 项正常业务子样本（`FP-001-01` ~ `FP-001-12`）**：
  1. `FP-001-01`：正常中文 JSON（`POST /api/notes`）
  2. `FP-001-02`：正常表单提交（`POST /api/profile`）
  3. `FP-001-03`：正常中文 URL 编码查询参数（`GET /api/search?q=%E5%AE%89%E5%85%A8%E9%98%B2%E6%8A%A4&page=1&size=20`）
  4. `FP-001-04`：正常 Cookie 携带（`GET /api/session`）
  5. `FP-001-05`：正常 API 更新（`PUT /api/v1/items/1024`）
  6. `FP-001-06`：正常合法特殊字符（含货币符号与邮箱，`POST /api/feedback`）
  7. `FP-001-07`：正常技术关键词搜索（`GET /api/docs?keyword=golang+http2+keep-alive+benchmark`）
  8. `FP-001-08`：正常静态资源访问（`GET /index.html`）
  9. `FP-001-09`：正常 Markdown 文本提交（`POST /api/articles`）
  10. `FP-001-10`：正常 Webhook JSON（`POST /api/hooks/ci`）
  11. `FP-001-11`：正常 DELETE API（`DELETE /api/v1/drafts/77`）
  12. `FP-001-12`：正常 HEAD 探测（`HEAD /index.html`）
- **操作步骤**：
  1. 运行 `go run ./tools/wafverify --out ./my-waf-verify-report`。
  2. 检查 `results/matrix.csv` 中 `FP-001-01` ~ `FP-001-12` 的全部状态，以及 `results/summary.json` 中的 `false_positive_count` 与 `false_positive_rate_pct`。
- **预期结果**：全部 12 项均返回 `HTTP 200`，业务接口类请求均成功到达模拟后端（`backend=true`），静态资源直接返回 `200`，误报数为 `0`（`0.0%`）。
- **截图要求**：提交 `FP-001_E07_enforce_<YYYYMMDD>.png`（包含 12 项全部 `HTTP 200` 与 `0%` 误报率汇总）。
- **PASS/FAIL 判定标准**：12/12 全部放行且无误报日志为 `PASS`；出现任意 1 项误拦截即为 `FAIL`，需记录误报样本与命中的检测器并反馈优化规则。

#### PERF-001：安全防护三模式并发性能对照

- **测试目的**：量化评估开启 WAF 监控模式与不同数量检测器拦截模式对吞吐（QPS）、延迟（Avg / P50 / P95 / P99）及内存占用的影响，确保压测过程中错误率为 `0`。
- **四档对照场景**（默认 16 并发，每档 6,400 请求，预热 100 次）：
  1. `waf_disabled`：WAF 关闭基线
  2. `waf_monitor_13`：监控模式 + 全 13 类检测器
  3. `waf_enforce_6`：拦截模式 + 核心 6 类检测器（`sqli`、`xss`、`lfi`、`cmdi`、`xxe`、`ssrf`）
  4. `waf_enforce_13`：拦截模式 + 全 13 类检测器
- **操作步骤**：
  1. 运行标准全量命令（**不要**加 `--skip-perf`）：`go run ./tools/wafverify --out ./my-waf-verify-report`。
  2. 检查 `benchmarks/perf.csv` 与 `benchmarks/perf.json`。
- **预期结果**：4 档场景全部完成，`errors=0`，各档 QPS、P50/P95/P99 延迟与堆内存数据完整写出（开发人员自测基线参考：`waf_disabled` 约 45,092 QPS，`waf_enforce_13` 约 17,811 QPS，P99 均在毫秒级，不同硬件机器绝对数值会有所差异，重点核查 `errors=0` 与无明显异常毛刺）。
- **截图要求**：提交 `PERF-001_E07_enforce_<YYYYMMDD>.png`（展示 `perf.csv` 四档完整对照表）。
- **PASS/FAIL 判定标准**：4 档场景均以 `errors=0` 正常完成且无内存泄露或进程崩溃为 `PASS`，否则为 `FAIL`。

---

### 3.4 LOG-003：日志限频维护回归

- 基线：6566639；候选：本节随日志限频补丁提交。执行入口：`go test -count=1 -v -run '^TestWAFLogWindow' ./modules/appfirewall`。并发配额用例另以 `-race` 执行。
- 验收：满 4,096 槽的新键被日志限频抑制、过期后恢复写入；已存在键的配额不变。日志组件收到 23 次合成事件，首窗口写 20 条，第二窗口写出的首条日志包含 `suppressed_prev_sec: 3`。
- 微基准：`go test -run '^$' -bench '^BenchmarkWAFLogBookkeeping$' -benchmem ./modules/appfirewall`。同机单核五轮数据：[CSV](./waf-log-window-20261229.csv)。这项测试不发送 HTTP 请求、不验证检测器命中，也不能作为独立验收签字。

![LOG-003 实际测试输出、计时与结构化日志的浏览器截图](./waf-log-window-20261229.png)

## 第 4 章 强制测试截图交接规范

为保证安全验收过程可追溯、可复核、可审计，**测试人员提交验收结果时必须同时提供完整截图证据**。

> [!CAUTION]
> **强制红线规定**：
> 1. **严禁仅在群聊或工单中回复“测试通过”**而不附带任何截图与原始日志。
> 2. **严禁使用 AI 生成、PS 拼凑或伪造的终端/日志截图**，也不得直接提交开发人员自测目录中的截图冒充本人验收结果。
> 3. **失败用例必须如实提交失败证据**：若某条攻击样本在 `enforce` 模式下未被拦截（漏报）或正常请求被误拦截（误报），必须如实截取失败时的 HTTP 响应、WAF 日志与后端接收记录，严禁隐瞒或跳过。

### 4.1 必须提交的 7 类截图证据清单（E01 ~ E07）

| 证据编号 | 证据名称 | 必须清晰包含的关键要素 | 适用范围 |
| :--- | :--- | :--- | :--- |
| `E01` | 测试环境与版本信息 | 操作系统、`go version`、`git rev-parse --short HEAD`（Commit SHA）、Fast-Https 版本号及 `wafverify` 汇总输出或 `env.json` | 每次验收必交（1 份） |
| `E02` | WAF 配置与模式状态 | 当前 `waf.mode`（`disabled`/`monitor`/`enforce`）、启用的 `detectors` 列表及阈值配置（`block_threshold`/`log_threshold`） | 三模式切换前必交 |
| `E03` | 攻击请求发起证据 | 实际执行的 `curl` 命令或 `wafverify` 请求明细（含 Method、Path、请求头及无害化样本标识） | 手工复现或失败复现必交 |
| `E04` | 客户端 HTTP 响应状态 | 明确的 HTTP 状态行（`disabled`/`monitor` 为 `200 OK`，`enforce` 为 `403 Forbidden`）及时间戳 | `WAF-001`~`WAF-012` 必交 |
| `E05` | Fast-Https WAF 安全日志 | `logs/safe.log` 中对应的完整 JSON 行（包含 `event_type`、`path`、`detectors`、`score`、`mode`、`action`、`blocked`、`time`） | `WAF-001`~`WAF-012`、`LOG-001`~`LOG-002` 必交 |
| `E06` | 模拟后端接收行为对照 | `logs/backend_received.jsonl` 或模拟后端终端输出，清晰证明 `disabled`/`monitor` 收到请求而 `enforce` 未收到请求 | `WAF-001`~`WAF-012` 必交 |
| `E07` | 正常业务放行与性能对照 | `FP-001` 12 项正常请求全部 `HTTP 200`（误报 `0`）及 `PERF-001` 四档并发 `perf.csv`（`errors=0`） | 每次验收必交 |

### 4.2 截图命名规范

所有测试截图必须统一采用以下命名格式，禁止使用 `微信截图_1.png`、`image.png` 等无语义文件名：

```text
<测试编号>_<证据编号>_<测试模式>_<时间>.png
```

命名示例：
- `WAF-001_E04_enforce_20261229.png`（WAF-001 在 enforce 模式下的客户端 HTTP 403 响应截图）
- `WAF-001_E05_enforce_20261229.png`（WAF-001 在 enforce 模式下的 `safe.log` 拦截日志截图）
- `WAF-001_E06_enforce_20261229.png`（WAF-001 在 enforce 模式下的模拟后端未接收对照截图）
- `SUMMARY_E01_all_20261229.png`（测试环境、版本与全量执行汇总截图）
- `FP-001_E07_enforce_20261229.png`（正常业务误报集验证截图）
- `PERF-001_E07_enforce_20261229.png`（四档并发性能对照截图）

若将同一用例的 `E04`、`E05`、`E06` 在单张高清图中并排完整呈现，可命名为：`WAF-001_E04_E05_E06_enforce_20261229.png`。

### 4.3 开发人员自测参考样例图与合格要素说明

以下两张截图为开发人员自测阶段生成的参考样例，用于向测试人员直观展示**合格截图应包含哪些信息**（测试人员独立验收时请重新生成并提交本人实测截图）：

#### 参考样例 1：WAF-001 SQL 注入三模式对照（覆盖 E04 + E05 + E06）

![样例：WAF-001 SQL 注入三模式对照](./security-evidence/screenshots/WAF-001_E04_E05_E06_sqli_3mode_20261229.png)

**合格截图关键要素核对**：
- 顶部或头部明确标出用例编号（`WAF-001`）、Fast-Https 版本、Commit SHA 与时间戳。
- 完整展示 `disabled`、`monitor`、`enforce` 三种模式下的 HTTP 状态码（`200` / `200` / `403`）。
- 清晰展示模拟后端是否收到请求（`backend=true` / `true` / `false`），证明拦截真正发生于转发之前。
- 附带 `logs/safe.log` 的真实 JSON 片段，可见 `detectors`、`score`、`mode`、`blocked` 字段且未泄露查询参数密钥。

#### 参考样例 2：FP-001 正常业务放行与 PERF-001 性能对照（覆盖 E07）

![样例：FP-001 正常业务放行与性能对照](./security-evidence/screenshots/FP-001_PERF-001_E07_benign_and_perf_20261229.png)

**合格截图关键要素核对**：
- 完整列出 `FP-001-01` 至 `FP-001-12` 全部 12 项正常请求的 HTTP 状态码与放行结论，明确误报率统计。
- 完整展示 `waf_disabled`、`waf_monitor_13`、`waf_enforce_6`、`waf_enforce_13` 四档并发的 QPS、平均/分位延迟与 `errors=0`。

---

## 第 5 章 测试结果反馈模板与汇总表

### 5.1 单用例测试反馈模板（可直接复制填写）

测试人员在提交单项验收结果或上报失败缺陷时，请直接复制下表并完整填写全部 16 个字段：

| 字段名称 | 填写内容（示例或待填） |
| :--- | :--- |
| 1. 测试人员 | `（填写姓名 / 工号）` |
| 2. 测试日期 | `YYYY-MM-DD HH:MM` |
| 3. Fast-Https 版本 | `V1.7.1` |
| 4. Commit SHA | `（git rev-parse --short HEAD 输出）` |
| 5. 测试编号 | `WAF-001` |
| 6. 测试环境 | `OS / Arch / Go 版本 / 路径 A 或路径 B` |
| 7. WAF 模式 | `disabled / monitor / enforce` |
| 8. 预期结果 | `enforce 模式下返回 HTTP 403、写入 waf_block 日志且后端未收到请求` |
| 9. 实际结果 | `（如实填写观察到的现象）` |
| 10. HTTP 状态码 | `403`（或实际状态码） |
| 11. WAF 日志 | `（粘贴 safe.log 对应 JSON 行，或填写“无”）` |
| 12. 后端是否收到请求 | `否（backend_received=false）` / `是（backend_received=true）` |
| 13. PASS/FAIL | `PASS` / `FAIL` |
| 14. 截图路径 | `WAF-001_E04_enforce_20261229.png; WAF-001_E05_enforce_20261229.png; WAF-001_E06_enforce_20261229.png` |
| 15. 问题描述 | `（PASS 填“无”；FAIL 详细描述漏报/误报/日志异常现象）` |
| 16. 复现步骤 | `（提供可一键执行的 wafverify 参数或完整 curl 命令）` |

### 5.2 独立验收测试汇总表

测试团队完成本轮验收后，请填写以下汇总表并连同截图压缩包、`results/matrix.csv`、`manifest.json` 一并归档回传：

| 汇总指标 | 统计值（测试人员填写） | 说明 / 验收基准 |
| :--- | :--- | :--- |
| 测试用例总数 | `25`（矩阵总计 60 行） | 12 项 WAF + 11 项安全能力 + FP-001 + PERF-001 |
| 已执行用例数 | `[   ]` | 原则上应为 `25` |
| 通过（PASS）数 | `[   ]` | 全部符合预期且三方证据齐全 |
| 失败（FAIL）数 | `[   ]` | 含漏报、误报、日志异常、绕过等 |
| 未执行用例数 | `[   ]` | 若 > 0 必须说明原因 |
| 误报数（False Positive） | `[   ] / 12` | 验收目标：`0 / 12 (0.0%)` |
| 漏报数（False Negative） | `[   ] / 12` | 验收目标：`0 / 12 (0.0%)` |
| 截图完整率 | `[   ]%` | 验收要求：`100%`（E01~E07 齐全且命名合规） |
| 待修复问题列表 | `（列出所有 FAIL 用例编号与工单号，无则填“无”）` | 所有 FAIL 项均须进入第 6 章闭环 |

---

## 第 6 章 测试失败后的修复闭环与交接签收

### 6.1 测试失败后的标准修复闭环流程

任何测试编号（含漏报、误报、日志脱敏失败、配置重载降级等）一旦判定为 `FAIL`，必须严格遵循以下闭环流程处理，**严禁口头修复后直接关闭缺陷**：

```mermaid
flowchart TD
    S1["1. 测试人员提交失败证据 (单用例反馈表 + 失败截图 + 原始日志)"] --> S2["2. 安全开发负责人复现问题 (核对 Commit SHA 与环境)"]
    S2 --> S3["3. 根因分析 (区分规则漏报 / 误报 / 协议解析 / 配置加载问题)"]
    S3 --> S4["4. 编写修复代码并补充自动化单元测试"]
    S4 --> S5["5. 本地全量回归测试 (go test + tools/wafverify)"]
    S5 --> S6["6. 提交独立原子化 Commit 与 PR (禁止混杂无关改动)"]
    S6 --> S7["7. 通知测试人员在修复后 Commit 上独立重测"]
    S7 --> S8{"8. 重测是否全部 PASS 且无新误报?"}
    S8 -->|"否 (仍失败或引入回归)"| S1
    S8 -->|"是"| S9["9. 测试人员重新提交重测通过截图与新反馈表"]
    S9 --> S10["10. 缺陷关闭并更新验收汇总表"]
```

### 6.2 交接与验收签收栏

| 阶段 | 责任角色 | 当前状态 | 负责人 / 签字 | 日期 | 备注与证据位置 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| 开发人员自测 | 安全开发负责人 | **已完成** | 马曦晨（GoLang-King） | `2026-12-29` | 60/60 PASS，证据见 [`security-evidence/`](./security-evidence/README.md) |
| 手册与工具交接 | 安全开发负责人 | **已交付** | 马曦晨（GoLang-King） | `2026-12-29` | 交付 `tools/wafverify` 与本手册 `v2.0` |
| 测试团队独立验收 | 独立安全测试工程师 | **待执行 / 待签收** | `________________` | `____-__-__` | 待独立执行并提交 `E01`~`E07` 截图与第 5 章汇总表 |
| 验收结论复核 | 项目 / QA 负责人 | **待签收** | `________________` | `____-__-__` | 确认截图完整率 `100%` 且无未关闭 `FAIL` 项 |


---

## 第七章 V8.0 新增专项验收指南：三类核心回归与服务级热重载（2026-12-30）

> **交接说明**：本章基于 `ncepu-iDealStudio/Fast-Https` `develop` Commit `78fe905ae0f3d3fedb5e8ab9c68acb397d9927e6`（已合入 PR #85、#87、#88），供独立测试人员在隔离 Linux 环境中一键复现 V8.0 新增的两项核心 P0 验证，并明确回传与签收标准。

### 7.1 一键复现命令（无需修改仓库 `config/fast-https.json`）

```bash
# 1. 确认基线版本与 Go 工具链（需 go1.27.5）
git rev-parse HEAD
go version

# 2. P0-A：执行 SQLi / XSS / CMDi 单检测器隔离 + H1/H2 服务级三模式回归（36 观测点）
go test -race -v -count=1 ./modules/appfirewall -run TestCoreDetectors

# 3. P0-B：执行真实 Linux 服务进程 WAF 跨模式四阶段热重载 E2E（两轮独立启动，32 观测点）
# 注意：需确保 127.0.0.1:9088 未被其他 Fast-Https 实例占用
FASTHTTPS_E2E_WAF_RELOAD=1 \
FASTHTTPS_WAF_RELOAD_EVIDENCE_DIR=/tmp/fasthttps-v8-reload-evidence \
go test -timeout 60s -v -count=1 ./tests/client_test -run TestWAFServiceCrossModeReloadE2E

# 4. 合法业务误报回归（18 类 × H1/H2 × 3 模式 = 105 子测试）
go test -race -v -count=1 ./modules/appfirewall -run TestWAFBenignCorpus

# 5. 离线事件归因复核（从 safe.log 提取一条 waf_block 的 request_id）
go run ./tools/wafhealth --request-id "<REQUEST_ID>" < /tmp/fasthttps-v8-reload-evidence/round_1/safe.log.jsonl
```

### 7.2 V8.0 四阶段服务级热重载验收核对清单

测试人员运行上述第 3 条命令后，核对 `/tmp/fasthttps-v8-reload-evidence/phases.json`、`observations.json` 与 `round_1/safe.log.jsonl`：

| 阶段 | 必查项 | 预期结果 | 截图要求 |
| :--- | :--- | :--- | :--- |
| **A 初始 (`monitor`)** | PID、`config_generation=0`、`waf.mode=monitor` | H1/H2 策略对照与正常业务均 `200`，后端收达 `1`，`safe.log` 见 `waf_monitor` | `RELOAD-A_E01_monitor_YYYYMMDD.png` |
| **B 合法切换 (`enforce`)** | 同一 PID、`config_generation=1`、`waf.mode=enforce`、CLI 退出码 `0` | H1/H2 策略对照 `403` 且后端收达 `0`（`waf_block`）；正常业务 `200` | `RELOAD-B_E04_enforce_YYYYMMDD.png` |
| **C 无效更新（保留 B）** | CLI 预检非 0 退出 + 直接 `SIGINT` 后 `reload_failed_total=1`、`config_generation` 仍为 `1`、`waf.mode` 仍为 `enforce` | H1/H2 策略对照仍 `403` 且后端收达 `0`；正常业务持续 `200` | `RELOAD-C_E05_invalid_YYYYMMDD.png` |
| **D 恢复 (`monitor`)** | 同一 PID、`config_generation=2`、`waf.mode=monitor`、配置 SHA-256 与 A 一致 | H1/H2 策略对照恢复 `200` 且后端收达 `1`（`waf_monitor`） | `RELOAD-D_E07_restore_YYYYMMDD.png` |

### 7.3 V8.0 独立 QA 回传与签收表（严格区分开发自测与独立验收）

| 验收项 | 开发自测状态（马曦晨，`78fe905`） | 独立 QA 复测结果 | 独立 QA 签字 / 日期 | 缺件或失败说明 |
| :--- | :--- | :--- | :--- | :--- |
| P0-A SQLi (CWE-89) 组件+服务回归 | **开发自测通过**（隔离 `sqli` + H1/H2） | `PASS / FAIL / 未测` | `__________` | 真实授权渗透案例待补 |
| P0-A XSS (CWE-79) 组件+服务+文档复核 | **开发自测通过**（含 `document_rechecked`） | `PASS / FAIL / 未测` | `__________` | 真实授权渗透案例待补 |
| P0-A CMDi (CWE-78) 组件+服务回归 | **开发自测通过**（排除他规代触发） | `PASS / FAIL / 未测` | `__________` | 真实授权渗透案例待补 |
| P0-B 服务级四阶段跨模式热重载（2 轮） | **开发自测通过**（32/32 观测点） | `PASS / FAIL / 未测` | `__________` | 需附 4 阶段原始截图 |
| 18 类合法业务误报回归（105 子测试） | **开发自测通过**（0 误报） | `PASS / FAIL / 未测` | `__________` | — |


---

## 第八章 V9.0 新增功能与全量 13 类检测器验收指引（2026-12-31）

> **交接说明**：本章基于 `ncepu-iDealStudio/Fast-Https` `develop` Commit `06ce3f1b94b6e1f71cd24eebb954edb74c4d262d`（已合入 PR #90 ~ #95），供独立测试人员一键验收 V9.0 新增的 `server.config_sha256`、`security.request_id_header` 与其余 10 类 WAF 检测器回归。

### 8.1 一键复现与验收命令

```bash
# 1. 验证 P0-01 脱敏配置摘要（单元测试 + 敏感泄露检查 + 并发 + 性能基准）
go test -race -v ./config/internal/model -run "TestEffectiveConfigSHA256|TestCanonicalRedactedConfig"
go test -bench=BenchmarkEffectiveConfigSHA256 -benchmem ./config/internal/model
go test -race -v ./runtime/metrics -run TestSnapshotIncludesConfigSHA256AndRetainsOnFailure

# 2. 验证 P0-01 + P0-B 真实进程四阶段热重载配置摘要一致性（需 127.0.0.1:9088 空闲）
FASTHTTPS_E2E_WAF_RELOAD=1 \
FASTHTTPS_WAF_RELOAD_EVIDENCE_DIR=/tmp/fasthttps-v9-reload-evidence \
go test -timeout 60s -v -count=1 ./tests/client_test -run TestWAFServiceCrossModeReloadE2E

# 3. 验证 P0-02 可选 X-Request-ID 回传、防伪造/防缓存泄露及日志关联
go test -race -v ./modules/appfirewall -run TestRequestIDCorrelationAcrossH1H2AndModes

# 4. 验证全部 13 类检测器单检测器隔离回归与 18 类合法业务零误报
go test -race -v ./modules/appfirewall -run "TestCoreDetectors|TestRemainingTenDetectorsRegression|TestWAFBenignCorpus"
```

### 8.2 V9.0 独立 QA 验收回传表

| 验收编号 | 验收项目 | 开发自测状态（马曦晨） | 独立 QA 结论 | 独立 QA 签字 / 日期 | 备注 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| V9-QA-01 | P0-01 `server.config_sha256` 脱敏、切换、失败保留与恢复 | **开发自测通过**（PR #91/#92） | `PASS / FAIL / 未测` | `__________` | 核对 `phases.json` 四阶段摘要 |
| V9-QA-02 | P0-02 `security.request_id_header` 开关、防伪造与 `wafhealth` 联用 | **开发自测通过**（PR #93/#95） | `PASS / FAIL / 未测` | `__________` | 核对 403 响应头与 `safe.log` 一致 |
| V9-QA-03 | 其余 10 类 WAF 检测器隔离回归与正常业务零误报 | **开发自测通过**（PR #94） | `PASS / FAIL / 未测` | `__________` | 真实授权渗透案例待独立补充 |
