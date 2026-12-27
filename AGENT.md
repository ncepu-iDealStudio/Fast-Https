# AGENT.md

给 AI 编码助手与新加入的开发者：先读这一页，再动代码。

Fast-Https 是 Go 写的 web server 与反向代理，自带 ACME 证书签发。同一份代码要产出五种形态：源码直跑、tar.gz/zip 归档、Docker 镜像、Windows NSIS 安装包、Linux deb/rpm/apk。**这五种形态的运行期路径不一样**，是这个仓库最容易踩坑的地方。

## 硬规则

违反下面任何一条，都会产出"能编译、装完却不能运行"的包。

### 1. 打包相关文件必须是 LF 行尾

`build/packaging/` 下的 shell 脚本会被 dpkg/rpm 直接 `exec`；`build/docker/*.Dockerfile` 则要求 LF，因为 CRLF 会让 Dockerfile 的续行与 `RUN` 被 `\r` 破坏。CRLF 的 shebang 会变成 `#!/bin/sh\r`，内核去找名为 `/bin/sh\r` 的解释器，报 `ENOENT`——表现是**装得上、卸载不掉**，且错误信息说"无法执行 prerm：没有那个文件或目录"，而文件明明在。

Windows 上 `core.autocrlf=true` 会自动把工作区转成 CRLF，所以：

- `.gitattributes` 已声明 `*.sh text eol=lf`、`build/spec`、`build/docker/*`
- `go test ./tests/packaging` 会扫所有会进包的文件，发现 `\r` 就失败
- 新增打包脚本后，确认规则覆盖到它

### 2. 两套目录布局由 build tag 决定，不是运行时判断

| 构建 | tag | 配置/证书 | 站点 | 日志 | pid |
| --- | --- | --- | --- | --- | --- |
| 归档 / Docker / Windows | 无 | `./config` | `.` | `./logs` | `.` |
| deb / rpm / apk | `-tags=rpm` | `/etc/fast-https` | `/usr/share/fast-https` | `/var/log/fast-https` | `/run/fast-https` |

- 基址常量在 `config/internal/model/base_dir.go`（`!rpm`）与 `config/internal/model/base_dir_rpm.go`（`rpm`），改一处必须两处一起改。
- 该 tag 名叫 `rpm`，但 deb 和 apk 也用（goreleaser 的 `linux-pkg` 构建共用）。
- 改完必须跑：`go test ./config/...` + `go test -tags=rpm -run TestPackageLayoutPaths ./config/internal/model/`。
- 归档布局的路径**一个字都不能变**，`config/internal/model/model_test.go` 的 `TestArchiveLayoutPaths` 逐字锁住。

### 3. 生成物不能手改

| 生成物 | 由谁生成 | 校验 |
| --- | --- | --- |
| `build/packaging/man/fast-https.1` | `go run ./tools/manpage` | `go test ./tools/manpage` |
| `docs/usage.html` | `go run ./tools/docgen` | `go test ./tools/docgen` |

改了命令树（`cmd.RootCmd()`）或 `docs/usage.md`，必须重新生成，否则测试直接失败。

### 4. 打 tag 前必须同步项目里的版本信息

`git tag` 只改 git 引用，不会改代码里的版本号。打任何新 tag 前，先运行：

```powershell
.\build\bump-version.ps1 -Version 1.6.1
```

它会一次性更新主程序 `CURRENT_VERSION`、goreleaser 的 `version_template`、Windows NSIS 默认值、桌面端各版本字段与前端兜底文本、README 版本徽章，并重新生成 man 页与 `docs/usage.html`；脚本可重复执行，匹配任意 `x.y.z` 而非某个具体旧版本。**先提交这次改动，再打 tag。**

漏跑会怎样：goreleaser `--snapshot` 仍按旧的 `version_template` 产包，二进制 `version` 打印旧版本，徽章也是旧的，但 tag 已经是新的；`go test ./tools/manpage`、`go test ./tools/docgen` 也会因为生成物不一致而失败。

用 `git grep -n -E "\d+\.\d+\.\d+"` 复核。除 README 徽章（由脚本维护）与历史归档文档外，**源码注释、脚本注释和说明文档里不要写死具体版本号**，避免每次发版都要手改。

### 5. `modules/safe/control.go` 是有效的控制面协议，不是脚手架

**禁止删除或"精简"这部分代码。** 提交 `3595cba` 曾以「移除 2.0 agent 控制面脚手架」为由删掉它，`600cf28` 已恢复。收到"清理预留代码 / 移除未使用接口 / 删除 2.0 占位"这类任务时，不要动 `modules/safe/control.go`、`control_test.go`，以及配套的 `Snapshot` / `StatsSnapshot` / `ReasonControl` / `runtimeOverlay` / `apply*Overlay`。若确实要改，先向人确认。

项目意图（请转达给其他开发者）：

- 这是**控制面协议**，不是预留功能。agent 要**完全模拟人执行 CLI**：按 CLI 语义发起加删黑名单、调限流、查状态这类动作，而不是直接改数据面内部状态；`runtimeOverlay` 保证运行时变更在 `reload` 重建配置底座后仍然有效，持久化与回放由 agent 侧负责。
- 后续会为 agent 提供**类似插件的控制工具**，把这些入口包装成可调用能力，之后提供给 **deepseek harness**、**workbuddy** 等外部工具调用。
- **插件开发不是简单地把命令透传给 CLI**。控制面要负责**数据的整理与计数**：`Snapshot()` 状态采样、`reason=control` 安全审计日志、限流与黑名单拒绝计数在控制面汇总，供上层工具做决策，而不是让工具自己解析日志。
- 能力只经 `modules/safe` 控制面入口进入，不进入 Accept、请求解析或响应写出路径。

已实现的行为见 [docs/product-design-latest.md](docs/product-design-latest.md) 第 8 节。

### 6. 新功能必须同时落到 CLI 与桌面端

同一个能力要在三个入口可用：**CLI、桌面端 GUI、配置项文档**。只做其中一部分视为未完成——历史上多次出现「配置项和 CLI 都加了，Windows 图形界面却没法设置」。

- **新增配置项**：先写 `config/internal/schema` + `model` + 校验，然后两头补入口：
  - CLI：写入口与查看入口（例：`site add/update --symlink-policy`、`config tls` / `config tls show`），带双语帮助与 `--dry-run`（涉及写盘时）。
  - 桌面端：顶层配置进 `desktop/internal/configops/editor.go` 的 `configSpecs`（路径字段给 `browse: "file"|"dir"`，并把键加进 `configTopLevel`）；站点级配置进 `SiteDialog.vue`，同时改 `desktop/internal/model` DTO、`desktop/internal/siteops` 的 plan 参数、`frontend/src/services/api/types.ts`。
- **新增 CLI 命令**：重新生成 man 页（`go run ./tools/manpage`），同步 `docs/cli/command-spec.md`；写盘类命令要有错误码与 `--json` 输出。
- **桌面端文案**：`i18n/locales/zh-CN.ts` 与 `en-US.ts` 两份都要加，跑 `npm run typecheck` 与 `npm run i18n:check`（两份键数必须相等）。
- **测试**：CLI 侧加在 `cmd/...` 或 `management/...`；桌面侧加在 `desktop/internal/...`（设置页字段缺失、参数翻译错误都要有用例锁住）。
- **文档**：`docs/usage.md` 写清 CLI 与 GUI 两种用法，并重新生成 `docs/usage.html`。
- 桌面端是独立 Go 模块，在 `desktop/` 目录下执行 `go build ./...`、`go test ./internal/...`。

### 7. 不要留转发壳与兼容层

只做「换个名字再调一层」的包装函数，或为兼容旧命名而保留的导出别名 / 类型别名，一律不要加。尤其禁止为了让旧调用点或旧测试不用改，保留 `func old(x) { return New(x) }` 这类壳。

- 目标函数已经在合适的位置，就直接调用它，把调用点和测试一起改掉。
- 需要补语义（默认值、nil 检查、单位转换、告警）时，包装层必须真的做这些事，并在名字与注释里说清；否则删掉。
- 跨包可见性边界是例外：`config/api.go` 对 `config/internal/*` 的转发是 Go internal 规则要求的唯一入口，保留。
- 顺手重构允许，但不能「只叠一层让编译通过」。删掉包装后如果调用处要改 20 个，就机械地改 20 个。
- 判断标准：把包装函数体粘到调用处是否完全等价、且没有产生重复代码？如果是，就不要这个函数。

发现历史遗留的转发壳时，如果本次改动正好经过它，就一并拆掉；不相关的不要扩大范围。

## 常用命令

```bash
go build ./... && go vet ./...            # 两种布局都要过
go vet -tags=rpm ./...
go test ./...                              # 全量单元与 E2E
go test -race ./...                        # 提交前
go test ./tests/packaging                  # 行尾、打包清单、轮转配置守卫
sh tests/packaging/distro/run.sh all        # 容器里真装一遍（deb/upgrade/rpm/apk，需要 docker）
go run . config validate                   # 归档布局下校验配置
go run . config path --json                # 打印运行期路径

go run ./tools/manpage                     # 重新生成 man 页
go run ./tools/docgen                      # 重新生成 usage.html

goreleaser check -f build/goreleaser.yaml
goreleaser release -f build/goreleaser.yaml --snapshot --clean
```

Windows 上并行跑测试偶发 `Access is denied`，用 `go test -p 1 ./...`。

## 目录地图

| 位置 | 改这里意味着什么 |
| --- | --- |
| `config/` | 配置解析、路径基准、校验。改路径先看 `config/internal/model/` 下的 `base_dir*.go` 与 `consts.go` |
| `cmd/` | 命令行。新增子命令要重新生成 man 页 |
| `management/` | 管理核心：状态目录、配置事务、只读视图、受控 reload、`rtclient`（读本机 `/runtime`）、`monview`（读 Monitor 文件）。不允许依赖 `runtime/` 或 `core` |
| `runtime/` | 监听、连接、请求/响应、reload、进程内运行状态计数（本机 `GET /runtime` 在 `cmd/`） |
| `modules/` | 各功能模块（proxy/static/cache/compress/auth/waf/certmanager…） |
| `init/` | 启动编排：证书初始化、自签 CA |
| `desktop/` | Windows 桌面端（独立 Go 模块 + Vue3）。配置表单字段清单在 `internal/configops/editor.go`，站点弹窗参数在 `internal/siteops` 与 `frontend/src/components/common/SiteDialog.vue` |
| `build/packaging/` | 打包资源：systemd 单元、安装脚本、man 页、仓库脚本 |
| `build/goreleaser.yaml` | 产物定义：构建、归档、nfpms |
| `tests/packaging/` | 打包产物守卫：行尾、logrotate 覆盖、卸载语义、distro 容器脚本结构 |

## 提交前自检

1. `go build ./... && go vet ./...` 干净（两种 tag）
2. `go test ./...` 全绿
3. 改了命令树/usage.md → 重新生成对应产物
4. 改了打包脚本或安装布局 → `go test ./tests/packaging`，再 `sh tests/packaging/distro/run.sh all` 确认真能装上
5. 改了运行期路径 → 两种布局各自执行 `config validate`
6. 行为变化同步 `docs/feature/`，结构变化同步 `docs/architecture-map.md`
7. 新增/修改配置项与 CLI：确认桌面端有对应入口与测试（见硬规则 6），跑了 `cd desktop && go test ./internal/...`、前端 `npm run typecheck` 与 `npm run i18n:check`

## 文档去哪找

| 需要什么 | 位置 |
| --- | --- |
| 安装、构建、卸载、排障 | [docs/help/](docs/help/README.md) |
| 环境、测试、规范、发布 | [docs/develop/](docs/develop/README.md) |
| 功能怎么用、怎么实现 | [docs/feature/](docs/feature/README.md) |
| CLI 命令的字段、错误码、退出码 | [docs/cli/command-spec.md](docs/cli/command-spec.md)（示例见 `docs/cli/examples.md`） |
| CLI / Monitor 的设计依据与分步实施记录 | [docs/feature/](docs/feature/README.md) 的「设计与实施记录」 |
| AI Agent 能力规划 | [docs/fast-https AI agent功能设计与开发规范.md](docs/fast-https%20AI%20agent功能设计与开发规范.md) |
| 历史踩坑记录 | [docs/help/dev-issues.md](docs/help/dev-issues.md) |
| 测试报告、边界用例、实机验证记录 | [docs/test/README.md](docs/test/README.md) |
| 装包实机验证的结果与是否要重跑 | [docs/test/verification/distro-packages.md](docs/test/verification/distro-packages.md) |
| 证书与 ACME 的实操流程、挑战原理 | [docs/help/tls-certificates.md](docs/help/tls-certificates.md) |
| 文档总索引 | [docs/README.md](docs/README.md) |
