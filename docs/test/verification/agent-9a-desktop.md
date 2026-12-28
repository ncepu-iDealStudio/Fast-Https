# 任务 9A　Windows 桌面接入验证

覆盖[开发计划 9A](../../develop/plans/agent-task-9-desktop-plan.md#9a)。以 `develop` 的 `e8c3120` 为代码基线，使用本地构建的四个 Windows 程序。全部业务测试使用独立目录和临时站点。未接入飞书、模型或其他外部账号。

## 结果

| 验证场景 | 结果与边界 |
| --- | --- |
| 真实窗口首次启用 | 用独立文件名运行本地生产构建，核对实例目录，启动网站，进入智能运维，保留 5 秒默认间隔和手动启动，预览通过后确认。CLI 返回 Agent 在线、采集成功、样本新鲜，测试站点 HTTP 200。界面计时工具超时，未获取可靠的点击到显示耗时 |
| 真实窗口退出与重开 | 管理端显示「已核实本机采样与 Agent 心跳」。选择「仅退出管理界面」后站点 HTTP 200。重新打开同一测试程序，自动回到智能运维页，三个组件 PID 均不变，时间戳继续更新。再选「退出并停服」后，三个组件、守护进程和管理窗口均已退出，9088 及测试网站端口均释放 |
| 三进程隔离联调 | 从桌面 Go 接口确认启用到首次核实样本，最后一轮约 1.98 秒，采样周期设为 2 秒。耗时包含写配置、Monitor 切换和 Agent 启动，不含前端轮询。单次结果不代表性能保证 |
| 单独控制 | 重复启动保持原 PID。单独重启 Agent 时网站和 Monitor 的 PID 未变化。停用 Agent 后网站仍返回 HTTP 200。随服务启动开关可单独保存，Windows 重载后新服务重新通过样本核验 |
| 配置兼容 | 预览不创建配置、不改已有文件。仅修改启动偏好保留原有采样周期。自定义输出和状态目录联调成功。只读文件、预览后改动、超时冲突和目录错配均被拦截。临时文件替换保留无关字段 |
| 进程归属 | 测试程序从其他路径访问本实例状态库时，桌面识别到外部心跳并拒绝停服。PID 复用用不同创建时间模拟。移走临时实例的 PID 文件模拟守护重启间隙，管理端拒绝误报停服。未强制制造真实崩溃 |
| 两个真实站点 | 第二个实例的网站使用独立端口，运行接口被第一个实例占用。第二个实例未启动采集，不会把第一个实例的采样当成自己的。停止第一个实例前后，第二个站点均返回 HTTP 200 |
| 中英文交互 | 本地 Vite 页面使用模拟 Wails 接口。两种语言均通过预览、取消、确认、独立退出选项可见、停服失败保留窗口和单独停用。未向系统注册测试服务 |
| 安装脚本 | 两个安装器的静态检查通过，向导 `wizard.ps1 -SelfTest` 通过。升级和卸载遇到目标目录程序占用时要求先停服，不再按进程名结束其他目录的程序 |

## 复现隔离联调

使用一组同版本的程序。测试从指定目录复制三个程序到新临时目录，启动真实进程。若本机 9088 已占用，测试会拒绝开始。

```powershell
$bin = Join-Path $env:TEMP ("fast-https-9a-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $bin
go build -o "$bin/fast-https.exe" .
go build -o "$bin/fast-https-monitor.exe" ./monitor
go build -o "$bin/fast-https-agent.exe" ./agent
$env:FASTHTTPS_9A_BIN = $bin
Push-Location desktop
go test ./internal/view -run TestDesktopAgentLifecycle -count=1 -v
Pop-Location
Remove-Item Env:FASTHTTPS_9A_BIN
```

自动化用例见 [agent_integration_test.go](../../../desktop/internal/view/agent_integration_test.go)、[agent_test.go](../../../desktop/internal/view/agent_test.go)、[monitor_test.go](../../../desktop/internal/view/monitor_test.go)、[stop_server_test.go](../../../desktop/internal/view/stop_server_test.go) 和 [settings_test.go](../../../monitor/settings_test.go)。

已通过主模块 `go test ./...`、`go vet ./...`、`go vet -tags=rpm ./...` 和桌面模块的测试、静态检查与构建。已重新生成 Wails 绑定和使用手册。前端直接用 Node 执行项目的文案校验脚本、`vue-tsc` 和 Vite 生产构建，均通过。

## 待补验

- 当前环境缺少 NSIS 编译器。需在干净的 Windows 环境验证正式安装包的首次安装、同目录升级、保留已有配置与卸载。另一实例应始终可访问。
- 窗口自动化没有提供可操作的系统托盘。仍需核对托盘隐藏、从托盘恢复、原生菜单取消与确认，以及离线和受限账号场景。只读文件用例没有覆盖所有 Windows ACL。
- 本机缺少 GCC，开启 CGO 后仍无法运行 Go 竞态检测。普通测试通过不等于竞态检测通过。
- 桌面通知设置入口尚未交付。9A 中模型、通知和卡死恢复保持关闭，已有外部托管配置由原托管程序负责。

---

## 2026-12-28 真实四件套打包与无模型解压态实机复核

在 Windows（Go + WinLibs GCC 16.2.0 + Node v26.15.1 + NSIS v3.11 + Wails v3.1.0）下完成真实编译打包与无模型隔离首启实测：

- **四件套与安装包产物编译**：`fast-https.exe`（34.96 MB）、`fast-https-monitor.exe`（10.08 MB）、`fast-https-agent.exe`（16.95 MB）、`fast-https-desktop.exe`（`-tags production`，16.00 MB）及 LZMA 压缩安装包 `fast-https-setup.exe`（37.78 MB，48.1%）全部通过 `makensis v3.11` 实机编译（同时修复 `tests/packaging/desktop_nsi_test.go` 缺失 `config/fast-https.json` 夹具）。
- **无模型便携解压态首启耗时**：隔离目录无模型、无飞书、默认只读启动 `Server + Monitor + Agent`，`GET /runtime` 就绪耗时 **272 ms**，首条有效样本（`agent_status=online`、`collection=ok`）耗时 **1,386 ms（1.39 秒）**，远低于 60 秒体验目标；全程外发请求数为 **0**。
- **仍需管理员 UAC / 桌面手动项**：双击运行 `fast-https-setup.exe` 写入 `Program Files` / `HKLM` 注册表的全新安装与覆盖升级，以及原生系统托盘右键退出与恢复窗口交互。
