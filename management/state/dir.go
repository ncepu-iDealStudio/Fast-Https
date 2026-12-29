// Package state 是管理核心的落盘底座：状态目录、跨进程锁、原子写 JSON。
//
// 不执行 Shell，不用 flock：锁文件用 O_EXCL 创建，持有者死亡后可接管。
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	lockName           = "lock"
	snapshotsName      = "snapshots"
	legacyVersionsName = "config-versions"
	legacyRecycleName  = "recycle"
	operationsName     = "operations"
	requestsName       = "requests.json"
	lockRetryTimes     = 5
)

// ErrLocked 表示状态目录已被别的活着的进程持有。
var ErrLocked = errors.New("state directory is locked")

// Dir 指向一个状态目录。Alive 可替换，便于测试注入「进程已死」。
type Dir struct {
	Root  string
	Now   func() time.Time
	Alive func(pid int, startKey string) bool
	PID   int
}

type lockRecord struct {
	PID      int    `json:"pid"`
	StartKey string `json:"start_key"`
	At       string `json:"acquired_at"`
}

// Release 解开本进程持有的锁。
type Release func()

func (d Dir) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d Dir) alive(pid int, startKey string) bool {
	if d.Alive != nil {
		return d.Alive(pid, startKey)
	}
	return DefaultAlive(pid, startKey)
}

func (d Dir) pid() int {
	if d.PID != 0 {
		return d.PID
	}
	return os.Getpid()
}

// DefaultAlive 报告 pid 是否仍是当初那一个进程。
func DefaultAlive(pid int, startKey string) bool {
	if !processRunning(pid) {
		return false
	}
	if startKey == "" {
		return true
	}
	cur := processStartKey(pid)
	if cur == "" {
		return true
	}
	return cur == startKey
}

// StartKey 是进程启动标识，用来识别 PID 复用。拿不到时为空。
func StartKey(pid int) string { return processStartKey(pid) }

func (d Dir) CurrentPID() int                  { return d.pid() }
func (d Dir) CurrentTime() time.Time           { return d.now() }
func (d Dir) IsAlive(pid int, key string) bool { return d.alive(pid, key) }

func (d Dir) LockPath() string      { return filepath.Join(d.Root, lockName) }
func (d Dir) SnapshotsDir() string  { return filepath.Join(d.Root, snapshotsName) }
func (d Dir) OperationsDir() string { return filepath.Join(d.Root, operationsName) }
func (d Dir) RequestsPath() string  { return filepath.Join(d.Root, requestsName) }

// Ensure 建好状态目录及其子目录，权限 0700（Windows 尽力而为）。
func (d Dir) Ensure() error {
	for _, p := range []string{d.Root, d.SnapshotsDir(), d.OperationsDir()} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return err
		}
		_ = os.Chmod(p, 0o700)
	}
	d.migrateLegacy()
	return nil
}

// migrateLegacy 把旧 state 布局并到新布局：
//   - config-versions/v* 逐个移到 snapshots/（目标已存在则跳过）；
//   - recycle 只是切换时的临时垃圾，直接删掉。
//
// 尽力而为：失败不阻塞命令，下次 Ensure 会重试。
func (d Dir) migrateLegacy() {
	legacy := filepath.Join(d.Root, legacyVersionsName)
	if entries, err := os.ReadDir(legacy); err == nil {
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") {
				continue
			}
			dst := filepath.Join(d.SnapshotsDir(), e.Name())
			if _, err := os.Stat(dst); err == nil {
				continue
			}
			_ = os.Rename(filepath.Join(legacy, e.Name()), dst)
		}
		_ = os.Remove(legacy)
	}
	_ = os.RemoveAll(filepath.Join(d.Root, legacyRecycleName))
}

// Lock 以 O_EXCL 占用锁文件。持有者已死则接管。
func (d Dir) Lock() (Release, error) {
	if err := d.Ensure(); err != nil {
		return nil, err
	}
	rec := lockRecord{
		PID:      d.pid(),
		StartKey: processStartKey(d.pid()),
		At:       d.now().UTC().Format(time.RFC3339Nano),
	}
	body, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	path := d.LockPath()
	for i := 0; i < lockRetryTimes; i++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.Write(body)
			cerr := f.Close()
			if werr != nil {
				_ = os.Remove(path)
				return nil, werr
			}
			if cerr != nil {
				_ = os.Remove(path)
				return nil, cerr
			}
			return d.releaseFn(rec.PID), nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		infoBefore, statErr := os.Stat(path)
		var held lockRecord
		if rerr := readJSON(path, &held); rerr != nil {
			// 刚被另一个进程 O_CREAT|O_EXCL 创建、尚未写完 JSON 时稍等重试，
			// 不要直接删除对方刚建好的锁文件。
			if statErr == nil && time.Since(infoBefore.ModTime()) < 200*time.Millisecond {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			_ = os.Remove(path)
			continue
		}
		if held.PID == rec.PID && d.alive(held.PID, held.StartKey) {
			// 本进程已持有：嵌套获取返回空释放，避免 Snapshot/Begin 在事务持锁时死锁。
			return func() {}, nil
		}
		if d.alive(held.PID, held.StartKey) {
			return nil, fmt.Errorf("%w by pid %d", ErrLocked, held.PID)
		}
		// 复检锁文件身份未变化后再回收死锁，避免多进程竞争回收时误删另一进程刚建好的活锁。
		if infoNow, err := os.Stat(path); err == nil && statErr == nil && os.SameFile(infoBefore, infoNow) {
			_ = os.Remove(path)
		}
	}
	return nil, fmt.Errorf("%w: could not acquire", ErrLocked)
}

func (d Dir) releaseFn(pid int) Release {
	return func() {
		path := d.LockPath()
		var held lockRecord
		if err := readJSON(path, &held); err != nil {
			return
		}
		if held.PID != pid {
			return
		}
		_ = os.Remove(path)
	}
}
