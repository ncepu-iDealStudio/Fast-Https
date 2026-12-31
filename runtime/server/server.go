// Package server 运行监听器、分发连接，并处理优雅停机与重载信号。
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/events"
	"fast-https/runtime/listener"
	"fast-https/runtime/metrics"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Server defines the core components of the server
// 服务器核心组件定义
// GracefulStopTimeout is how long SIGTERM and SIGQUIT wait for in-flight handlers.
const GracefulStopTimeout = 5 * time.Second

type Server struct {
	// Wg is used for server startup and shutdown synchronization
	// 用于同步服务器的启动和关闭
	Wg sync.WaitGroup
	// Listens holds all listener instances
	// 保存所有监听器实例
	Listens []*listener.Listener

	connWg   sync.WaitGroup
	wgAdded  atomic.Bool
	mu       sync.Mutex
	stopping bool
	stopOnce sync.Once
	sigStop  func()

	// reloadMu 串行化整条 reload 流水线（配置加载 → 钩子对齐 → 监听器
	// 增删改 → 指标发布）。并发信号或命令后到的等待前一次完成，避免两次
	// reload 同时改写 GLisinfos / s.Listens 造成乱序或半截状态。
	reloadMu sync.Mutex
}

// initModules initializes all modules that need to be initialized after the listener
// Including security module and dynamic log registration
//
// 初始化所有需要在监听器之后初始化的模块
// 包括安全模块和动态日志注册等
func initModules() {
	// Listeners already exist. Reload calls this again.
	core.RunAfterListen()
	dynlog.LogRegister()
}

// ServerInit initializes and returns a new server instance
// It sets up signal handling, initializes listeners and other modules
//
// Returns:
//   - *Server: The initialized server instance
//
// 初始化并返回一个新的服务器实例
func (s *Server) ensureWg() {
	if s.wgAdded.CompareAndSwap(false, true) {
		s.Wg.Add(1)
	}
}

// 设置信号处理，初始化监听器和其他模块
func ServerInit() *Server {
	s := Server{}
	metrics.RecordProcessStart()

	if err := core.MissingHandlers(config.Current().Servers); err != nil {
		logging.ConsoleLog.Fatal().Msgf("refuse to listen: %s", err.Error())
	}

	// 端口横幅由组合根打印，调度层不依赖展示层。
	s.Listens = listener.ListenWithCfg()
	publishListeners(s.Listens)

	initModules()
	metrics.SetConfigSHA256(config.EffectiveConfigSHA256(config.Current()))
	metrics.MarkRunning()

	// 在监听器与模块全部初始化完毕且 Wg 已置位后再注册信号监听，
	// 避免启动中途收到 SIGTERM 触发 WaitGroup 负数 panic 或 SIGINT 与初始化竞态。
	s.ensureWg()
	sigchnl := make(chan os.Signal, 4)
	sigDone := make(chan struct{})
	signal.Notify(sigchnl, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGINT)
	s.sigStop = func() {
		signal.Stop(sigchnl)
		close(sigDone)
	}
	go func(s *Server) {
		for {
			select {
			case sig_num := <-sigchnl:
				s.SigHandler(sig_num)
			case <-sigDone:
				return
			}
		}
	}(&s)

	return &s
}

// ScanPorts scans configured ports to check if they are already in use
//
// Returns:
//   - error: Returns error if ports are in use, nil otherwise
//
// 检查的是**配置里**的端口，不是已建立的监听器：启动阶段 GLisinfos 还是空的，
// 用 FindOldPorts 等于什么都不检查，端口被占用只能等监听失败才发现。
func ScanPorts() error {
	for _, port := range listener.FindPorts() {
		conn, err := net.Listen("tcp", listener.BindHost+":"+port)
		if err != nil {
			return fmt.Errorf("port %s is already in use: %w", port, err)
		}
		_ = conn.Close()
	}
	return nil
}

// signalEffect is what the process should do with one OS signal.
// SIGINT reloads on every platform. Stopping uses SIGTERM, SIGQUIT, or the stop command.
type signalEffect int

const (
	signalIgnore signalEffect = iota
	signalStop
	signalReload
)

func signalEffectOf(sig os.Signal) signalEffect {
	switch sig {
	case syscall.SIGTERM, syscall.SIGQUIT:
		return signalStop
	case syscall.SIGINT:
		return signalReload
	default:
		return signalIgnore
	}
}

// SigHandler handles system signals received by the server.
// SIGTERM and SIGQUIT stop the process. SIGINT reloads configuration.
func (s *Server) SigHandler(sig os.Signal) {
	switch signalEffectOf(sig) {
	case signalStop:
		s.gracefulStop()
	case signalReload:
		logging.ConsoleLog.Info().Msg("========= server reload start ========")
		s.Reload()
	}
}

// gracefulStop stops accepting, waits for in-flight handlers, then unblocks Run.
// The wait ends at GracefulStopTimeout even if a handler is still running.
// 与 reload 共用 reloadMu：停止开始后不再允许 reload 改写监听器表，
// 避免 drain 拿旧表、reload 换新表交错。
func (s *Server) gracefulStop() {
	s.stopOnce.Do(func() {
		if s.sigStop != nil {
			s.sigStop()
		}
		s.reloadMu.Lock()
		defer s.reloadMu.Unlock()

		logging.PrintInfo("The server got a stop signal")
		metrics.MarkStopping()
		core.RunBeforeStop()
		s.drainConnections(config.Current().Limit.ShutdownTimeoutDuration())
		core.RunAfterStop()
		s.Wg.Done()
	})
}

// drainConnections cancels listeners and waits until tracked handlers return.
func (s *Server) drainConnections(timeout time.Duration) {
	s.mu.Lock()
	s.stopping = true
	listens := append([]*listener.Listener(nil), s.Listens...)
	s.mu.Unlock()
	for i := range listens {
		if listens[i].Cancel != nil {
			listens[i].Cancel()
		}
	}
	done := make(chan struct{})
	go func() {
		s.connWg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		logging.ConsoleLog.Info().Msg("graceful stop timed out")
		metrics.NoteStopTimeout()
	}
}

// serveConnHandler 默认把连接交给 HTTP/1.1 或 HTTP/2 事件循环。
// 测试替换它，避免走到真实解析。
var serveConnHandler = dispatchConn

func dispatchConn(lis *listener.Listener, conn net.Conn, ctx context.Context) {
	if lis.LisType == listener.LisTypeH2 {
		if tc, ok := conn.(*tls.Conn); ok {
			_ = tc.SetDeadline(time.Now().Add(config.Current().Limit.ReadTimeoutDuration()))
			err := tc.HandshakeContext(ctx)
			_ = tc.SetDeadline(time.Time{})
			if err != nil {
				logging.ConsoleLog.Debug().Msgf("h2 tls handshake failed: %v", err)
				_ = conn.Close()
				return
			}
			// 客户端协商为 http/1.1（例如 wss:// WebSocket 升级或传统 TLS 客户端）时，
			// 走 HTTP/1.1 事件循环，不再强行套进 HTTP/2。
			if tc.ConnectionState().NegotiatedProtocol != "h2" {
				events.HandleEvent(lis, conn, ctx)
				return
			}
		}
		events.H2HandleEvent(lis, conn, ctx)
	} else {
		events.HandleEvent(lis, conn, ctx)
	}
}

func (s *Server) serveConn(lis *listener.Listener, conn net.Conn, ctx context.Context) {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.connWg.Add(1)
	s.mu.Unlock()
	metrics.ConnAccepted()
	go func() {
		defer s.connWg.Done()
		defer metrics.ConnClosed()
		// 单个连接内模块代码的 panic 只能带走这条连接，不能带走进程。
		defer func() {
			if r := recover(); r != nil {
				logging.ConsoleLog.Error().Msgf("connection handler panic: %v\n%s", r, debug.Stack())
			}
		}()
		serveConnHandler(lis, conn, ctx)
	}()
}

// serveListener handles listening and serving on a single port
//
// Features:
//   - Continuously accepts new connection requests
//   - Handles different types of connections (HTTP/1.1 or HTTP/2)
//   - Supports graceful shutdown
//
// 处理单个端口的监听和服务。
// reload 热更新通过 *Listener 上的配置快照到达这里，本函数不需要重启。
func (s *Server) serveListener(lis *listener.Listener) {
	ctx := lis.Ctx
	go func() {
		<-ctx.Done()
		if lis.Lfd != nil {
			_ = lis.Lfd.Close()
		}
	}()

out:
	for {
		select {
		case <-ctx.Done():
			logging.ConsoleLog.Debug().Msgf("Server on port %s is shutting down...\n", lis.Port)
			return
		default:

			conn, err := lis.Lfd.Accept()
			logging.ConsoleLog.Debug().Msgf("listener ptr %p, conn ptr %p", lis, conn)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
					break out
				}
				// 瞬时错误（如 fd 用尽）退避后继续 accept，端口不能因一次错误停摆。
				logging.ConsoleLog.Debug().Msgf("Error accepting connection: %v", err)
				time.Sleep(10 * time.Millisecond)
				continue
			}

			s.serveConn(lis, conn, ctx)

		}
	}

	logging.ConsoleLog.Debug().Msgf("listening :%s shutdown ,it will not accept any connections", lis.Port)
}

var reloadConfig = config.Reload

// Reload reloads the server configuration.
// An invalid file, including a missing certificate, leaves the current listeners open.
// Concurrent callers are serialized: the later one waits for the earlier to finish,
// so listener table writes never interleave.
func (s *Server) Reload() {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	// 停止已开始（或已完成）时不再重建监听器：否则 reload 会在退出前
	// 把刚被 drain 的端口重新拉起来。gracefulStop 与本函数同一把锁，
	// 这里读到 true 只可能来自一次已经结束的停止。
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if stopping {
		logging.ConsoleLog.Info().Msg("reload skipped: server is stopping")
		return
	}

	metrics.MarkReloading()
	defer metrics.MarkRunning()

	if err := reloadConfig(); err != nil {
		logging.ConsoleLog.Error().Msgf("reload kept previous config: %s", err.Error())
		metrics.NoteReloadFailure()
		return
	}
	if err := logging.Open(config.Current().LogRoot); err != nil {
		logging.ConsoleLog.Error().Msgf("reload kept previous log files: %s", err.Error())
	}

	// 数据面钩子（ACME 的 acme-tls/1 provider、缓存区目录等）必须先按新配置就位：
	// listenSsl 在构造 tls.Config 时读它们，晚一步这一次重建就白做。
	core.RunBeforeListenReload()

	lisAll, lisAdded, removed := listener.ReloadListenCfg()

	removedSet := make(map[string]struct{}, len(removed))
	for _, port := range removed {
		removedSet[port] = struct{}{}
	}

	// 关闭被移除/类型变化的旧监听器。
	// common 端口的配置热更新已由 ReloadListenCfg 通过同一 *Listener
	// 指针完成，在途连接经配置快照读到新配置，这里无需再做。
	s.mu.Lock()
	oldListens := append([]*listener.Listener(nil), s.Listens...)
	s.mu.Unlock()
	for _, old := range oldListens {
		if _, ok := removedSet[old.Port]; !ok {
			continue
		}

		inflight := old.InflightRequests()
		if old.Cancel != nil {
			old.Cancel()
		}
		if old.Lfd != nil {
			_ = old.Lfd.Close()
		}
		// 移除/重建端口无法“处理完再切换”：取消 ctx 会关闭 h1 连接，
		// h2 最多等 H2GracefulShutdownPeriod。把受影响请求数写进日志。
		logging.ConsoleLog.Info().
			Str("port", old.Port).
			Int64("in_flight_requests", inflight).
			Msg("reload removed listener; in-flight requests are terminated")
	}

	// 指向最新的ListenCfg数据
	s.mu.Lock()
	s.Listens = lisAll
	s.mu.Unlock()

	// 先完成限流表与 WAF 引擎重建，再放行新增监听器接流量。
	initModules()

	// 开启新增端口的监听协程开始处理事件
	s.RunAdded(lisAdded)
	publishListeners(lisAll)
	metrics.SetConfigSHA256(config.EffectiveConfigSHA256(config.Current()))
	metrics.NoteReloadSuccess()

	logging.ConsoleLog.Info().Msg("========= server reload  end  ========")
}

// publishListeners 把当前监听器写成原子副本。快照读这份副本，不读 Server.Listens。
// LisType：LisTypeHTTP(0) HTTP，LisTypeTLS(1) TLS，LisTypeTCP(2) TCP 代理，LisTypeH2(10) HTTP/2。
func publishListeners(listens []*listener.Listener) {
	out := make([]metrics.ListenerInfo, 0, len(listens))
	for _, lis := range listens {
		if lis == nil {
			continue
		}
		info := metrics.ListenerInfo{Port: lis.Port}
		switch lis.LisType {
		case listener.LisTypeH2:
			info.SSL = true
			info.H2 = true
		case listener.LisTypeTLS:
			info.SSL = true
		}
		out = append(out, info)
	}
	metrics.ReplaceListeners(out)
	metrics.SyncConfiguredSites(collectSiteMetas(listens))
	// /runtime 的 listeners[].in_flight_requests 需要实时取值：注册一个读
	// 监听器表的函数，metrics 不用反向 import runtime/listener。
	metrics.SetListenerInFlightSource(listenerInFlight)
}

// collectSiteMetas 从当前监听器配置中提取稳定的站点清单（主域名:端口）及关联后端。
func collectSiteMetas(listens []*listener.Listener) []metrics.SiteMeta {
	byKey := make(map[string]*metrics.SiteMeta)
	upSeen := make(map[string]map[string]bool)
	for _, lis := range listens {
		if lis == nil {
			continue
		}
		for _, cfg := range lis.Cfgs() {
			key := strings.TrimSpace(cfg.ServerName)
			if key == "" {
				continue
			}
			m, ok := byKey[key]
			if !ok {
				serverName := strings.TrimSuffix(key, ":"+lis.Port)
				m = &metrics.SiteMeta{
					SiteKey:    key,
					ServerName: serverName,
					Port:       lis.Port,
				}
				byKey[key] = m
				upSeen[key] = make(map[string]bool)
			}
			addUpstream := func(addr string) {
				addr = strings.TrimSpace(addr)
				if addr == "" || upSeen[key][addr] {
					return
				}
				upSeen[key][addr] = true
				m.Upstreams = append(m.Upstreams, addr)
			}
			addUpstream(cfg.ProxyAddr)
			for _, peer := range cfg.ProxyPeers {
				addUpstream(peer)
			}
		}
	}
	metas := make([]metrics.SiteMeta, 0, len(byKey))
	for _, m := range byKey {
		sort.Strings(m.Upstreams)
		metas = append(metas, *m)
	}
	sort.Slice(metas, func(i, j int) bool { return metas[i].SiteKey < metas[j].SiteKey })
	return metas
}

// listenerInFlight 汇总当前监听器表的在途请求数，供 /runtime 快照读取。
func listenerInFlight() map[string]int64 {
	listeners := listener.SnapshotListeners()
	out := make(map[string]int64, len(listeners))
	for _, lis := range listeners {
		if lis != nil {
			out[lis.Port] = lis.InflightRequests()
		}
	}
	return out
}

// RunAdded starts newly added listeners
//
// Parameters:
//   - lisAdded: List of newly added listeners
//
// Features:
//   - Starts a separate goroutine for each new listener
//
// 启动新增的监听器
func (s *Server) RunAdded(lisAdded []*listener.Listener) {
	for _, lis := range lisAdded {
		go s.serveListener(lis)
	}
}

// Run starts the server
//
// Features:
//   - Starts all configured listeners
//   - Waits for server stop signal
//
// 启动服务器，开始监听所有配置的端口
func (s *Server) Run() {
	s.mu.Lock()
	listens := append([]*listener.Listener(nil), s.Listens...)
	s.mu.Unlock()

	for _, lis := range listens {
		go s.serveListener(lis)
	}

	s.ensureWg()
	s.Wg.Wait()
}
