package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"fast-https/agent/model"
)

func main() {
	configPath := flag.String("config", "agent.json", "Agent 配置文件；不存在时按环境变量和默认值运行")
	monitorDir := flag.String("monitor-dir", "", "覆盖配置里的 Monitor 事件目录")
	stateDir := flag.String("state-dir", "", "覆盖配置里的 Agent 状态目录")
	once := flag.Bool("once", false, "读完当前事件文件后退出")
	flag.Parse()

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
	if *monitorDir != "" {
		cfg.MonitorDir = *monitorDir
	}
	if mount := os.Getenv("FASTHTTPS_AGENT_STATE_MOUNT"); mount != "" && cfg.StateDir == "/var/lib/fast-https/agent" {
		cfg.StateDir = mount
	}
	if *stateDir != "" {
		cfg.StateDir = *stateDir
	}
	cfg.alerts, err = newAlertSink(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent: notifications disabled: %v\n", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *once {
		if err := runOnce(ctx, cfg); err != nil {
			fmt.Fprintf(os.Stderr, "agent: %v\n", err)
			os.Exit(1)
		}
		return
	}
	// 首次启动先串行完成迁移，避免观测与事件两个连接并发 ALTER TABLE。
	observations, err := OpenStore(cfg.StateDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
	defer observations.Close()
	// 诊断可能等待外部命令或模型。最新指标独立刷新，不受事件积压影响。
	done := make(chan struct{})
	go func() { defer close(done); observations.watchObservations(ctx, cfg) }()
	defer func() { stop(); <-done }()
	if provider := cfg.models(); cfg.ModelAnalysis && provider != nil {
		// 规则提交后独立分析，模型请求期间不持有数据库连接。
		finished := make(chan struct{})
		go func() { defer close(finished); observations.watchAnalysis(ctx, provider) }()
		defer func() { stop(); <-finished }()
	}
	if cfg.alerts != nil {
		sender, err := OpenStore(cfg.StateDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "agent: alert queue unavailable")
		} else {
			sent := make(chan struct{})
			go func() {
				defer close(sent)
				defer sender.Close()
				sender.watchAlerts(ctx, cfg)
			}()
			defer func() { stop(); <-sent }()
		}
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var nextCertCheck time.Time
	for {
		checkCerts := !time.Now().Before(nextCertCheck)
		err := runEventCycle(ctx, cfg, checkCerts)
		if checkCerts && err == nil {
			nextCertCheck = time.Now().Add(time.Minute)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runOnce(ctx context.Context, cfg Config) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return runCycle(ctx, cfg, true)
}
func runCycle(ctx context.Context, cfg Config, checkCerts bool) error {
	// 单次模式仅消费事件和生成模拟建议。
	cfg.AutoRestartHang = false
	st, err := OpenStore(cfg.StateDir)
	if err != nil {
		return err
	}
	stopHistory := st.startHistory(cfg.StateDir)
	defer stopHistory()
	_, err = st.refreshObservation(ctx, cfg)
	st.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent: observation: %v\n", err)
	}
	return processEvents(ctx, cfg, checkCerts, true)
}
func runEventCycle(ctx context.Context, cfg Config, checkCerts bool) error {
	return processEvents(ctx, cfg, checkCerts, false)
}

func processEvents(ctx context.Context, cfg Config, checkCerts, waitAnalysis bool) (runErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	st, err := OpenStore(cfg.StateDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if cfg.alerts != nil {
		st.alertTarget = cfg.alerts.target
	}
	pulse := func() {
		_, _ = st.db.Exec(`INSERT INTO agent_heartbeat(id,agent_id,pid,started_at,heartbeat_at) VALUES(1,'local',?,?,?)
 ON CONFLICT(id) DO UPDATE SET pid=excluded.pid,started_at=excluded.started_at,heartbeat_at=excluded.heartbeat_at`,
			os.Getpid(), processStarted.UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339))
	}
	pulse()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				pulse()
			}
		}
	}()
	var added IngestResult
	defer func() {
		close(stop)
		<-done
		beat(cfg, time.Now(), added.Added > 0, runErr)
	}()
	added, err = ingestStore(st, cfg.MonitorDir, now)
	if err != nil {
		return err
	}
	if cfg.alerts != nil {
		select {
		case cfg.alerts.ingested <- struct{}{}:
		default:
		}
	}
	if checkCerts {
		if _, err := st.pollCerts(ctx, cfg.MonitorDir, cfg.FastHTTPSBin, cfg.CertWarnDays, nil, now); err != nil {
			return err
		}
	}
	if _, err := CollectPending(cfg.StateDir, CollectOptions{MonitorDir: cfg.MonitorDir, Binary: cfg.FastHTTPSBin, RuntimeURL: cfg.RuntimeURL, Now: now, Ctx: ctx}); err != nil {
		return err
	}
	provider := cfg.models()
	_, err = diagnosePending(ctx, cfg.StateDir, time.Now(), provider, time.Duration(cfg.ApprovalTTLSeconds)*time.Second, cfg.ModelAnalysis)
	if err != nil {
		return err
	}
	enabled := cfg.ModelAnalysis && provider != nil
	if err := st.expireAnalysis(ctx, enabled); err != nil {
		fmt.Fprintln(os.Stderr, "agent: analysis cleanup unavailable")
	}
	if !waitAnalysis || !enabled {
		return nil
	}
	// 单次运行也持续更新心跳，直到所有分析结束。
	for {
		more, err := st.analyzeNext(ctx, provider)
		if err != nil || !more {
			return err
		}
	}
}

func beat(cfg Config, now time.Time, sawEvent bool, runErr error) {
	st, err := OpenStore(cfg.StateDir)
	if err != nil {
		return
	}
	defer st.Close()
	lastEvent := ""
	if sawEvent {
		lastEvent = now.UTC().Format(time.RFC3339)
	}
	msg := ""
	if runErr != nil {
		msg = runErr.Error()
	}
	_ = st.Beat(now, os.Getpid(), processStarted.UTC().Format(time.RFC3339), lastEvent, msg)
}

var processStarted = time.Now()

func (c Config) models() model.Provider {
	return model.FromEnv(c.ModelURL, c.Model, c.ModelExternalURL, c.ModelExternal, c.ModelKey, c.ModelExternalKey)
}
