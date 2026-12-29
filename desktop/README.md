# Fast-Https Desktop（Wails v3）

本机图形化管理端。**单窗口 + 后台托盘**：从 Windows 开始菜单或 Linux 应用菜单点开；点窗口关闭按钮会弹窗询问「隐藏到后台 / 直接退出 / 取消」，隐藏后程序继续在托盘运行，左键单击托盘图标可显示／隐藏主界面。弹窗里的「直接退出」默认只结束管理端进程，不停止服务与 Monitor；需要一并停服时勾选弹窗里的「同时停止 fast-https 服务与 Monitor」（默认不勾，停止失败会留在弹窗提示且不退出）。托盘菜单同时提供「退出管理端」（不停服）与「退出并停止本实例」（确认后依次停止 Agent、Monitor 和网站服务）。Windows 下从监控中心启动网站后，进入「智能运维」检查程序和采集状态，预览并启用本机只读诊断；只停 Agent 会保留网站和 Monitor，归属不明时请先通过原托管工具处理。详见[首次启用与退出](../docs/feature/22-ai-agent.md#windows-桌面首次启用)。

- Wails v3 CLI：`v3.1.0`（`go install github.com/wailsapp/wails/v3/cmd/wails3@latest`，`@latest` 指向周更稳定版，不跟 nightly）
- 独立 Go module `fast-https-desktop`，**不 import 主项目的 `config` 包**，主项目 `go.mod` 不受影响
- 前端：Vue 3 + TypeScript + Pinia + Reka UI + Vite（`frontend/src`），产物编译期 embed 进单文件可执行程序
- 视觉：亮色是文档式「运行报告」，暗色是深石墨「值班台」；导航只保留左侧一列，按钮为克制圆角，选中态用中性淡灰。侧边栏／顶栏与工作区靠底色差区分（无边框线），滚动条弱化为几乎不可见，日志列表占满剩余高度

## 环境

| 依赖 | 版本（本机实测） |
| --- | --- |
| Go | 1.27.1 |
| Node / npm | v24.19.0 / 12.0.2 |
| Wails v3 CLI | 3.1.0 |
| Windows 运行期 | WebView2 Runtime（安装包带引导器） |
| Linux 运行期 | GTK4 + WebKitGTK 6.0（Ubuntu 24.04+ / Debian 13+） |

## 开发模式

`wails3 dev`（或 `wails3 task dev`）会启动 Vite dev server 并打开应用窗口，前端热更新、Go 代码改动自动重新构建，不需要打包。前端服务端口默认 `9245`，由 `WAILS_VITE_PORT` 控制；**同一时间只能跑一个 dev 实例**，重复启动会报 `bind: Only one usage of each socket address...`。

如果窗口里看不到最新改动，先确认只有一份 Vite 在 9245，关掉旧窗口再重跑 `wails3 dev`。加 `-port 9246` 可以换端口另起一个实例。

## 前端验证

改完前端不启 Wails 窗口也能过一遍静态守卫（都已串进 `npm run build`）：

```powershell
cd desktop\frontend
npm run typecheck    # vue-tsc 零错误
npm run i18n:check   # 两份字典 key 一致 + 代码引用全覆盖
npm run build        # 上述两项 + Vite 生产构建
```

`frontend/devtest/` 目前只剩说明：mock `DesktopService` 的点击测试台（`run.mjs`）是 vanilla 前端时代的产物，已随旧代码删除；Vue 版本要补的是 Vitest 组件测试与 Playwright 关键路径用例，覆盖清单见 [REFACTOR-BASELINE.md](frontend/REFACTOR-BASELINE.md) 与 [devtest/README.md](frontend/devtest/README.md)。窗口交互、主题与 Wails GUI 本身仍需在桌面实机点一次。

## 构建

```powershell
cd desktop
npm --prefix frontend install
# 生成 Go → JS bindings（改过 service.go / state.go 的类型后必须重跑）
wails3 generate bindings -clean=true -time-type=Date
npm --prefix frontend run build
go build -tags production -trimpath -ldflags="-w -s -H windowsgui" -o bin/fast-https-desktop.exe .
```

也可以用官方 Taskfile（需要 `task`）：`wails3 build`、`wails3 dev`。

开发时 `wails3 dev` 会起 Vite dev server；`bin/fast-https-desktop.exe` 需要放在**主程序同目录**才能读到配置与调用 CLI。

## 打包

| 平台 | 命令 | 产物 |
| --- | --- | --- |
| Windows NSIS | `wails3 task windows:create:nsis:installer` | `bin/fast-https-desktop-amd64-installer.exe` |
| Linux desktop deb | `wails3 task linux:create:deb` | `bin/fast-https-desktop_<version>_<arch>.deb` |

- NSIS 的组件页里，**桌面快捷方式**与**开始菜单**是两个可勾选、可取消的 Section；`build/package.ps1` 会把对应架构的 `fast-https-desktop.exe` 一起打进安装包，快捷方式指向它。主程序 `fast-https.exe` 是控制台子系统，在 cmd/PowerShell 里会正常等待并输出；双击（无参数）启动时自动隐藏控制台窗口，图形入口只有桌面管理端。
- `MicrosoftEdgeWebview2Setup.exe` 是打包时由 `wails3 generate webview2bootstrapper` 生成的中间产物（已忽略、不入库），走 `wails3 task windows:package` 会自动重新生成；手工跑 `makensis` 前需要先生成它。
- goreleaser 产出的 desktop deb / rpm / apk 是「主程序包 + 桌面端」的完整包：除 `/usr/bin/fast-https-desktop`、图标与 `.desktop` 外，还带 `/usr/bin/fast-https`（与独立主程序包同一个二进制）、`/etc/fast-https` 配置与站点片段、`/usr/share/fast-https` 站点资源、systemd unit、logrotate 与安装维护脚本。离线只装这一个包就能 `fast-https start`，装完在应用菜单可见。它与独立主程序包声明 `Conflicts: fast-https` / `Replaces: fast-https`，避免同一文件被两个包各装一份；实机验证见 `tests/packaging/distro/desktop-deb.sh`。
- `build/package.ps1` 先准备前端与 `.desktop`，再由 goreleaser 用 `purego` 无 CGO 交叉编译 Linux 二进制，产出 `dist/fast-https-desktop_<version>_linux_{amd64,arm64}.{deb,rpm,apk}`；依赖名按格式分别用 Debian / Fedora / Alpine 的 GTK4 + WebKitGTK 6.0 包。Linux 主机上仍可跑 `wails3 task linux:create:deb` 走原生 CGO 构建。`frontend/bindings/` 是 `wails3 generate bindings` 的生成物，已加入 git 忽略——走 `wails3 build` 会自动生成，手工只跑 `npm run build` 前要先执行一次生成命令。

`build/` 已按范围清理：只保留 `appicon.png`、`config.yml`、共通与平台 Taskfile、Windows 图标/NSIS 脚本、Linux nfpm 与 `.desktop` 生成任务。iOS / Android / macOS 打包资产、MSIX、AppImage、RPM/Arch、server mode、Docker 交叉编译与模板占位配置都已删除，Taskfile 的 includes 与任务也同步精简。

## 安装向导与卸载（Windows）

**向导是完全自绘的现代界面，NSIS 只当安装引擎**（引擎 = `build/installer/windows/fast-https.nsi` 的安装段，安装逻辑一行不动）：

- **架构**：双击 `fast-https-<ver>-windows-<arch>-setup.exe` → 隐藏的向导宿主段弹出 `wizard.ps1`（PowerShell 5.1 + WPF 自绘，零额外依赖：圆角卡片、品牌图、胶囊按钮、自定义进度页）→ 点「安装」后向导以 `/S /D=<目录>` 静默调起同一个 exe（引擎模式）→ 向导显示完成页（可直接「运行 Fast-Https Desktop」）。`/S` 手动使用时同一 exe 就是静默引擎。卸载同理：`uninstall.exe`（交互）→ 向导弹自绘卸载确认（明确列出清理范围）→ 静默卸载。
- **中英双语**：向导文案按系统语言切换。
- **调样式工具**：`wizard.ps1 -SelfTest` 无头自检（XAML 与命名元素可加载）；`-PreviewPng x.png [-PreviewScreen welcome|working|done|error] [-Uninstall]` 把界面无头渲染成 PNG，改样式后截图留档，不用手点安装包。
- **品牌图**：欢迎/完成页侧边图（164×314）与页眉图（150×57）由应用图标生成（`desktop/build/windows/nsis/gen-wizard-bitmaps.ps1`），供残留的 MUI 卸载页等场景使用。
- **干净卸载**：安装器只检查目标目录的程序占用情况。先退出并停服，卸载时会回收桌面/开始菜单快捷方式（含用户后加的 `*.lnk`）、注册表卸载项、WebView2 配置目录 `%APPDATA%\fast-https-desktop.exe`，最后删程序目录（连同 `config` / `logs` / `state`）。Linux 全量包共用主包脚本：`preremove.sh` 停进程，`postremove.sh` 仅在 `purge` / `rpm -e` 时清数据，`/etc/fast-https` 只删空目录（用户的 `.bak` 备份保留）。

这些语义由 `tests/packaging/desktop_nsi_test.go` 与 `postremove_test.go` 锁定。`wails3 task windows:create:nsis:installer` 产出的桌面端独立安装器（`desktop/build/windows/nsis/project.nsi`）暂仍是品牌化 MUI 向导，后续可平移到同一套自绘向导。

## 自绘标题栏

窗口用 `Frameless: true`，没有系统标题栏（图标、标题文字与系统按钮那条都不显示）。顶部通栏通过 `--wails-draggable: drag` 承担窗口拖拽，右侧三个自绘按钮按系统原生比例做成 46px 宽、撑满通栏高度、直角，图标是统一线宽的 SVG；分别调用 Go 侧 `MinimiseWindow` / `ToggleMaximiseWindow`。点「关闭」不直接隐藏，而是弹出询问框：

- 「隐藏到后台」调 `HideWindow()`：窗口隐藏、程序留在托盘，`WindowClosing` hook 的默认行为也是隐藏（Alt+F4 同样只隐藏）。
- 「直接退出」调 `QuitApp()`：置位 `appQuitting` 后 `app.Quit()`，hook 才会放行真正的关闭；托盘菜单的「退出」走同一条路径。
- 「取消」或 Esc / 点遮罩关闭弹窗。

Win11 的圆角与阴影保留（`DisableFramelessWindowDecorations` 保持默认 `false`）。

## 图标

`build/windows/icon.ico` 与 `build/appicon.png` 都来自项目原有应用图标（原 `starting.ico`，副本已内置在 `build/` 下）：前者是原 ICO（32/48/256 三帧），供 Windows 托盘、`.syso` 窗口资源与 NSIS 安装包使用；后者是从同一个 ICO 里提取出的 256×256 PNG 帧，供 Linux 托盘与 deb 的 `hicolor` 图标。前端 logo 用 `frontend/public/appicon.png`（内容相同的副本，走 `/appicon.png`，保证 `wails3 dev` 与生产构建都能加载）。换图标时这三处一起替换，不需要再跑图标生成任务。

## 数据从哪来（转交 CLI）

桌面端是 CLI 的图形前端：**所有状态读取与管理动作都转交同目录的主程序** `fast-https <cmd> --json`，由主程序的配置事务负责校验、临时备份、切换、reload 与失败还原，桌面端与命令行看到的永远是同一套语义。点击站点页刷出站点列表，本质就是执行 `site list`。

| 界面动作 | CLI 命令 |
| --- | --- |
| 站点页列表 / 状态矩阵 | `site list`（站点按监听拆行展示） |
| 站点详情弹窗 | `site show` |
| 添加 / 编辑 / 删除 / 启停站点 | `site add` / `site update` / `site delete` / `site enable` / `site disable` |
| 设置页表单读取 / 保存 | `config show`（脱敏）/ `config apply`（候选配置树 + 事务） |
| 历史时间线 / 当前版本 / 差异 / 回滚 | `operation list` / `config versions`（只读当前 active）/ `config diff` / `config rollback`（`--version` 或 `--operation`） |
| 运行概况 / 状态栏 / 启停重载 | `service status` / `start` / `stop` / `service reload` / `status` |
| 运行快照卡片 | `runtime status` / `runtime stats` |
| 监控中心窗口指标和主机资源 | `agent metrics --json`，通过智能运维核实当前实例和状态目录 |
| 历史趋势 | `agent metrics history --since ... --until ... --limit 1000 --json`，跨页保留原始时间精度 |
| 健康检查弹窗 | `diagnose` |
| Monitor 卡片 | `monitor status` / `monitor events` |
| 证书列表 / 检查 / ACME 设置 | `cert list` / `cert check` / `acme show` |
| 日志页 / 矩阵访问日志栏 | `logs query` / `logs access` |
| 最近操作时间线 | `operation list` / `operation get`（同时承载配置历史与版本信息） |

命令的 `data` JSON 形状见 [docs/cli/cli-json-shapes.md](../docs/cli/cli-json-shapes.md)；`internal/cli` 解析封套，`internal/model` 做界面视图模型（例如合并 listen 拆行），不复制命令结构体。运行期路径仍由 `config path --json` 提供（归档 / deb / rpm / apk 布局由主程序按编译期基址算好，桌面端不拼路径）。本地保留的文件读取只有两处：搭建候选配置树（保存表单时）与文件元数据（大小/修改时间）。

**已知边界**：设置页只做 JSON/JSONC 语法校验，不判断配置语义；权威校验由 `config apply` 事务负责。桌面端需要同目录有主程序 `fast-https`（开发态可退回 PATH）。站点列表是 `site list` 的口径：只列 `http.include` 目录下的站点文件，主配置内联站点在设置页里看。

## 站点页：添加站点

站点页右上角「添加站点」弹出表单，字段与 `site add` 的 flag 一一对应：`server_name`、`listen`（逗号或换行分隔，支持 `80` 与 `443 ssl h2` 混写）、类型（`local` 静态 / `proxy` 反代）、`root` 或 `proxy_pass`。证书路径、首页（index）与文件名不在命令契约里，由配置事务自动处理：TLS 站点证书默认写 `./cert/<主域名>.pem`（即 `init.CertInit` 生成的本地证书），文件名即主域名。`listen` 里带 `ssl` 即启用 TLS。

`server_name` 支持**空格分隔多个域名**（nginx 风格），可以是域名、`localhost` 或本机 IP（如 `192.168.1.10`）；运行时把每个名称都注册到 `HostMap`，按 `server_name:端口` 匹配 Host，自签证书 SAN 与 ACME 申请覆盖全部名称。用 IP 或别名访问时，默认的 `security.host_check=off` 会回落到该端口的站点；改成 `enforce` 才严格校验 Host。多域名创建会执行两条命令：`site add`（主域名即文件名）+ `site update --server-name`（补全全部域名）。

「站点根目录」右侧有「浏览…」按钮，调 Wails 的原生目录选择框（`PickPath`）；选中的绝对路径若在 `config` 内会转成 `./xxx` 相对写法，否则保留绝对路径。取消选择不会改动输入框。

这里填的是**站点证书**（由本地根 CA 签发，TLS 握手时发给浏览器，配置里 `ssl_certificate` 指向它）；`httpdoc/root/root.crt` 是**本地根 CA 证书**，负责签发站点证书、放在站点根目录供下载，也是导入系统信任库要用的那一张。两者都由 `CertInit` 首次启动时生成。

增删改与启停全部走 `site` 命令的配置事务（校验、临时备份、切换、reload、失败自动还原），提交后**立即生效，无需手动点「重载配置」**；结果里带操作 ID 与配置版本号，在侧边栏「操作记录」里可查。详情编辑（行尾 `⋯`）对应 `site show` 读取与 `site update` 的白名单字段（server_name / listen / root / proxy_pass），证书与原始 JSON 只读展示；主配置 `http.server[]` 内联的站点不在列表里，需到设置页修改。

## 日志页：筛选与滚动分页

日志页转交 `logs query`（`QueryLogs`）：可切 `access` / `error` / `system` / `safe` 四路（`--kind`），按白名单字段筛选——级别（`--level`）、状态码（`--status`）、Host（`--domain`）、方法（`--method`）、路径前缀（`--path-prefix`）、拒绝原因（`--reason` / `--reject-reason`）与起止时间（`--since` / `--until`，接受时长 `1h` 或 RFC3339，纯日期自动补全）。级别、状态码（`2xx` / `4xx` 等类别与常见单值）、方法、原因、拒绝原因都是**固定枚举下拉**，选完立即查询，不需要手输；Host、路径前缀与时间是自由输入。筛选框的选项按当前语言显示（如「路径穿越」），表格里的日志数据保持原始值（`path_traversal`、`INFO` 等）不做翻译；级别列按等级着色——info 绿、warn 橙、error 红、debug 灰。悬浮原因列可看原始代码、命中规则与 `remote_ip`。结果**由新到旧**，每页 30 条，滚到列表底部自动加载更早的一页，也有「加载更多」按钮兜底；切换日志类型、改筛选或点「刷新」会重置分页。

`logs query` **没有 offset 分页**：「加载更早」把上一页最早一条的时间当下一页的 `--until` 游标（`LogPage.NextUntil`），与游标同刻的记录自动剔重。每条记录是白名单字段（`LogEntry`：time / level / kind / message / method / path / status / size / host / remote_addr），**不含原始行**（悬浮提示展示记录的紧凑 JSON），message / path 由主程序脱敏并截断。矩阵页的访问日志栏走 `logs access` 尾部。

本地根 CA 证书路径由主程序 `config path --json` 的 `root_crt` 提供，桌面端不拼接数据目录、不写死安装布局。

## 设置页：主配置表单

设置页**按字段编辑**主配置（通常是 `config/fast-https.json`）：分组表单覆盖 `security` / `waf` / `acme` / `http` / 基础等标量字段，枚举用下拉、布尔用勾选、数组用多行输入。字段清单在 `desktop/internal/configops/editor.go` 维护（纯 UI 元数据），字段值来自 `config show`（敏感值由主程序脱敏）。`engine`（集群占位）当前没有模块读取、项目也未启用集群，不放进表单；配置里若仍带该段会原样保留。

保存只提交**被改动的字段**（脱敏值不触碰就不会被写回）：先搭一棵候选配置树（主配置副本 + `conf.d` 站点文件副本，复刻主程序 `siteops.CloneLiveTree`），再转交 `config apply --candidate --yes` 的配置事务——校验、生成差异、临时备份、切换文件、reload、失败自动还原，成功后自动保存结果快照。保存即生效，**无需手动点「重载配置」**，结果里带操作 ID 与配置版本号。未纳入表单的 `http.server[]`、`acme.cas` 与未知顶层键原样保留。配置语义由 `config apply` 校验。

「校验配置」按钮转交 `config validate`；配置历史与回滚都在侧边栏「版本更新」页：版本号是 `vYYYY.MM.DD.N`（同一天递增），每条版本行内可看差异、回滚、手动删除（active 版本不能删）；差异用弹窗按文件分组展示（主配置 + `conf.d` 的增删改）。「运行时路径」只读展示 `config path` 的输出。主程序不在同目录时会显示读取失败并禁用表单。

## 证书页：证书清单、检查与信任本地 CA

证书页的数据来自 `cert list`（按证书文件归并，给出发签者、到期时间、剩余天数与 `valid/expiring/expired/missing` 状态徽标）；行内「检查」按钮转交 `cert check`，弹窗展示存在性、有效期、域名覆盖、密钥配对四项结果；「ACME 设置」卡片展示 `acme show` 的文本输出。

右上角「信任本地 CA…」弹出引导：显示 `root.crt` 的实际路径与是否已生成、风险提示、按平台给出的分步说明和可直接复制的导入命令（Windows `certutil`、Linux `update-ca-certificates`、macOS `security add-trusted-cert`）。另有「打开证书目录」与「尝试自动导入」两个按钮。

弹窗会标明当前平台（Windows / Linux / macOS），证书与私钥路径都由主程序 `config path --json` 动态给出，命令与确认方式按平台生成，通用说明用平台中性措辞。桌面端不会擅自改系统信任库：自动导入前会再弹一次确认，明确说明「本机所有 HTTPS 站点都会信任由这个 CA 签发的证书」，确认后才发起提权（Windows 走 UAC 的 `Start-Process -Verb RunAs`，Linux 走 `pkexec`，macOS 只给手动命令）。提权失败或工具缺失时，弹窗会把系统输出带回来并提示改用复制的命令手动执行。相关 Go 代码在 `cert_trust.go`，路径推导与各平台命令由 `cert_trust_test.go` 覆盖。

## 前端结构

`frontend/src` 按职责拆分，入口只做编排：

```
src/
  main.ts                 入口：createApp + Pinia + i18n，挂载 App.vue
  App.vue                 页面编排：按 pane 切换视图，各视图自行取数与轮询
  components/layout/      AppLayout（顶栏 + 侧栏 + 状态栏）、Sidebar、TitleBar、navItems
  components/common/      AccountMenu、CloseDialog、ConfirmDialog、SiteDialog、HelpDialog、
                          DiagnoseDialog、CertCheckDialog、TrustDialog、SplashCurtain、PhilosophyWhisper
  components/ui/          FhButton / FhDialog / FhField（ReKa UI 原语 + 自定义样式）
  views/monitor/          监控中心（HeroCard、MetricCards、HealthPanel、EventPanel、DetailPanel）
  views/sites/            站点列表与详情弹窗
  views/cache/            缓存区增删改
  views/certs/            证书列表与检查
  views/logs/             日志查询（筛选工具栏 + 表格）
  views/operations/       操作记录、版本对比与回滚
  views/audit/            只读操作审计
  views/settings/         主配置表单（ConfigField 分组渲染）
  composables/            useI18n、usePolling、commandLabel
  content/                philosophy / quips 装饰文案
  i18n/                   config.ts（LANGS 注册表）、index.ts、locales/zh-CN.ts、en-US.ts
  services/api/           base.ts（bindings 唯一入口）+ app / site / cache / cert / log / overview / command
  stores/                 Pinia：app（外观/页面）、overview、sites、certs
  types/                  model / config / i18n 契约类型
  utils/format.ts         时间、大小等展示格式化
  assets/styles/          base / layout / components / views 分层样式（组件内不写 <style>）
scripts/
  i18n-check.mjs          字典一致性 / key 覆盖自查（npm run i18n:check）
```

弹窗都是 Vue 单文件组件，由父组件按需挂载，没有「往根 `index.html` 注入模板」的步骤；各视图自己持有筛选、分页与轮询状态，跨页共享的只有 `stores/` 下的偏好与概览数据。

普通页面的数据走 `DesktopService` 的专用方法（映射成对应 CLI 命令）；补充面板（运行快照、Monitor、操作记录、健康检查、证书检查、ACME、配置历史/差异/回滚）直接走 `RunCommand(args)` 通用转交，按命令渲染 CLI 的 data 原样 JSON，桌面端不再为每个命令定义一份结构体。

## 多语言

界面文案全部走 Vue I18n 的 `t('key')`，字典在 `src/i18n/locales/`（`zh-CN.ts` / `en-US.ts`），两份 key 一一对应，`npm run i18n:check` 校验一致性与代码引用覆盖（已串进 `npm run build`）。语言清单由 `src/i18n/config.ts` 的 `LANGS` 注册表声明；切换语言在左下角「本机管理」→「语言」，写入 `localStorage` 后**原地重渲染**（`switchLang` 触发响应式刷新），不整窗重载、不闪屏，同时通过 `SetLanguage` 通知 Go 侧错误翻译跟随界面语言。

**加一种语言**：复制一份 TS 字典 + 在 `LANGS` 注册表与 `Lang` 类型里各加一行即可，业务代码零改动；缺 key 时回落中文再回落 key 原文。帮助文档内容内嵌在 `components/common/HelpDialog.vue` 的分节数组里，按语言各写一份。语言无关的内容（CLI 命令、JSON 字段、路径、mono 块）不进字典；Go 后端返回的数据文本由后端文案负责，前端不二次翻译。

## 主题

左下角「本机管理」点击弹出账户菜单，里面包含：亮色／暗色、五档中性色（石墨、暖灰、松绿、赭石、靛灰，默认亮色 + 石墨）、语言（简体中文 / English，可扩展）、设置页、**开机自启动**、隐藏到后台托盘、帮助文档。主题与语言偏好都保存在本机 `localStorage`。

「开机自启动」是菜单里的勾选项，状态直接读注册表 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`（不落 `localStorage`，每次打开菜单刷新）；勾选写入当前用户自启项，值为桌面端自身路径加 `--tray`，登录后只驻留托盘、不弹主窗口。写入失败时菜单底部回显系统错误，勾选态保持原样。

「帮助文档」在**应用内弹窗**展示（左目录 + 右正文，中英双语，内容内嵌在 `src/components/common/HelpDialog.vue`，命令输出都是实测过的），不再跳浏览器；弹窗底部的「完整命令参考…」才用系统浏览器打开发行包里的 `docs/usage.html`。顶部工具按钮与左侧「设置」导航项已移除，统一从本机管理菜单进入。

「启动／停止服务」与「重载配置」（`service reload` 受控重载）在监控中心的服务卡右上；底部状态栏固定在窗口下沿，只放运行状态、pid、监听探测结果、刷新时间与两个图标按钮。版本号只在侧边栏显示一次，不在状态栏或账户菜单里重复。站点／证书／日志页不再重复页面标题，说明文字直接铺在卡片里；窗口不显示页面大标题，内容直接从顶部铺满。站点页的启停、删除与编辑都走 `site` 命令的配置事务（可回滚、自动 reload），主配置内联站点不在列表里。

**选中／激活态一律用中性色**：亮色是淡淡的灰，暗色是略亮的灰。正常、告警、危险三种语义色独立，不随主题变化。
