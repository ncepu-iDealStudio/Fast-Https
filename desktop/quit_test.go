package main

import (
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

// 勾选停止服务但找不到主程序时必须返回错误（而不是静默退出），
// 弹窗据此把失败原因留在界面上，用户可取消勾选后重试。
func TestQuitAppReportsStopFailure(t *testing.T) {
	s := &DesktopService{baseDir: t.TempDir()}
	err := s.QuitApp(true)
	if err == nil {
		t.Fatal("停止服务失败时应返回错误")
	}
	if !strings.Contains(err.Error(), "停止服务失败") {
		t.Fatalf("错误文案应说明停止失败，得到：%v", err)
	}
}
