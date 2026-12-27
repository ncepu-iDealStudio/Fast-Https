package cmd

import (
	"context"
	"fast-https/cmd/internal/cli"
	"fmt"
	"strings"
	"time"

	"fast-https/config"
	"fast-https/management/operation"
	"fast-https/modules/proxy"

	"github.com/spf13/cobra"
)

func newUpstreamCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "upstream",
		Short:        cli.T("管理上游摘除名单或执行单次健康探测", "manage upstream drain list or run a one-shot health probe"),
		SilenceUsage: true,
		RunE:         func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.AddCommand(newUpstreamDrainCmd(true), newUpstreamDrainCmd(false), newUpstreamProbeCmd())
	return root
}

func newUpstreamProbeCmd() *cobra.Command {
	var scheme, path, host, ca, serverName string
	var expect []int
	var timeoutMS int
	var insecure bool
	c := &cobra.Command{
		Use:          "probe <address>",
		Short:        cli.T("对指定上游节点执行一次只读健康探测（不改配置、不影响计数）", "run a one-shot read-only health probe against one upstream"),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if timeoutMS < 100 || timeoutMS > 30000 {
				return cli.UsageError(fmt.Errorf("--timeout-ms must be 100..30000"))
			}
			for _, code := range expect {
				if code < 100 || code > 599 {
					return cli.UsageError(fmt.Errorf("--expect contains invalid HTTP status %d", code))
				}
			}
			rawAddr := strings.TrimSpace(args[0])
			if scheme == "" {
				if strings.HasPrefix(rawAddr, "https://") {
					scheme = "https"
				} else {
					scheme = "http"
				}
			}
			res := proxy.ProbeOnce(context.Background(), proxy.ProbeOnceRequest{
				Address:      rawAddr,
				Scheme:       scheme,
				Path:         path,
				Host:         host,
				ExpectStatus: expect,
				Timeout:      time.Duration(timeoutMS) * time.Millisecond,
				ProxySSL: config.ProxySSL{
					CA:                 ca,
					ServerName:         serverName,
					InsecureSkipVerify: insecure,
				},
			})
			if cli.JSONMode(cmd) {
				return cli.EmitOK(cmd, "upstream.probe", res, nil)
			}
			status := "FAIL"
			if res.OK {
				status = "OK"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s://%s%s\tstatus=%d\tlatency=%dms\tphase=%s",
				status, res.Scheme, res.Address, res.Path, res.HTTPStatus, res.LatencyMS, res.Phase)
			if res.Error != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "\terror=%s", res.Error)
			}
			fmt.Fprintln(cmd.OutOrStdout())
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&scheme, "scheme", "", cli.T("探测协议：http 或 https", "probe scheme: http or https"))
	f.StringVar(&path, "path", "/health", cli.T("只读相对健康检查路径", "read-only relative health check path"))
	f.StringVar(&host, "host", "", cli.T("可选 Host 请求头", "optional Host header"))
	f.IntSliceVar(&expect, "expect", []int{200}, cli.T("期望的 HTTP 状态码列表", "expected HTTP status codes"))
	f.IntVar(&timeoutMS, "timeout-ms", 1000, cli.T("单次超时毫秒数（100-30000）", "probe timeout in milliseconds (100-30000)"))
	f.StringVar(&ca, "ca", "", cli.T("HTTPS 自定义 CA 证书路径", "custom CA path for HTTPS probe"))
	f.StringVar(&serverName, "server-name", "", cli.T("HTTPS SNI 主机名", "TLS SNI server name"))
	f.BoolVar(&insecure, "insecure", false, cli.T("跳过 HTTPS 上游证书校验", "skip TLS certificate verification"))
	return c
}

func newUpstreamDrainCmd(drain bool) *cobra.Command {
	use := "undrain <address>"
	short := cli.T("恢复一个被摘除的上游地址", "restore a drained upstream address")
	commandID := "upstream.undrain"
	if drain {
		use = "drain <address>"
		short = cli.T("临时摘除一个上游地址", "temporarily drain one upstream address")
		commandID = "upstream.drain"
	}
	c := &cobra.Command{
		Use:          use,
		Short:        short,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUpstreamDrain(cmd, commandID, drain, args[0])
		},
	}
	cli.AddConfigFlag(c)
	c.Flags().Bool("yes", false, cli.T("确认修改摘除名单", "confirm the drain list change"))
	return c
}

func runUpstreamDrain(cmd *cobra.Command, commandID string, drain bool, addr string) error {
	yes, _ := cmd.Flags().GetBool("yes")
	if !yes {
		return cli.UsageError(fmt.Errorf("--yes is required"))
	}
	host := proxyHost(addr)
	if host == "" {
		return &cli.CLIError{Command: commandID, Code: cli.CodeNotFound, Message: "upstream address is not usable"}
	}
	path, _ := cmd.Flags().GetString("config")
	if path == "" {
		path = config.CONFIG_FILE_PATH
	}
	release, err := lockDrain(commandID)
	if err != nil {
		return err
	}
	defer release()
	groups, err := config.ProxyPeerGroups(path)
	if err != nil {
		return &cli.CLIError{Command: commandID, Code: cli.CodeConfigInvalid, Message: err.Error(), Cause: err}
	}
	current, err := proxy.ReadDrained()
	if err != nil {
		return err
	}
	next := append([]string{}, current...)
	if drain {
		if err := proxy.EvaluateDrain(groups, current, host); err != nil {
			code := cli.CodeNotFound
			if err == proxy.ErrLastUpstream {
				code = cli.CodeOperationFailed
			}
			return &cli.CLIError{Command: commandID, Code: code, Message: err.Error(), Cause: err}
		}
		next = append(next, host)
	} else {
		kept := next[:0]
		for _, item := range next {
			if item != host {
				kept = append(kept, item)
			}
		}
		next = kept
	}
	rid, _ := cmd.Flags().GetString("request-id")
	store := operation.Store{Dir: cli.StateDir()}
	rec, err := store.Begin(operation.BeginInput{
		RequestID: rid,
		Command:   commandID,
		Args:      map[string]string{"address": host},
		Phase:     "started",
	})
	if err != nil {
		return cli.FromStateError(commandID, err)
	}
	if rec.Status == operation.StatusSucceeded {
		if cli.JSONMode(cmd) {
			return cli.EmitOK(cmd, commandID, map[string]any{"idempotent": true, "address": host, "operation_id": rec.ID}, nil)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", commandID, host)
		return nil
	}
	if err := proxy.SaveDrained(next); err != nil {
		_, _ = store.Finish(rec, operation.StatusFailed, "failed", nil, &operation.ErrorBody{Message: err.Error()})
		return &cli.CLIError{Command: commandID, Code: cli.CodeOperationFailed, Message: err.Error(), Cause: err}
	}
	rec, err = store.Finish(rec, operation.StatusSucceeded, "committed", map[string]any{"address": host}, nil)
	if err != nil {
		return cli.FromStateError(commandID, err)
	}
	if cli.JSONMode(cmd) {
		return cli.EmitOK(cmd, commandID, map[string]any{"address": host, "operation_id": rec.ID, "drained": proxy.DrainedList()}, nil)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", commandID, host)
	return nil
}

func proxyHost(addr string) string {
	// 与快照使用同一套 host:port 规则。空协议时补上，便于 metric 函数识别。
	if addr == "" {
		return ""
	}
	return proxy.NormalizePeer(addr)
}

func lockDrain(command string) (func(), error) {
	release, err := proxy.LockDrain()
	if err != nil {
		return nil, &cli.CLIError{Command: command, Code: cli.CodeConflict, Message: "cannot lock upstream drain list: " + err.Error(), Cause: err}
	}
	return release, nil
}
