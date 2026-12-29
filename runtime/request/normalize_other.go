//go:build !windows

package request

// windowsReservedPath 仅在 Windows 生效；非 Windows 平台不存在设备保留名静默截断问题。
func windowsReservedPath(string) bool { return false }
