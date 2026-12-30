// Package files 提供文件写入的基础设施。
//
// 配置文件、证书这类"读者随时可能重新加载"的文件必须原子替换：先写同目录的
// 临时文件再 rename，读者要么看到旧内容，要么看到完整的新内容，不会读到
// 写了一半的字节。rename 在同一个目录内是原子的。
package files

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// WriteAtomic 原子写入 path：先写同目录唯一临时文件、Sync 落盘并设权，再 rename 到目标。
// 父目录不存在时自动创建；失败会清掉临时文件，不留残骸。
func WriteAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	} else {
		dir = "."
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if perm != 0 {
		if err := os.Chmod(tmp, perm); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	var renameErr error
	attempts := 1
	if runtime.GOOS == "windows" {
		// Windows 上并发只读打开可能触发短暂共享锁冲突，做极短退避重试。
		attempts = 4
	}
	for i := 0; i < attempts; i++ {
		renameErr = os.Rename(tmp, path)
		if renameErr == nil {
			syncDir(dir)
			return nil
		}
		if i+1 < attempts {
			time.Sleep(time.Duration(i+1) * 10 * time.Millisecond)
		}
	}
	_ = os.Remove(tmp)
	return fmt.Errorf("rename %s: %w", tmp, renameErr)
}

// syncDir 在 Unix 上对父目录做 best-effort fsync，确保 rename 后的目录项在断电时已持久化。
// 部分虚拟文件系统（如 tmpfs）不支持目录 fsync，忽略其返回值。
func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	df, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = df.Sync()
	_ = df.Close()
}
