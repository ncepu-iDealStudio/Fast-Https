package view

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// StopServer 依赖主程序 CLI；找不到可执行文件时必须把原因带出去，
// 不能假装「已停止」。
func TestStopServerReportsMissingBinary(t *testing.T) {
	dir := writeSiteWorkspace(t)
	if _, err := StopServer(dir); err == nil {
		t.Fatal("主程序缺失时 StopServer 应返回错误")
	}
}

func TestStopRefusesUnownedServer(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fast-https.pid"), []byte(fmt.Sprintf(`{"pid":%d}`, os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := StopServerWithMonitor(dir); err == nil {
		t.Fatal("unowned process accepted")
	}
}

func TestStopWithStalePID(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fast-https.pid"), []byte(`{"pid":2147483647,"desktop":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := StopServerWithMonitor(dir); err != nil {
		t.Fatal(err)
	}
}
func TestStopAndEnableShareSessionLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := sessionLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := StopServerWithMonitor(dir); err == nil {
		t.Fatal("stop raced with management")
	}
	if _, err := ManageAgent(dir, "enable", 2, false, ""); err == nil || err.Error() != "busy" {
		t.Fatal(err)
	}
}
