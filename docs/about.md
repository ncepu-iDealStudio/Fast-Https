# Fast-Https 启动与运行逻辑

本文以当前代码实现为准，说明 Fast-Https 从进程启动、配置加载、创建监听器，到处理 HTTP/HTTPS/H2 请求和配置重载的主要路径。建议结合文中的代码入口阅读。

## 1. 总体流程

```mermaid
flowchart TD
    A[fast-https.go main] --> B[Cobra RootCmd]
    B --> C{命令}
    C -->|start 或无参数| D[PreCheckHandler]
    D --> F[InitSystem]
    F --> G[config.Init]
    F --> H[日志、证书、缓存、安全初始化]
    G --> I[ServerInit]
    H --> I
    I --> J[按端口创建 Listener 和 HostMap]
    J --> K[initModules]
    K --> L[Server.Run]
    L --> M[Accept 连接]
    M --> N{监听器类型}
    N -->|HTTP 或 HTTPS| O[events.HandleEvent]
    N -->|配置为 H2| P[events.H2HandleEvent]
    O --> Q[解析请求、Host/Path 路由]
    P --> R[解析 H2 stream 并构造 Event]
    R --> Q
    Q --> S[安全检查、认证、模块过滤器]
    S --> T[静态、代理、重写等处理器]
    T --> U[写回响应或复用连接]
```

## 2. 进程入口与命令

入口位于 [`fast-https.go`](../fast-https.go)。程序只创建并执行 `cmd.RootCmd()`；控制台日志级别由 `infra/logging` 的默认值（`info`）决定。命令由 [`cmd/commands.go`](../cmd/commands.go) 分发：

| 命令 | 当前行为 |
| --- | --- |
| `start` | 预检查、系统初始化、启动服务器；非 Windows 平台随后调用 daemon 实现 |
| 无参数 | 与 `start` 相同 |
| `stop` | 读取 PID 文件并对进程调用 `os.Kill` |
| `reload` | 先用 `config.ValidateConfigFile()` 预检；通过后读取 PID 并发送平台对应的重载信号，失败则直接返回原因、运行中的配置保持不动 |
| `status` | 读取 `fast-https.pid`。进程在运行时打印 pid 并以 0 退出；没有 pid 文件，或文件里的 pid 已经没有对应进程时，以非 0 退出 |

启动路径在 `StartHandler`：先执行 `PreCheckHandler`，再调用 `initialization.InitSystem()`、`server.ServerInit()` 和 `Server.Run()`。容器、systemd 托管或设了 `FASTHTTPS_FOREGROUND=1` 时不走 daemon 步骤。

## 3. 启动检查与系统初始化

### 3.1 启动前检查

`PreCheckHandler` 依次进行以下工作：

1. 调用 `config.CheckConfig()` 校验主配置以及 include 配置。配置验证检查 JSON 结构、至少一个 server/location、监听端口、代理地址、TLS 文件和 include 路径等必要条件。
2. 调用 `server.ScanPorts()`。
3. 检查 PID 文件：如果 PID 对应进程仍在运行则终止本次启动；没有 PID 文件或进程已经退出时允许继续。

**实现注意：** 当前 `ScanPorts()` 通过 `listener.FindOldPorts()` 检查进程内的 `listener.GLisinfos`，并非直接遍历主配置中的所有端口。在新进程启动时该列表通常还为空，因此实际端口冲突仍可能直到创建监听器时才被发现。

### 3.2 `InitSystem` 初始化顺序

系统初始化位于 [`init/init.go`](../init/init.go)：

1. `config.Init()` 读取运行配置并加载 MIME 类型映射。
2. `logging.Open()` 打开 system/access/error/safe 四个 JSON 日志文件。
3. `CertInit()` 初始化本地 CA；对于启用 SSL 的 server，如果默认证书文件不存在则尝试生成证书。
4. 从磁盘加载代理缓存，并启动定期过期清理 goroutine。
安全模块不在这里初始化。`cmd.RegisterServices` 把 `safe.Init` 交给 `core.Services.AfterListen`。`ServerInit()` 创建监听器之后调用它，重载成功后会再调用一次，按当前 location 重建限流计数。

ACME 证书管理器同样挂在 `AfterListen`（`certmanager.Reconcile`）：必须等监听建立、自签证书就位之后再开始后台申请，否则首次握手会被证书申请阻塞。启动与 reload 走同一个入口——reload 时按 `acme` 段差异决定是否停旧起新，配置没变就不打断 certmagic 的续期调度。

挑战应答靠两个数据面钩子：`core.Services.HandleEarlyRequest` 负责 `http-01`，`listener.RegisterTLSALPNProvider` 负责 `tls-alpn-01` 握手；`acme.enabled` 为假时两者都不挂。它们在 `core.Services.BeforeListenReload`（`certmanager.ReconcileHooks`）里按新配置重新对齐，必须早于监听器重载——`listenSsl` 构造 `tls.Config` 时读 `TLSALPNEnabled()`，晚了新建的监听器就不会通告 `acme-tls/1`。

### 3.3 配置来源和路径

运行时主配置路径由 `config.CONFIG_FILE_PATH` 决定，默认是 `./config/fast-https.json`；MIME 文件默认是 `./config/mime.json`。根配置通过 `http.server` 定义站点，通过 `http.include` 引入额外 JSON 配置；被 include 的文件描述单个 server。加载后的结构保存在全局 `config.GConfig` 中。

`LoadFile` 在监听前把站点 root、证书、日志目录、`error_page` 与 include 路径转成绝对路径。相对路径按内容类型选基准（`config/internal/model/base_dir.go` 与 `config/internal/model/base_dir_rpm.go` 各一套）：配置与证书相对 ETC 目录，站点与错误页相对 DATA 目录，日志相对工作目录。归档构建的四个基址都在 `./` 下（`./config`、`./`、`./logs`），带 `rpm` tag 的发行版构建分属 `/etc/fast-https`、`/usr/share/fast-https`、`/var/log/fast-https`、`/run/fast-https`。`reload` 的预检用同一套基准，因此从任意工作目录启动或校验都指向同一份资源。Unix 上的 `start` 在容器外会把服务转到后台，做法是**重新 exec 自己**（`cmd/daemon_unix.go`：`Setsid` 独立会话、stdio 指向 `/dev/null`），而不是 fork 后继续跑 Go 代码——fork 出的子进程继承父进程的多线程与运行时锁状态，可能卡在启动阶段。父进程等子进程写好 pid 文件后退出，pid 由真正提供服务的进程写入 `fast-https.pid`。容器里存在 `/.dockerenv` 或 `/run/.containerenv`、systemd 托管（`INVOCATION_ID`）、或者设置了 `FASTHTTPS_FOREGROUND=1` 时，进程保持前台。

进程不额外开放调试端口：`dev` 子命令已移除，需要剖析时用 `go test -cpuprofile` / `-memprofile` 产出 profile。

## 4. 从配置到监听器

监听器由 [`runtime/listener/listener.go`](../runtime/listener/listener.go) 中的 `ListenWithCfg()` 创建，主要经过以下转换：

1. `SortByPort()` 按 `listen` 配置中的端口合并监听器，并根据 `ssl`、`h2`、`tcp` 标记确定监听类型。
2. `processListenData()` 将每个 server/location 转成 `ListenCfg`。其中 `location.url` 会编译为正则表达式；代理地址、静态目录、证书、认证、安全和缓存配置也随之装入。
3. `processHostMap()` 按 `server_name:port` 建立虚拟主机到 location 列表的映射。
4. TCP 监听器绑定 `0.0.0.0:<port>`；SSL 监听器在 TCP listener 上包装 TLS。每个 listener 保存连接处理上下文以及取消函数，供关闭和重载使用。

监听器的 `LisType` 用于后续选择连接处理方式：普通 TCP/HTTP、TLS，以及配置为 H2 的监听路径。TLS 配置由 `tls.LoadX509KeyPair` 加载；证书和私钥路径来自相应 server 配置。

## 5. 连接与请求处理

### 5.1 接收连接

`Server.Run()` 为每个 listener 启动一个 `serveListener` goroutine，然后阻塞等待退出信号。`serveListener` 循环调用 `Accept()`，每接受一个连接就启动独立 goroutine：

- `LisType == 10`：调用 `events.H2HandleEvent()`。
- 其他类型：调用 `events.HandleEvent()`。

监听器上下文被取消时会关闭 listener，`Accept()` 随之返回，接受循环退出。HTTP/1.1 连接在同一取消下关闭正在读的套接字，处理 goroutine 返回。`Event.Close` 只执行一次。

### 5.2 HTTP/1.x 事件链

普通连接处理位于 [`runtime/events/events.go`](../runtime/events/events.go)：

1. 创建 `core.Event`，执行连接过滤器，包括安全限流/黑名单检查。
2. 读取请求数据并解析 request line、headers 和 body。带 `Content-Length` 时按长度读完。`Transfer-Encoding: chunked` 按块解码，块错误或超过 `max_body_size` 时关闭连接。`HEAD` 在写出时保留头和 `Content-Length`，不写正文。
3. `RequestFilter` 按 Host 查找虚拟主机，再按配置顺序逐个匹配 `location.url` 正则。命中后得到该 location 的 `ListenCfg`。
4. 对命中的 location 执行安全计数、认证检查，并根据 `ListenCfg.Type` 从 `core.Handler` 处理器表中取出解析、过滤和请求处理函数。
5. 执行模块过滤器，再进入对应请求处理器，生成或直接写出响应。
6. 根据请求/响应的连接语义决定关闭连接或继续处理下一次请求。解析失败、读超时、请求体过大、写失败和上下文取消都会离开这个循环，并由同一次 `Close` 关掉连接。

当前核心处理器由 `cmd.RegisterHandlers` 在监听前注册：

| location 类型 | 处理模块 | 主要行为 |
| --- | --- | --- |
| `local` | `modules/static` | 根据 root/index/try 查找并返回静态文件。`zip` 含 gzip 且客户端接受 gzip 时压缩正文。`error_page.not_found` 可读时替换 404 正文 |
| `proxy` + HTTP/HTTPS upstream | `modules/proxy` | 转发请求、读取上游响应并返回；可应用 proxy header、应用防火墙和缓存配置。拨号失败时，`error_page.proxy` 可读则替换默认 500 正文 |
| `rewrite` | `modules/rewrite` | 返回重定向响应 |
| `devmod` | `modules/dev_mod` | 开发模块处理 |

`cmd.RegisterHandlers` 在 `start` 进入 `ServerInit` 之前，调用静态、代理、重写和开发模块的 `Register`，通过 `core.RegisterHandler` 登记处理器。WebSocket upgrade 在 HTTP 解析过滤阶段识别，之后由监听过滤器交给 WebSocket 模块。TCP 代理则按 TCP 类型的监听器在 HTTP 解析前分流。

### 5.3 HTTP/2 事件链

H2 连接由 [`runtime/events/events_h2.go`](../runtime/events/events_h2.go) 处理：读取 H2 connection preface，启动帧写循环并读取 SETTINGS/stream 帧。类型大于 `0x9` 的帧丢掉载荷后继续读。HPACK 索引非法时，该流发出 `RST_STREAM`（`COMPRESSION_ERROR`）并关闭。写出 DATA 时若对端窗口不够，写循环停止并关闭连接。每个 stream 在 callback 中转换成 `core.Event` 和 H2 request，再复用普通的 `EventHandler()` 完成 Host/Path 路由、安全检查、认证和模块分发。响应通过 HEADERS/DATA frame 写回；监听器关闭时尝试对 H2 连接做限时 graceful close。

## 6. 停止与配置重载

### 停止

`stop` 命令读取 PID 文件并调用 `process.Signal(os.Kill)`。这不是由 `Server.SigHandler()` 接收的信号；在 Unix 上 `os.Kill` 对应不可捕获的强制终止。`SIGTERM` 和 `SIGQUIT` 先取消各监听上下文，停止 `Accept`，并最多等待 5 秒让已跟踪的处理协程退出，然后 `Run` 返回。时限到了就退出。`SIGINT` 在各平台都调用 `Reload()`。

### 重载

`reload` 命令向 pid 发送 `SIGINT`。Windows 上先发 Ctrl+Break，再试 Ctrl+C。服务器收到后调用 `Server.Reload()`：

1. 清空并重新加载配置。文件无效时保留上一份配置，不继续切换监听。
2. 配置加载成功后，按当前 `log_root` 重新打开 `system.log`、`access.log`、`error.log`、`safe.log`。新目录打不开时保留原来的四个文件，并继续切换监听。
3. 对比新旧端口，区分新增、移除和保留端口。
4. 相同端口且监听类型不变时复用 listener，并更新 `Cfg`/`HostMap`。
5. 移除端口时取消上下文并关闭 listener。接受循环和该端口上尚未结束的 HTTP/1.1 连接随之退出。新增端口建立 listener 并启动 accept goroutine。
6. 再次初始化安全模块和动态日志。限流计数按新的 location 重建。

同一端口且仍是 SSL 时，监听套接字不重新绑定。新的证书文件能解析时，下一次 TLS 握手使用新证书。证书文件缺失时，配置重载被拒绝，原来的监听和证书保持不变。

## 7. 阅读代码的推荐顺序

1. [`fast-https.go`](../fast-https.go) → [`cmd/commands.go`](../cmd/commands.go)：入口、命令与启动前检查。
2. [`init/init.go`](../init/init.go) → [`config/config.go`](../config/config.go)：系统初始化和配置转换。
3. [`runtime/server/server.go`](../runtime/server/server.go) → [`runtime/listener/listener.go`](../runtime/listener/listener.go)：服务生命周期和 socket 监听。
4. [`runtime/events/events.go`](../runtime/events/events.go) → [`runtime/filters/filters.go`](../runtime/filters/filters.go) → [`core/event.go`](../core/event.go)：请求解析、路由与处理器注册。
5. 按需继续阅读 `modules/static`、`modules/proxy`、`modules/rewrite`、`modules/safe` 和 `runtime/events/events_h2.go`。
