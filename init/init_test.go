package init

import (
	"testing"
	"time"
)

func TestCacheManagerInitAndStop(t *testing.T) {
	// 重复启动应先回收前一个协程，停止应能立即退出且可幂等调用。
	CacheManagerInit()
	CacheManagerInit()

	done := make(chan struct{})
	go func() {
		StopCacheManager()
		StopCacheManager()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StopCacheManager did not exit within 2s")
	}
}
