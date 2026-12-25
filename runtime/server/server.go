// Package server 运行监听器、分发连接，并处理优雅停机与重载信号。
package server

import (
	"context"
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
	"sync"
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
	mu       sync.Mutex
	stopping bool
	stopOnce sync.Once
	// reloadMu 串行化整次 reload。配置快照本身是原子替换的，
	// 但「读文件 → 校验 → 重建监听器 → 发布快照」这一整段必须互斥，
	// 否则两个并发 reload 会交叉重建监听器，留下半旧半新的监听表。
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
// 设置信号处理，初始化监听器和其他模块
func ServerInit() *Server {
	s := Server{}
	metrics.RecordProcessStart()
	sigchnl := make(chan os.Signal, 1)
	signal.Notify(sigchnl)
	go func(s *Server) {
		for {
			sig_num := <-sigchnl
			s.SigHandler(sig_num)
		}
	}(&s)
	//  to do : ScanPorts

	if err := core.MissingHandlers(config.Current().Servers); err != nil {
		logging.ConsoleLog.Fatal().Msgf("refuse to listen: %s", err.Error())
	}

	// 端口横幅由组合根打印，调度层不依赖展示层。
	s.Listens = listener.ListenWithCfg()
	publishListeners(s.Listens)

	initModules()
	metrics.MarkRunning()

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
		conn, err := net.Listen("tcp", "0.0.0.0:"+port)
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
func (s *Server) gracefulStop() {
	s.stopOnce.Do(func() {
		logging.PrintInfo("The server got a stop signal")
		metrics.MarkStopping()
		core.RunBeforeStop()
		s.drainConnections(GracefulStopTimeout)
		core.RunAfterStop()
		s.Wg.Done()
	})
}

// drainConnections cancels listeners and waits until tracked handlers return.
func (s *Server) drainConnections(timeout time.Duration) {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	for i := range s.Listens {
		if s.Listens[i].Cancel != nil {
			s.Listens[i].Cancel()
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
	if lis.LisType == 10 {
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

// setConnCfg configures connection parameters
//
// Parameters:
//   - conn: Pointer to the network connection to be configured
//
// Features:
//   - Sets connection timeout to 30 seconds
//   - Each connection activity requires setting a new deadline
//
// 设置连接的配置参数
func (s *Server) setConnCfg(conn *net.Conn) {
	now := time.Now()
	(*conn).SetDeadline(now.Add(time.Second * 30))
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
// Concurrent calls are serialized: the whole read-validate-rebuild-publish
// sequence must not interleave, or two reloads can leave a half-old listen table.
func (s *Server) Reload() {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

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

	// 数据面钩子（ACME 的 acme-tls/1 provider 等）必须先按新配置就位：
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
	for _, old := range s.Listens {
		if _, ok := removedSet[old.Port]; !ok {
			continue
		}

		if old.Cancel != nil {
			old.Cancel()
		}
		if old.Lfd != nil {
			_ = old.Lfd.Close()
		}
		logging.ConsoleLog.Info().Msgf("reload removed listener on port %s", old.Port)
	}

	// 指向最新的ListenCfg数据
	s.Listens = lisAll

	// 开启新增端口的监听协程开始处理事件
	s.RunAdded(lisAdded)

	initModules()
	publishListeners(s.Listens)
	metrics.NoteReloadSuccess()

	logging.ConsoleLog.Info().Msg("========= server reload  end  ========")
}

// publishListeners 把当前监听器写成原子副本。快照读这份副本，不读 Server.Listens。
// LisType：0 HTTP，1 TLS，2 TCP 代理，10 HTTP/2。
func publishListeners(listens []*listener.Listener) {
	out := make([]metrics.ListenerInfo, 0, len(listens))
	for _, lis := range listens {
		if lis == nil {
			continue
		}
		info := metrics.ListenerInfo{Port: lis.Port}
		switch lis.LisType {
		case 10:
			info.SSL = true
			info.H2 = true
		case 1:
			info.SSL = true
		}
		out = append(out, info)
	}
	metrics.ReplaceListeners(out)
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

	listens := s.Listens

	for _, lis := range listens {
		go s.serveListener(lis)
	}

	s.Wg.Add(1)
	s.Wg.Wait()
}
