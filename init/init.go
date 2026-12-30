// Package init 在启动阶段串联配置、TLS 证书与各功能模块。
package init

import (
	"context"
	"fast-https/config"
	"fast-https/infra/logging"
	"fast-https/modules/cache"
	"sync"
	"time"
)

// InitSystem 按固定顺序完成进程初始化：配置、日志、证书、缓存。
func InitSystem() {

	// config initialization
	// 启动期配置不合法直接退出；reload 路径走 config.Reload，
	// 失败时保留旧配置继续服务。
	if err := config.Init(); err != nil {
		logging.ConsoleLog.Fatal().Err(err).Msg("config initialization failed")
	}
	logging.ConsoleLog.Info().Msg("config initialization finished")

	// logging initialization
	if err := logging.Open(config.Current().LogRoot); err != nil {
		logging.ConsoleLog.Warn().Err(err).Str("log_root", config.Current().LogRoot).Msg("file logging initialization failed; continuing with console logger only")
	}
	logging.ConsoleLog.Info().Msg("message initialization finished")

	// cert  initialization
	if err := CertInit(); err != nil {
		logging.ConsoleLog.Fatal().Err(err).Msg("certification initialization failed")
	}
	logging.ConsoleLog.Info().Msg("certification initialization finished")

	// load cache from desk：先补齐缓存区目录，扫描时才不会因为目录不存在而告警
	cache.GCacheContainer.EnsureDirs()
	cache.GCacheContainer.LoadCache()
	logging.ConsoleLog.Info().Msg("cache loadcache load disk cache finished")
	CacheManagerInit()
	logging.ConsoleLog.Info().Msg("cache manager initialization finished")
}

var (
	cacheMgrMu     sync.Mutex
	cacheMgrCancel context.CancelFunc
	cacheMgrDone   chan struct{}
)

// CacheManagerInit 启动缓存过期清理协程。
// 若已有运行中的清理协程，先停止旧实例再重启，避免重复调用导致协程泄漏。
func CacheManagerInit() {
	cacheMgrMu.Lock()
	defer cacheMgrMu.Unlock()

	stopCacheManagerLocked()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	cacheMgrCancel = cancel
	cacheMgrDone = done

	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			cache.GCacheContainer.ExpireCache()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// StopCacheManager 停止缓存过期清理协程并等待其退出。可重复调用。
func StopCacheManager() {
	cacheMgrMu.Lock()
	defer cacheMgrMu.Unlock()
	stopCacheManagerLocked()
}

func stopCacheManagerLocked() {
	if cacheMgrCancel != nil {
		cacheMgrCancel()
		cacheMgrCancel = nil
	}
	if cacheMgrDone != nil {
		<-cacheMgrDone
		cacheMgrDone = nil
	}
}
