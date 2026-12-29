package logging

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestRotatingFileRotatesAtSizeLimitAndCapsBackups 验证文件日志超过大小上限时自动轮转，
// 且历史备份数量严格受 maxBackups 限制，不会让 /var/log 无上限膨胀。
func TestRotatingFileRotatesAtSizeLimitAndCapsBackups(t *testing.T) {
	dir := t.TempDir()
	SetConsoleEcho(false)
	SetRotationLimits(280, 2)
	t.Cleanup(func() {
		CloseLogFiles()
		SetRotationLimits(DefaultMaxLogFileSize, DefaultMaxLogBackups)
		SetConsoleEcho(true)
	})

	if err := Open(dir); err != nil {
		t.Fatalf("Open: %v", err)
	}

	for i := range 12 {
		Access().Info().Int("seq", i).Str("pad", strings.Repeat("x", 60)).Msg("req")
	}

	accessPath := filepath.Join(dir, AccessLogName)
	for _, want := range []string{accessPath, accessPath + ".1", accessPath + ".2"} {
		info, err := os.Stat(want)
		if err != nil {
			t.Fatalf("expected %s to exist: %v", want, err)
		}
		if info.Size() == 0 || info.Size() > 280 {
			t.Errorf("%s size = %d, want in (0, 280]", filepath.Base(want), info.Size())
		}
	}
	if _, err := os.Stat(accessPath + ".3"); !os.IsNotExist(err) {
		t.Errorf("backup beyond maxBackups=2 must not exist, got err=%v", err)
	}
}

// TestRotatingFileRespectsExternalCopyTruncate 验证外部 logrotate 执行 copytruncate 截断后，
// 进程内写入器会通过 Stat 同步真实文件大小，不会误触发二次轮转。
func TestRotatingFileRespectsExternalCopyTruncate(t *testing.T) {
	dir := t.TempDir()
	SetConsoleEcho(false)
	SetRotationLimits(320, 3)
	t.Cleanup(func() {
		CloseLogFiles()
		SetRotationLimits(DefaultMaxLogFileSize, DefaultMaxLogBackups)
		SetConsoleEcho(true)
	})

	if err := Open(dir); err != nil {
		t.Fatalf("Open: %v", err)
	}

	accessPath := filepath.Join(dir, AccessLogName)
	Access().Info().Str("pad", strings.Repeat("a", 120)).Msg("first")

	// 模拟系统 /etc/logrotate.d/fast-https 的 copytruncate 截断原文件
	if err := os.Truncate(accessPath, 0); err != nil {
		t.Fatalf("Truncate: %v", err)
	}

	// 再写入一条：若不复核 Stat，累计 size 会超过 320 误触发轮转；复核后应直接写入原文件且不产生 .1
	Access().Info().Str("pad", strings.Repeat("b", 120)).Msg("after-truncate")

	if _, err := os.Stat(accessPath + ".1"); !os.IsNotExist(err) {
		t.Fatalf("unexpected rotation after external copytruncate: %v", err)
	}
	raw, err := os.ReadFile(accessPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(raw), "after-truncate") {
		t.Fatalf("expected post-truncate log in active file, got %q", string(raw))
	}
}

// TestRotatingFileConcurrentWritesSafe 验证高并发日志写入与大小轮转交织时无数据竞争或写丢崩溃。
func TestRotatingFileConcurrentWritesSafe(t *testing.T) {
	dir := t.TempDir()
	SetConsoleEcho(false)
	SetRotationLimits(512, 3)
	t.Cleanup(func() {
		CloseLogFiles()
		SetRotationLimits(DefaultMaxLogFileSize, DefaultMaxLogBackups)
		SetConsoleEcho(true)
	})

	if err := Open(dir); err != nil {
		t.Fatalf("Open: %v", err)
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 40 {
				Access().Info().Int("g", id).Int("i", i).Msg("concurrent")
			}
		}(g)
	}
	wg.Wait()

	if _, err := os.Stat(filepath.Join(dir, AccessLogName)); err != nil {
		t.Fatalf("active access.log missing: %v", err)
	}
}
