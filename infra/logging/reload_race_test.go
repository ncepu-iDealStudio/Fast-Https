package logging

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestOpenReloadRetiresOldFilesGracefully 验证 reload 切换日志目录后，
// 之前已获取旧 *zerolog.Logger 指针的在途协程仍可在宽限期内把日志完整写出，
// 不会立刻收到 os.ErrClosed，且宽限期后与 CloseLogFiles 时旧句柄会被干净关闭。
func TestOpenReloadRetiresOldFilesGracefully(t *testing.T) {
	origEcho := consoleEcho.Load()
	origGrace := logRetireGrace
	SetConsoleEcho(false)
	logRetireGrace = 80 * time.Millisecond
	t.Cleanup(func() {
		CloseLogFiles()
		logRetireGrace = origGrace
		SetConsoleEcho(origEcho)
	})

	dir1 := t.TempDir()
	dir2 := t.TempDir()

	if err := Open(dir1); err != nil {
		t.Fatalf("Open(dir1): %v", err)
	}
	// 模拟在途请求：在 reload 之前就拿到了旧的 Access logger 指针。
	inFlightAccess := Access()

	if err := Open(dir2); err != nil {
		t.Fatalf("Open(dir2): %v", err)
	}

	// reload 刚完成，在途请求继续用旧指针写入应成功落到 dir1/access.log，而非因句柄立即关闭丢失。
	inFlightAccess.Info().Msg("in-flight-after-reload")
	Access().Info().Msg("new-request-after-reload")

	// 并发压测写入 + 多次 reload，验证 -race 下无竞态。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				Access().Info().Int("j", j).Msg("concurrent-write")
			}
		}()
	}
	for i := 0; i < 4; i++ {
		if err := Open(dir2); err != nil {
			t.Fatalf("Open(dir2) reload %d: %v", i, err)
		}
	}
	wg.Wait()

	CloseLogFiles()

	raw1, err := os.ReadFile(filepath.Join(dir1, AccessLogName))
	if err != nil {
		t.Fatalf("read dir1 access.log: %v", err)
	}
	if !strings.Contains(string(raw1), "in-flight-after-reload") {
		t.Fatalf("expected in-flight log in old file, got: %s", raw1)
	}

	raw2, err := os.ReadFile(filepath.Join(dir2, AccessLogName))
	if err != nil {
		t.Fatalf("read dir2 access.log: %v", err)
	}
	if !strings.Contains(string(raw2), "new-request-after-reload") {
		t.Fatalf("expected new log in new file, got: %s", raw2)
	}

	retiredMu.Lock()
	remaining := len(retiredBatches)
	retiredMu.Unlock()
	if remaining != 0 {
		t.Fatalf("CloseLogFiles should flush all retired batches, remaining=%d", remaining)
	}
}
