package request

import (
	"runtime"
	"strings"
)

// windowsReservedPath 判断路径中是否含 Windows 设备保留名或以点/空格结尾的段。
// Windows 文件系统会把 "CON"、"nul.txt"、"file." 静默归一成别的文件，
// 静态层若按字面路径查表，就可能绕过"文件不存在"的判定；因此在规范化阶段
// 直接拒绝。其他平台这些名字是合法文件名，保持放行。
func windowsReservedPath(path string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "" || seg == "." || seg == ".." {
			// "." / ".." 是路径语义，交给 collapseDotSegments 与静态层处理，
			// 不能按"尾随点"规则拒绝。
			continue
		}
		// 尾随点或空格会被 Win32 去掉，导致路径与实际落盘文件不一致。
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return true
		}
		base := seg
		if i := strings.IndexByte(base, '.'); i >= 0 {
			base = base[:i]
		}
		upper := strings.ToUpper(base)
		switch upper {
		case "CON", "PRN", "AUX", "NUL":
			return true
		}
		// COM1-COM9 / LPT1-LPT9 是设备名；COM10 起是普通文件名。
		if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
			if c := upper[3]; c >= '1' && c <= '9' {
				return true
			}
		}
	}
	return false
}
