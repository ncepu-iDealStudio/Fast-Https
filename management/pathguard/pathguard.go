// Package pathguard 规范化并限制站点 --root 等路径，防止把配置/证书/状态/日志当文档根。
package pathguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrPath 表示路径不合法或越出允许范围。
var ErrPath = errors.New("invalid path")

// CheckRoot 把 --root 收成绝对路径：拒绝 ".."、必须是已存在的目录，
// 不得等于或落在 banned 目录（配置、证书、状态、日志）里。符号链接按解析后的真实路径判断。
func CheckRoot(root string, banned []string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", fmt.Errorf("%w: --root is required", ErrPath)
	}
	if containsDotDot(root) {
		return "", fmt.Errorf("%w: path must not contain '..' (use an absolute path)", ErrPath)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPath, err)
	}
	// 统一展开符号链接：banned 侧总是 EvalSymlinks，而它在 Windows 上
	// 顺带把 8.3 短名（如 JFENG2~1）展开成长名。root 侧不展开时两边
	// 字符串形式不同，sameOrInside 会漏判（「--root 指向配置目录」就是
	// 这样绕过去的）。
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPath, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not a directory", ErrPath, abs)
	}
	for _, b := range banned {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		bAbs, err := filepath.Abs(b)
		if err != nil {
			continue
		}
		bAbs = evalExisting(bAbs)
		if sameOrInside(bAbs, abs) {
			return "", fmt.Errorf("%w: document root must not be %s or a directory inside it", ErrPath, bAbs)
		}
		if sameOrInside(abs, bAbs) {
			return "", fmt.Errorf("%w: document root %s must not contain sensitive directory %s", ErrPath, abs, bAbs)
		}
	}
	return abs, nil
}

// evalExisting 尽量展开符号链接与 Windows 8.3 短路径；若路径尚不存在，
// 则沿父目录向上找到最近已存在的祖先展开后再拼回尾段。
func evalExisting(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return real
		}
	}
}

func containsDotDot(path string) bool {
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	for _, p := range strings.Split(clean, "/") {
		if p == ".." {
			return true
		}
	}
	return false
}

func sameOrInside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, "../"))
}
