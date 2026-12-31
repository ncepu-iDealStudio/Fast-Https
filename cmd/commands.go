// Package cmd 实现 fast-https 命令行接口：服务控制、配置检查与服务器启动。
package cmd

import (
	"errors"
	"fast-https/cmd/internal/acmecmd"
	"fast-https/cmd/internal/cachecmd"
	"fast-https/cmd/internal/cli"
	"fast-https/cmd/internal/configcmd"
	"fast-https/cmd/internal/inspectcmd"
	"fast-https/cmd/internal/procctl"
	"fast-https/cmd/internal/servicecmd"
	"fast-https/cmd/internal/sitecmd"
	"fast-https/config"
	"fast-https/infra/banner"
	"fast-https/infra/logging"
	initialization "fast-https/init"
	"fast-https/management/svcctl"
	"fast-https/runtime/server"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
)

// Command Structure Definition
// 命令结构体定义
type command struct {
	name        string                // 命令名称
	description string                // 命令描述（已按当前语言翻译）
	handler     func() error          // 命令处理函数
	register    func() *cobra.Command // 需要子命令或 flags 时使用，与 handler 二选一
}

// commandList 每次建树时按当前语言生成描述。
// 不能做成包级变量：初始化发生在 -h 之前，那时还不知道要哪种语言。
func commandList() []command {
	return []command{
		{
			name:        "start",
			description: cli.T("启动 Web 服务器", "to start web server"),
			handler:     StartHandler,
		},
		{
			name:        "stop",
			description: cli.T("停止 Web 服务器", "to stop web server"),
			handler:     StopHandler,
		},
		{
			name:        "reload",
			description: cli.T("重新加载配置", "to reload config"),
			handler:     ReloadHandler,
		},
		{
			name:        "status",
			description: cli.T("查看 Web 服务器运行状态", "to check web server status"),
			handler:     statusHandler,
		},
		{
			name:        "version",
			description: cli.T("打印版本号", "print the version"),
			register:    newVersionCmd,
		},
		{
			name:        "service",
			description: cli.T("查询服务状态、版本与受控 reload", "query service status and version, and reload"),
			register:    servicecmd.NewServiceCmd,
		},
		{
			name:        "runtime",
			description: cli.T("查询本机运行快照", "query the local runtime snapshot"),
			register:    inspectcmd.NewRuntimeCmd,
		},
		{
			name:        "cert",
			description: cli.T("查看证书状态与检查证书", "list and check certificates"),
			register: func() *cobra.Command {
				root := inspectcmd.NewCertCmd()
				root.AddCommand(newCertRenewCmd())
				return root
			},
		},
		{
			name:        "logs",
			description: cli.T("按白名单条件查询日志", "query logs with an allow-listed filter"),
			register:    inspectcmd.NewLogsCmd,
		},
		{
			name:        "diagnose",
			description: cli.T("只读汇总健康检查", "run a read-only health summary"),
			register:    inspectcmd.NewDiagnoseCmd,
		},
		{
			name:        "monitor",
			description: cli.T("查询独立 Monitor 的状态与事件", "query the standalone monitor status and events"),
			register:    inspectcmd.NewMonitorCmd,
		},
		{
			name:        "agent",
			description: cli.T("查询 Agent 任务和审计，处理审批与人工升级", "inspect agent history and manage approvals and escalations"),
			register:    newAgentCmd,
		},
		{
			name:        "operation",
			description: cli.T("查询管理操作记录（含回滚、失败与重载）", "query management operations (including rollback, failures and reloads)"),
			register:    inspectcmd.NewOperationCmd,
		},
		{
			name:        "acme",
			description: cli.T("配置 ACME 证书签发", "configure ACME certificate issuance"),
			register:    acmecmd.NewAcmeCmd,
		},
		{
			name:        "config",
			description: cli.T("查看路径、显示与校验配置，管理 tls/proxy、版本、差异、应用与回滚", "inspect paths, show and validate config, manage tls/proxy, versions, diffs, applies and rollbacks"),
			register:    configcmd.NewConfigCmd,
		},
		{
			name:        "site",
			description: cli.T("管理 http.include 目录下的站点文件", "manage site files under http.include"),
			register:    sitecmd.NewSiteCmd,
		},
		{
			name:        "cache",
			description: cli.T("管理主配置里的缓存区", "manage cache zones in the main config"),
			register:    cachecmd.NewCacheCmd,
		},
		{
			name:        "upstream",
			description: cli.T("临时摘除或恢复一个上游地址", "drain or restore one upstream address"),
			register:    newUpstreamCmd,
		},
	}
}

// newVersionCmd 打印版本号。版本是编译期常量，与启动横幅、错误页脚、
// ACME 的 User-Agent 用的是同一个值，不另外维护一份。
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "version",
		Short:        cli.T("打印版本号", "print the version"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "fast-https %s\n", config.CURRENT_VERSION)
			return nil
		},
	}
}

// RootCmd 返回根命令对象。语言先按命令行与环境变量定下来，再建整棵树：
// cobra 的 Short/Long 是字符串字段，建树时给哪份就是哪份。
func RootCmd() *cobra.Command {
	return RootCmdForLang(cli.ResolveLang(os.Args[1:]))
}

// RootCmdForLang 按指定语言建树，供 --lang 之外的入口（测试、man 生成）使用。
func RootCmdForLang(lang Lang) *cobra.Command {
	if lang != LangEN {
		lang = LangZH
	}
	cli.SetLang(lang)

	cmd := &cobra.Command{
		Use:     "fast-https",
		Version: config.CURRENT_VERSION,
		Short:   cli.T("高性能 Web 服务器与反向代理服务器", "Fast-https is a high performance web server and proxy server"),
		Long: cli.T(
			"Fast-https 是高性能 Web 服务器与反向代理服务器。\n\n不带子命令直接运行即启动服务。",
			"Fast-https is a high performance web server and proxy server.\n\n"+
				"Run it without any command to start the server."),
		SilenceUsage: true, //用于在发生错误时静音使用情况。
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCommand(args)
		},
	}
	// --version 与 version 子命令输出同一行格式，便于脚本解析。
	cmd.SetVersionTemplate("fast-https {{.Version}}\n")
	// 语言在解析参数之前就要定下来，所以这个 flag 只作为显式入口记录在帮助里：
	// 真正的取值发生在 RootCmd() 里扫 os.Args。默认值留空，避免 pflag 在
	// 中文帮助里补一句英文的 (default "zh")。
	cmd.PersistentFlags().String("lang", "",
		cli.T("帮助信息的语言：zh | en（默认取 FAST_HTTPS_LANG，未设置时为 zh）",
			"language of the help output: zh | en (defaults to "+LangEnv+", zh when unset)"))

	// 把命令注册为 cobra 子命令，使 -h/--help 能列出全部命令及说明
	for _, sub := range commandList() {
		if sub.register != nil {
			// 带子命令或 flags 的命令自己构造完整命令树（acme、site、config）。
			cmd.AddCommand(sub.register())
			continue
		}
		handler := sub.handler
		cmd.AddCommand(&cobra.Command{
			Use:          sub.name,
			Short:        sub.description,
			SilenceUsage: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				return handler()
			},
		})
	}

	cli.RegisterGlobalFlags(cmd)

	// 不要 cobra 自带的 `completion` 子命令：它生成的是 shell 补全脚本，
	// 与本项目无关（站点路径的 Tab 补全在 site 向导的输入行里，是另一套实现）。
	// 留着只会在 --help 里多一条看起来像是我们做的事。
	cmd.CompletionOptions.DisableDefaultCmd = true

	// help 平时由 cobra 在 Execute 时懒加载，这里提前建出来，
	// 两种语言的命令树才是同一棵（man 页不会缺项）；英文版沿用 cobra 的默认文案。
	cmd.InitDefaultHelpCmd()

	cli.WrapArgsErrors(cmd)
	cli.LocalizeCobra(cmd)
	return cmd
}

func usage() {
	usageStr := cli.T("未知命令，请检查命令拼写。", "Unknown command, please check the command.")
	logging.ConsoleLog.Info().Msgf("%s\n", usageStr)
}

// runCommand 执行具体的命令处理函数
func runCommand(args []string) error {
	// 如果没有参数，也能启动服务器
	if len(args) == 0 {
		return StartHandler()
	}

	for _, c := range commandList() {
		if args[0] != c.name {
			continue
		}
		if c.register != nil {
			// 子命令组由 cobra 解析，这里只处理传进来的剩余参数。
			sub := c.register()
			sub.SetArgs(args[1:])
			return sub.Execute()
		}
		if err := c.handler(); err != nil {
			return err
		}
		return nil
	}

	// 没有匹配到任何命令，输出帮助信息
	usage()
	return nil
}

// StartHandler start server
// StartHandler 启动服务器处理函数
// 返回: error 错误信息
func StartHandler() error {
	// pre-check before server start
	PreCheckHandler()

	// 后台化：重新 exec 自己，而不是 fork 之后继续跑 Go 代码。
	// fork 出来的子进程继承了父进程的多线程与运行时锁状态，可能直接卡在
	// 启动阶段；而且 fork 出来的父进程只能写下自己的 pid，一退出就变成
	// 死 pid，stop / reload / status 都找不到真正在服务的进程。
	// 容器、systemd 托管或显式设置 FASTHTTPS_FOREGROUND=1 时保持前台
	// （见 runInForeground）。
	if !runInForeground() {
		pid, isParent, err := servicecmd.Daemonize()
		// Windows 守护进程在此等待整个服务周期，结束后不能再启动一个前台实例。
		if isParent && pid == 0 {
			return err
		}
		if err != nil {
			logging.ConsoleLog.Warn().Msgf("run in background failed: %v, staying in foreground", err)
		} else if isParent {
			// 子进程已脱离控制台，logo 横幅和初始化日志都在 logs/daemon.log，
			// 这里补打一次，终端上保持和前台启动一致的观感。
			banner.PrintLogo(config.CURRENT_VERSION)
			// 等子进程报告「端口已监听」再返回。只等 pid 文件是不够的：
			// 子进程写完 pid 后绑端口失败会立刻退出，父进程却报启动成功，
			// 调用方只看到一句 stale pid，真正的原因无处可查。
			if err := servicecmd.WaitDaemonStarted(pid, daemonStartTimeout); err != nil {
				return err
			}
			// Windows 上直接子进程是守护进程，PID 文件始终指向业务进程。
			if serverPID, readErr := procctl.ReadPid(config.PID_FILE); readErr == nil {
				pid = serverPID
			}
			logging.ConsoleLog.Info().Msgf("fast-https started in background, pid %d, logs in %s",
				pid, config.Current().LogRoot)
			return nil
		}
	}

	// 由真正提供服务的进程写自己的 pid，写完再做初始化。
	// 写失败不能静默：pid 是 stop / reload / status 的唯一入口，写不出来
	// 会表现为「服务在跑但停不掉」，必须留下能查的日志（例如安装目录
	// 不可写的情况）。
	if err := procctl.WritePid(config.PID_FILE); err != nil {
		logging.ConsoleLog.Error().Msgf(
			"write pid file %s failed: %v; stop / reload / status will not find this process",
			config.PID_FILE, err)
	} else {
		pidFile, pid := config.PID_FILE, os.Getpid()
		defer func() {
			if err := removeOwnedPIDFile(pidFile, pid); err != nil {
				logging.ConsoleLog.Warn().Msgf("remove pid file %s failed: %v", pidFile, err)
			}
		}()
	}

	// 本机只读快照：写完 PID 就监听，InitSystem（含首次生成 CA）期间
	// 返回 state:starting。绑定失败不影响业务端口。
	_ = servicecmd.StartRuntimeEndpoint()
	// 续期通道是另一个端口。令牌每次启动重写。绑定失败不影响业务端口。
	_ = StartRenewEndpoint()

	// output logo, make initialization and start server
	banner.PrintLogo(config.CURRENT_VERSION)

	banner.PrintInitialStart()
	initialization.InitSystem()
	banner.PrintInitialEnd()

	servicecmd.RegisterHandlers()
	RegisterServices()
	server := server.ServerInit()
	// 监听已经建立（端口全部绑定成功）：通知父进程启动成功。
	// 前台运行（容器 / systemd / FASTHTTPS_FOREGROUND=1）时这里是空操作。
	servicecmd.NotifyDaemonReady()
	banner.PrintPortsListenerStart()
	server.Run()

	// server will clog here
	return nil
}

// daemonStartTimeout 是父进程等后台子进程报告就绪的上限。
// 首次启动要生成 CA 与自签证书（RSA 3072），给足时间但别让命令卡死。
const daemonStartTimeout = 10 * time.Second

// StopHandler stop server
// StopHandler 函数用于停止运行中的进程。
//
// 参数：
// - 无
//
// 返回值：
// - error：返回可能发生的错误
func StopHandler() error {
	// 即使旧 PID 已失效，也要先取消守护进程等待中的重启。
	if handled, err := servicecmd.StopSupervised(); handled || err != nil {
		if err == nil {
			logging.ConsoleLog.Info().Msg("fast-https stopped")
		}
		return err
	}

	pid, err := procctl.ReadPid(config.PID_FILE)
	if err != nil {
		// 没有 pid 文件（已经停过）或文件损坏：按「没在跑」处理，stop 幂等
		if errors.Is(err, os.ErrNotExist) {
			logging.ConsoleLog.Info().Msg("fast-https is not running")
		} else {
			logging.ConsoleLog.Warn().Msgf("read pid file failed: %v", err)
		}
		return nil
	}

	// pid 文件可能是上一次异常退出留下的：进程已经不在时按「本来就没在跑」
	// 处理，顺手清掉残留文件，别让 stop 报一个看不懂的错。
	if !procctl.Running(pid) {
		_ = os.Remove(config.PID_FILE)
		logging.ConsoleLog.Info().Msgf("fast-https is not running, removed stale pid file (pid %d)", pid)
		return nil
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		logging.ConsoleLog.Fatal().Msgf("fast-https find process failed: %v", err)
	}

	// Unix 下发 SIGTERM 走优雅停机（关闭监听、等在途请求）；
	// Windows 没有信号语义，落回 TerminateProcess。
	if err := servicecmd.SignalStopProcess(process); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			_ = os.Remove(config.PID_FILE)
			logging.ConsoleLog.Info().Msgf("fast-https is not running (pid %d)", pid)
			return nil
		}
		// 进程是别的用户（通常是 root）启动的：没有权限发信号。pid 文件
		// 必须保留，否则用户改用 sudo stop 时也找不到进程了。
		if errors.Is(err, os.ErrPermission) {
			logging.ConsoleLog.Fatal().Msgf(
				"fast-https (pid %d) was started by another user; re-run stop with sudo", pid)
		}
		logging.ConsoleLog.Fatal().Msgf("fast-https stop failed: %v", err)
	}

	if !procctl.WaitGone(pid, server.GracefulStopTimeout+2*time.Second) {
		logging.ConsoleLog.Fatal().Msgf("fast-https (pid %d) did not exit in time", pid)
	}

	_ = os.Remove(config.PID_FILE)
	logging.ConsoleLog.Info().Msg("fast-https stopped")
	return nil
}

// ReloadHandler reload server
// ReloadHandler 函数用于重新加载进程。
//
// 返回:
// - error: 如果发生错误，则返回错误信息；否则返回 nil。
func ReloadHandler() error {
	return reload(config.CONFIG_FILE_PATH, config.PID_FILE)
}

// reload 先校验配置再发信号。
//
// 校验放在客户端做有两点好处：配置写坏时不去惊动正在服务的进程，以及把原因
// 直接说到终端上——否则只有 daemon.log 里一行「reload kept previous config」，
// 用户看到的是 reload 成功退出却什么都没变。
func reload(configPath, pidPath string) error {
	if err := config.ValidateConfigFile(configPath); err != nil {
		return fmt.Errorf("配置未通过校验，已保留运行中的配置：%w", err)
	}

	pid, err := procctl.ReadPid(pidPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logging.ConsoleLog.Info().Msg("fast-https is not running, nothing to reload (config ok)")
		} else {
			logging.ConsoleLog.Warn().Msgf("read pid file failed: %v", err)
		}
		return nil
	}

	// 残留 pid 文件（进程已退出）时提示「没在跑」并清理，不要对着死 pid 发信号。
	if !procctl.Running(pid) {
		_ = os.Remove(pidPath)
		logging.ConsoleLog.Info().Msgf("fast-https is not running, nothing to reload (stale pid %d, config ok)", pid)
		return nil
	}

	if _, err := svcctl.PrecheckAddedPorts(svcctl.Options{ConfigPath: configPath}); err != nil {
		return err
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		logging.ConsoleLog.Fatal().Msgf("fast-https find process failed: %v", err)
	}

	err = servicecmd.SignalReloadProcess(process, pid)

	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			logging.ConsoleLog.Fatal().Msgf(
				"fast-https (pid %d) was started by another user; re-run reload with sudo", pid)
		}
		logging.ConsoleLog.Fatal().Msgf("fast-https reload failed: %v", err)
	}
	return nil
}

func statusHandler() error {
	state, pid, err := procctl.InspectProcess(config.PID_FILE)
	if err != nil {
		return err
	}
	switch state {
	case procctl.ProcessRunning:
		fmt.Printf("fast-https is running, pid %d\n", pid)
		return nil
	case procctl.ProcessStale:
		return fmt.Errorf("fast-https is not running, stale pid %d", pid)
	default:
		return fmt.Errorf("fast-https is not running, no pid file")
	}
}

// PreCheckHandler 在服务器启动前执行以下检查：
// 1. 检查配置文件是否有效
// 2. 检查端口是否被占用
// 3. 检查是否已有实例在运行
func PreCheckHandler() {
	// Load config and create missing self-signed certs before the file check.
	// config/cert/*.pem is not in the repository; CertInit writes them on first start.
	if err := config.Init(); err != nil {
		logging.ConsoleLog.Fatal().Msgf("Start server failed. An error occurred for the following reason: %v", err)
	}
	if err := initialization.CertInit(); err != nil {
		logging.ConsoleLog.Fatal().Msgf("Start server failed. An error occurred for the following reason: %v (run as root, or start it with systemctl start fast-https)", err)
	}

	// check config
	err := config.CheckConfig()
	if err != nil {
		logging.ConsoleLog.Fatal().Msgf("Start server failed. An error occurred for the following reason: %v", err)
	}

	// 先判已有实例，再查端口：自己已经在跑的时候端口当然被占，
	// 先查端口会报成「port 443 is already in use」，让人以为被别的程序占了。
	checkRunningInstance()

	// check ports
	if err := server.ScanPorts(); err != nil {
		logging.ConsoleLog.Fatal().Msgf("Start server failed. An error occurred for the following reason: %v", err)
	}
}

// checkRunningInstance 读 pid 文件，发现同名实例仍在运行就退出。
// 残留 pid（进程已退出）只记一条 debug，不阻断启动。
func checkRunningInstance() {
	if err := checkRunningInstanceAt(config.PID_FILE); err != nil {
		logging.ConsoleLog.Fatal().Msg(err.Error())
	}
}

// checkRunningInstanceAt checks the saved PID before starting the service.
func checkRunningInstanceAt(pidFile string) error {
	pid, err := procctl.ReadPid(pidFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logging.ConsoleLog.Debug().Msg("No existing process found")
			return nil
		}
		return fmt.Errorf("error checking process: %w", err)
	}

	// 容器重启时新进程可能仍然是 PID 1。旧文件指向当前启动进程，
	// 不能证明已有独立实例正在运行；清除它也避免后台子进程误判父进程。
	if pid == os.Getpid() {
		logging.ConsoleLog.Debug().Msgf("Removing stale pid file pointing to current process %d", pid)
		if err := removeOwnedPIDFile(pidFile, pid); err != nil {
			return fmt.Errorf("remove stale pid file: %w", err)
		}
		return nil
	}

	// 其他存活进程仍然受到原有的重复启动保护。
	if procctl.Running(pid) {
		return errors.New("fast-https is already running")
	}
	logging.ConsoleLog.Debug().Msgf("Process %d not found, starting new instance", pid)
	return nil
}

// removeOwnedPIDFile only removes a PID file still recording the given PID.
// It is safe to call after the file has already been removed.
func removeOwnedPIDFile(pidFile string, pid int) error {
	recorded, err := procctl.ReadPid(pidFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if recorded != pid {
		return nil
	}
	if err := os.Remove(pidFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// runInForeground keeps the process as PID 1. Containers are detected from
// their well-known marker files. FASTHTTPS_FOREGROUND=1 forces the same mode.
func runInForeground() bool {
	if os.Getenv("FASTHTTPS_FOREGROUND") == "1" {
		return true
	}
	// systemd 由 unit 托管进程：再转后台会让 unit 认为服务已经退出。
	// INVOCATION_ID 只由 systemd 注入，手工执行时不会有。
	if os.Getenv("INVOCATION_ID") != "" {
		return true
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	return false
}

// ===== 对外入口与公共 API =====
//
// cmd 之外（main、tools/manpage、tests/）无法 import cmd/internal/*，
// 所以下面这些必须由 cmd 包暴露。实现都在 internal 子包里，这里只做转发。

// Run 执行根命令并返回进程退出码，供 main 使用。
func Run() int {
	anchorPortableLayout()
	return cli.Run(RootCmd)
}

// Lang 是帮助信息的语言标识。tools/manpage 需要它来生成中英两版 man 页，
// 而它不能 import cmd/internal/cli，所以在这里保留类型别名。
type Lang = cli.Lang

const (
	LangZH  = cli.LangZH
	LangEN  = cli.LangEN
	LangEnv = cli.LangEnv
)

// WritePid 把当前进程的 pid 写入指定文件。集成测试直接调用它造运行状态。
func WritePid(path string) error { return procctl.WritePid(path) }

// RegisterHandlers 注册服务器事件处理器。
func RegisterHandlers() { servicecmd.RegisterHandlers() }

// RegisterServices 注册所有自定义服务。
func RegisterServices() { servicecmd.RegisterServices(StopRenewEndpoint) }
