package servicecmd

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	initialization "fast-https/init"
	"fast-https/modules/appfirewall"
	"fast-https/modules/auth"
	"fast-https/modules/cache"
	"fast-https/modules/certmanager"
	"fast-https/modules/dev_mod"
	"fast-https/modules/proxy"
	"fast-https/modules/proxy_tcp"
	"fast-https/modules/rewrite"
	"fast-https/modules/safe"
	"fast-https/modules/static"
	"fast-https/modules/websocket"
	"fast-https/runtime/listener"
	"fast-https/runtime/metrics"
)

// RegisterHandlers installs the production location handlers.
// start calls it before ServerInit. Importing a handler package
// no longer registers it.
func RegisterHandlers() {
	static.Register()
	proxy.Register()
	rewrite.Register()
	devmod.Register()
}

// RegisterServices installs connection filters, location limits, authentication,
// TCP proxy, WebSocket, and the post-listen security initialization.
// A nil hook inside core allows the event, so this must run before ServerInit.
func RegisterServices(stopRenewEndpoint func()) {
	core.SetServices(core.Services{
		RejectConn:     rejectConn,
		HandleListen:   handleListen,
		RejectLocation: rejectLocation,
		RejectAuth:     rejectAuth,
		// Reject 钩子契约是"返回 true = 拒绝"，Allowed 是"返回 true = 放行"，
		// 此处取反对齐
		RejectWAF: rejectWAF,
		// ACME 的挑战应答钩子必须在监听器重载**之前**重新对齐：
		// listenSsl 建 tls.Config 时读 TLSALPNEnabled()，晚一步就白重建。
		// 缓存区目录也在这里补齐：运行时层不允许依赖 modules，只能由组合根挂钩子。
		BeforeListenReload: func() {
			certmanager.ReconcileHooks()
			cache.GCacheContainer.EnsureDirs()
		},
		AfterListen:        afterListen,
		AfterStop: func() {
			StopRuntimeEndpoint()
			stopRenewEndpoint()
			afterStop()
		},
	})
	// 按启动时的配置挂上 ACME 钩子。未启用时不挂任何钩子，
	// 请求热路径保持不变。
	certmanager.ReconcileHooks()
	metrics.RegisterSection("upstream", func() (any, bool) {
		return proxy.Snapshot()
	})
	metrics.RegisterSection("cache", func() (any, bool) {
		return cache.GCacheContainer.Snapshot(), true
	})
	metrics.RegisterSection("waf", func() (any, bool) {
		return appfirewall.Snapshot()
	})
	metrics.RegisterSection("safe", func() (any, bool) {
		return safe.RuntimeControlSnapshot(), true
	})
}

// rejectWAF 把防火墙的"放行"语义翻译成 Reject 钩子的"拒绝"语义。
func rejectWAF(cfg *listener.ListenCfg, ev *core.Event) bool {
	return !appfirewall.Allowed(cfg, ev)
}

// afterListen 在监听器创建后与每次 reload 时重建安全状态与防火墙引擎。
func afterListen() {
	safe.Init()
	if err := appfirewall.BuildWAF(config.Current()); err != nil {
		// 构建失败已保留旧引擎（或空引擎），不阻断 reload
		logging.ConsoleLog.Error().Msg("waf init kept previous engine")
	}
	// 监听已就绪，自签证书也已在位：此时对齐后台申请任务与隔离的主动健康检测任务。
	// 启动与 reload 走同一条路径——reload 只重建运行期有差异的部分，
	// 配置没变时不打断 certmagic 的续期调度。
	certmanager.Reconcile()
	proxy.SyncActiveProbes(config.Current())
}

func afterStop() {
	proxy.StopActiveProbes()
	initialization.StopCacheManager()
	certmanager.Stop()
	appfirewall.ShutdownWAF()
	logging.CloseLogFiles()
}

func rejectConn(ev *core.Event) bool {
	if safe.IsInBlacklist(ev) {
		return true
	}
	return !safe.Bucket(ev)
}

func handleListen(ev *core.Event) bool {
	if ev.LisInfo != nil && (ev.LisInfo.LisType == 2 || ev.LisInfo.LisType == config.PROXY_TCP) {
		cfgs := ev.LisInfo.Cfgs()
		if len(cfgs) > 0 {
			proxy_tcp.ProxyEventTcp(ev, cfgs[0].ProxyAddr)
			return true
		}
	}
	if ev.Upgraded && ev.Upgrade == "websocket" {
		websocket.WebSocketHandler(ev)
		return true
	}
	return false
}

func rejectLocation(cfg *listener.ListenCfg, ev *core.Event) bool {
	cl := safe.CountLimitFor(cfg.ID)
	ip := safe.ClientIP(ev)
	if cl != nil && !cl.Insert(ip) {
		safe.CountHandler(ev.RR)
		return true
	}
	return false
}

func rejectAuth(cfg *listener.ListenCfg, ev *core.Event) bool {
	return !auth.AuthHandler(cfg, ev)
}
