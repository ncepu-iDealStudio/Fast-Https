package configcmd

import (
	"fmt"
	"os"
	"strings"

	"fast-https/cmd/internal/cli"
	"fast-https/config"

	"github.com/spf13/cobra"
)

// config waf：配置顶层 waf 段（模式、阻断/日志阈值、全局默认检测器）。
//
// 与 config tls / config proxy 同一套路：文本级局部替换 waf 段，注释与其它字段原样保留；
// 写入前校验合法性，支持 --dry-run、--yes 与 --json。
func newConfigWAFCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "waf",
		Short: cli.T("配置应用防火墙（模式、阈值与全局检测器）", "configure the web application firewall (mode, thresholds and global detectors)"),
		Long: cli.T(
			"写入顶层 waf 段。支持 enforce（阻断）、monitor（只记录不阻断）与 disabled（关闭）。\n\n"+
				"--mode 设置运行模式；--block-threshold 与 --log-threshold 设置评分阈值（0 表示默认值 50/25）。\n"+
				"--detectors 接受逗号分隔的检测器名（如 sqli,xss,lfi,cmdi,xxe,ssrf,ssti,nosqli,smuggling,openredirect,graphql,crlf,ldapi）；传空值表示清空。\n"+
				"--clear 清除整个 waf 段回到默认状态。\n"+
				"只改写 waf 段，注释与其它字段原样保留。新配置在下次 reload 或启动时生效；不自动 reload。\n"+
				"脚本中非 dry-run 必须加 --yes；在终端里会先询问 y/N。",
			"Write the top-level waf section. Supports enforce (block), monitor (log only) and disabled.\n\n"+
				"--mode sets the mode; --block-threshold and --log-threshold set score thresholds (0 uses defaults 50/25).\n"+
				"--detectors accepts comma-separated detector names (e.g. sqli,xss,lfi,cmdi,xxe,ssrf,ssti,nosqli,smuggling,openredirect,graphql,crlf,ldapi); empty clears.\n"+
				"--clear removes the whole waf section.\n"+
				"Only the waf section is rewritten; comments and other fields are preserved.\n"+
				"The change takes effect on the next reload or restart; no reload is triggered.\n"+
				"Unless --dry-run, scripts must pass --yes; interactive terminals are asked y/N first."),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runConfigWAFSet,
	}
	cli.AddConfigFlag(c)
	c.Flags().String("mode", "", cli.T("WAF 模式：enforce、monitor 或 disabled", "WAF mode: enforce, monitor or disabled"))
	c.Flags().Int("block-threshold", 0, cli.T("阻断评分阈值，0 表示默认 50", "block score threshold, 0 uses default 50"))
	c.Flags().Int("log-threshold", 0, cli.T("记录评分阈值，0 表示默认 25", "log score threshold, 0 uses default 25"))
	c.Flags().String("detectors", "", cli.T("全局检测器列表（逗号分隔）；传空表示清空", "global detector list (comma separated); empty clears"))
	c.Flags().Bool("clear", false, cli.T("清除整个 waf 配置段", "clear the entire waf section"))
	c.Flags().Bool("dry-run", false, cli.T("只打印改写后的配置，不写盘", "print the patched config instead of writing it"))
	c.Flags().Bool("yes", false, cli.T("确认写入（非 dry-run 时，脚本必须显式传入；终端中会询问 y/N）", "confirm the write (required in scripts; interactive terminals are asked y/N)"))

	show := &cobra.Command{
		Use:          "show",
		Short:        cli.T("显示当前的 waf 配置", "show the current waf configuration"),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runConfigWAFShow,
	}
	cli.AddConfigFlag(show)
	c.AddCommand(show)
	return c
}

func runConfigWAFSet(cmd *cobra.Command, _ []string) error {
	path, _ := cmd.Flags().GetString("config")
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	clearAll, _ := cmd.Flags().GetBool("clear")

	if !clearAll && !cmd.Flags().Changed("mode") && !cmd.Flags().Changed("block-threshold") &&
		!cmd.Flags().Changed("log-threshold") && !cmd.Flags().Changed("detectors") {
		return cli.UsageError(fmt.Errorf("at least one waf flag is required; use `config waf show` to inspect"))
	}

	section, err := config.ReadWAFSection(path)
	if err != nil {
		return configInvalid("config.waf", err)
	}

	if clearAll {
		section = config.WAFConfig{}
	} else {
		if cmd.Flags().Changed("mode") {
			mode, _ := cmd.Flags().GetString("mode")
			section.Mode = strings.TrimSpace(mode)
		}
		if cmd.Flags().Changed("block-threshold") {
			v, _ := cmd.Flags().GetInt("block-threshold")
			section.BlockThreshold = v
		}
		if cmd.Flags().Changed("log-threshold") {
			v, _ := cmd.Flags().GetInt("log-threshold")
			section.LogThreshold = v
		}
		if cmd.Flags().Changed("detectors") {
			raw, _ := cmd.Flags().GetString("detectors")
			section.Detectors = splitList(raw)
		}
	}

	patched, err := config.PreviewWAFSection(path, &section)
	if err != nil {
		return configInvalid("config.waf", err)
	}
	if dryRun {
		if cli.JSONMode(cmd) {
			return cli.EmitOK(cmd, "config.waf", map[string]any{"dry_run": true, "waf": section}, nil)
		}
		fmt.Fprint(cmd.OutOrStdout(), string(patched))
		return nil
	}
	if err := cli.ConfirmWrite(cmd, cli.T("写入 waf 配置", "write waf config")); err != nil {
		return err
	}
	if _, err := cli.RunSectionTxnCmd(cmd, "config.waf", "config waf",
		map[string]string{"config": path}, func(candMain string) error {
			body, err := config.PreviewWAFSection(candMain, &section)
			if err != nil {
				return configInvalid("config.waf", err)
			}
			return os.WriteFile(candMain, body, 0o644)
		}); err != nil {
		return err
	}
	if cli.JSONMode(cmd) {
		return cli.EmitOK(cmd, "config.waf", map[string]any{"config": path, "waf": section}, nil)
	}
	if config.IsDefaultWAF(section) {
		fmt.Fprintf(cmd.OutOrStdout(), "已清除 waf 配置（%s）；下次 reload 或启动时生效\n", path)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "waf 配置已写入 %s；下次 reload 或启动时生效\n", path)
	return nil
}

func runConfigWAFShow(cmd *cobra.Command, _ []string) error {
	path, _ := cmd.Flags().GetString("config")
	section, err := config.ReadWAFSection(path)
	if err != nil {
		return configInvalid("config.waf", err)
	}
	if cli.JSONMode(cmd) {
		return cli.EmitOK(cmd, "config.waf.show", map[string]any{
			"configured": !config.IsDefaultWAF(section),
			"waf":        section,
		}, nil)
	}
	if config.IsDefaultWAF(section) {
		fmt.Fprintln(cmd.OutOrStdout(), "waf 未配置（仅当站点 location 配置 appfirewall 时启用）")
		return nil
	}
	mode := section.Mode
	if mode == "" {
		mode = "enforce"
	}
	blockT := section.BlockThreshold
	if blockT == 0 {
		blockT = config.DefaultWAFBlockThreshold
	}
	logT := section.LogThreshold
	if logT == 0 {
		logT = config.DefaultWAFLogThreshold
	}
	dets := "（默认按 location 或全量）"
	if len(section.Detectors) > 0 {
		dets = strings.Join(section.Detectors, ", ")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "mode:            %s\nblock_threshold: %d\nlog_threshold:   %d\ndetectors:       %s\nexclusions:      %d\n",
		mode, blockT, logT, dets, len(section.Exclusions))
	return nil
}
