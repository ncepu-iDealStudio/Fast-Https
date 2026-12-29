package main

import (
	"context"
	"encoding/json"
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
	info := flag.Bool("desktop-info", false, "输出脱敏桌面配置 / inspect sanitized settings")
	session := flag.String("desktop-session", "", "桌面只读会话 / read-only desktop session")
	flag.Parse()

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
	cfg.configPath = *configPath
	if *monitorDir != "" {
		cfg.MonitorDir = *monitorDir
	}
	if mount := os.Getenv("FASTHTTPS_AGENT_STATE_MOUNT"); mount != "" && cfg.StateDir == "/var/lib/fast-https/agent" {
		cfg.StateDir = mount
	}
	if *stateDir != "" {
		cfg.StateDir = *stateDir
	}
	if *info {
		if err := json.NewEncoder(os.Stdout).Encode(desktopInfo(cfg)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *session != "" {
		if cfg.RuntimeURL != localRuntime || *once {
			fmt.Fprintln(os.Stderr, "invalid desktop profile")
			os.Exit(1)
		}
		restrictDesktop(&cfg)
	}
	cfg.alerts, err = newAlertSink(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent: notifications disabled: %v\n", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *session != "" {
		go watchDesktopStop(ctx, stop, *session)
	}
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
	// 9E.6: 启动时先核对未终态资源调节（跨重启不重放，跨 reload 核验覆盖）。
	observations.reconcileAdjustmentsFromRuntime(ctx, cfg)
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
	eventsStore, err := OpenStore(cfg.StateDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
	defer eventsStore.Close()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var nextCertCheck, nextPrune, nextDrill time.Time
	for {
		now := time.Now()
		checkCerts := !now.Before(nextCertCheck)
		err := processEventsStore(ctx, eventsStore, cfg, checkCerts, false)
		if checkCerts && err == nil {
			nextCertCheck = time.Now().Add(time.Minute)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		}
		if !now.Before(nextDrill) {
			if err := eventsStore.runAdjustmentDrill(ctx, cfg, time.Now().UTC()); err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "agent: adjustment drill: %v\n", err)
			}
			nextDrill = time.Now().Add(10 * time.Second)
		}
		if !now.Before(nextPrune) {
			if perr := eventsStore.pruneOldRecords(now); perr == nil {
				nextPrune = now.Add(time.Hour)
			}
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
	defer st.Close()
	stopHistory := st.startHistory(cfg.StateDir)
	defer stopHistory()
	if _, err := st.refreshObservation(ctx, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "agent: observation: %v\n", err)
	}
	return processEventsStore(ctx, st, cfg, checkCerts, true)
}
func runEventCycle(ctx context.Context, cfg Config, checkCerts bool) error {
	st, err := OpenStore(cfg.StateDir)
	if err != nil {
		return err
	}
	defer st.Close()
	return processEventsStore(ctx, st, cfg, checkCerts, false)
}

func processEventsStore(ctx context.Context, st *Store, cfg Config, checkCerts, waitAnalysis bool) (runErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	if cfg.alerts != nil {
		st.alertTarget = cfg.alerts.target
	}
	st.desktopSession = cfg.desktopSession
	pulse := func() {
		_, _ = st.db.Exec(`INSERT INTO agent_heartbeat(id,agent_id,pid,started_at,heartbeat_at) VALUES(1,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET agent_id=excluded.agent_id,pid=excluded.pid,started_at=excluded.started_at,heartbeat_at=excluded.heartbeat_at`,
			st.agentID(), os.Getpid(), processStarted.UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339))
	}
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
		beatStore(st, time.Now(), added.Added > 0, runErr)
	}()
	added, err := ingestStore(st, cfg.MonitorDir, now)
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
	if _, err := collectPendingStore(st, CollectOptions{MonitorDir: cfg.MonitorDir, Binary: cfg.FastHTTPSBin, RuntimeURL: cfg.RuntimeURL, Now: now, Ctx: ctx}); err != nil {
		return err
	}
	provider := cfg.models()
	_, err = diagnosePendingStore(ctx, st, time.Now(), provider, time.Duration(cfg.ApprovalTTLSeconds)*time.Second, cfg.ModelAnalysis)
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

func beatStore(st *Store, now time.Time, sawEvent bool, runErr error) {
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
	if c.ModelDisabled {
		return nil
	}
	return model.FromConfig(
		model.Endpoint{BaseURL: c.ModelURL, Model: c.Model, APIKey: c.ModelKey, Protocol: c.ModelProtocol},
		model.Endpoint{BaseURL: c.ModelExternalURL, Model: c.ModelExternal, APIKey: c.ModelExternalKey, Protocol: c.ModelExternalProtocol},
	)
}
