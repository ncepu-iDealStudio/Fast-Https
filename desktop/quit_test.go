package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 退出默认不停服务：目录里没有主程序也不该报错——不传 stopServices 时
// QuitApp 不应碰 CLI，站点保持可访问。
func TestQuitAppKeepsServicesByDefault(t *testing.T) {
	s := &DesktopService{baseDir: t.TempDir()}
	if err := s.QuitApp(false); err != nil {
		t.Fatalf("不勾选停止服务时不应报错，得到：%v", err)
	}
}

// 勾选停止服务但无法核实实例归属时必须返回错误（而不是静默退出），
// 弹窗据此把失败原因留在界面上，用户可取消勾选后重试。
func TestQuitAppReportsStopFailure(t *testing.T) {
	dir := t.TempDir()
	// 伪造一份指向当前进程、但目录里没有主程序的 PID 文件：Desktop=0 让
	// readPID 不去做过期 PID 的复用过滤，于是 stopInstance 会走
	// processStamp 核对映像路径，发现不是本目录的 fast-https 而报错，
	// QuitApp 必须把这次失败透出。
	pid := fmt.Sprintf(`{"PID":%d,"Desktop":0}`, os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, "fast-https.pid"), []byte(pid), 0o644); err != nil {
		t.Fatalf("写入 PID 文件失败：%v", err)
	}
	s := &DesktopService{baseDir: dir}
	err := s.QuitApp(true)
	if err == nil {
		t.Fatal("停止服务失败时应返回错误")
	}
	if !strings.Contains(err.Error(), "停止服务失败") {
		t.Fatalf("错误文案应说明停止失败，得到：%v", err)
	}
}
