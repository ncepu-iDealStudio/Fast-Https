package configcmd

import (
	"encoding/json"
	"fast-https/cmd/internal/cli"
	"fast-https/config"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
)

// config 命令组给外部控制面一个稳定的取值入口：控制面是独立进程，
// 不能靠猜"有没有装成包"来决定路径。归档与 deb/rpm/apk 的布局不同，
// 由主程序按编译期基址算好后输出，控制面直接读即可。

// RuntimePaths 是一次路径查询的结果，字段都是绝对路径。
// root_crt 是本地根 CA 证书，控制面（桌面管理端）用它做信任引导，
// 避免自己拼接数据目录导致 FHS 布局下写死路径。
type RuntimePaths struct {
	Config  string `json:"config"`
	Cert    string `json:"cert"`
	Log     string `json:"log"`
	Pid     string `json:"pid"`
	RootCRT string `json:"root_crt"`
	State   string `json:"state"`
}

func NewConfigCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "config",
		Short:        cli.T("查看路径、显示与校验配置，管理 tls/proxy/waf、版本、差异、应用与回滚", "inspect paths, show and validate config, manage tls/proxy/waf, versions, diffs, applies and rollbacks"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}

	pathCmd := &cobra.Command{
		Use:   "path",
		Short: cli.T("打印配置、证书、日志、pid、根 CA 与状态目录路径（绝对路径）", "print config, cert, log, pid, root CA and state paths (absolute)"),
		Long: cli.T(
			"打印配置、证书、日志、pid、本地根 CA 证书与管理状态目录的路径（绝对路径）。\n\n"+
				"log 是当前布局的默认日志目录；配置里写了 log_root 时以配置为准，\n"+
				"控制面可读取配置文件同名字段覆盖本值。root_crt 由当前布局的\n"+
				"数据目录算出，控制面不要自行拼接。state 下 snapshots/ 存版本快照、operations/ 存操作记录。",
			"print config, cert, log, pid, local root CA and management state paths (absolute).\n\n"+
				"log defaults to the directory of the current layout; when log_root is set in\n"+
				"the config, that value wins and the control plane may override it as well.\n"+
				"root_crt is derived from the current data dir; control planes must not\n"+
				"assemble it themselves. state holds snapshots/ (versions) and operations/ (audit log)."),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			paths := ResolvePaths()
			out := cmd.OutOrStdout()
			// --json 是根命令的全局选项。这里保持原来的缩进 JSON、不套封套：
			// 桌面端按键解析，多一个 state 不影响原有五个键。
			if cli.JSONMode(cmd) {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(paths)
			}
			fmt.Fprintf(out, "config   %s\n", paths.Config)
			fmt.Fprintf(out, "cert     %s\n", paths.Cert)
			fmt.Fprintf(out, "log      %s\n", paths.Log)
			fmt.Fprintf(out, "pid      %s\n", paths.Pid)
			fmt.Fprintf(out, "root_crt %s\n", paths.RootCRT)
			fmt.Fprintf(out, "state    %s\n", paths.State)
			return nil
		},
	}
	root.AddCommand(pathCmd, newConfigShowCmd(), newConfigTLSCmd(), newConfigProxyCmd(), newConfigWAFCmd(), newConfigValidateCmd(), newConfigVersionsCmd(), newConfigDiffCmd(), newConfigApplyCmd(), newConfigRollbackCmd())
	return root
}

// ResolvePaths 返回当前编译布局下的绝对路径。
func ResolvePaths() RuntimePaths {
	return RuntimePaths{
		Config:  toAbs(config.CONFIG_FILE_PATH),
		Cert:    toAbs(config.CERT_DIR),
		Log:     toAbs(config.DEFAULT_LOG_ROOT),
		Pid:     toAbs(config.PID_FILE),
		RootCRT: toAbs(filepath.Join(config.ROOT_CRT_DIR, config.ROOT_CRT_NAME+".crt")),
		State:   toAbs(config.STATE_DIR),
	}
}

// toAbs 把归档布局的相对路径固定到当前工作目录：输出一律是绝对路径，
// 控制面与桌面端不需要再自己拼。
func toAbs(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}
