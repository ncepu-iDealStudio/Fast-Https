package request

import (
	"runtime"
	"testing"
)

// R-02：Windows 下以点/空格结尾的段、以及设备保留名必须显式拒绝，
// 否则 "CON"、"file." 会被文件系统悄悄归一成别的文件。
// 其他平台这些名字是合法文件名，必须保持放行。
func TestNormalizePathWindowsReservedNames(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("仅在 Windows 上启用 Windows 路径语义")
	}
	rejected := []string{
		"/nul",
		"/CON",
		"/aux.txt",
		"/com1",
		"/lpt9.log",
		"/dir/con.txt",
		"/file.",
		"/file ",
	}
	for _, path := range rejected {
		if _, ok := NormalizePath(path); ok {
			t.Fatalf("%s 应被拒绝", path)
		}
	}

	allowed := []string{
		"/console.txt",
		"/null",
		"/com10",
		"/normal-file.html",
		"/a/./b",
		"/a/../b",
	}
	for _, path := range allowed {
		if _, ok := NormalizePath(path); !ok {
			t.Fatalf("%s 不应被拒绝", path)
		}
	}
}
