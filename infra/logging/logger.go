// Package logging 是进程唯一的日志出口：控制台一路、文件四路，全部输出 JSON。
//
// 本包属于基础设施层：只依赖标准库、zerolog 与 infra 内部包，
// 不允许依赖 config 或任何业务包。
package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
)

var (
	// ConsoleLog 是进程控制台日志器，输出到标准输出。
	// 只允许在启动阶段（监听开始之前）经 SetLevel 重新赋值；
	// 服务运行期间只读。
	ConsoleLog zerolog.Logger
)

// 四路文件日志器。Open 在启动与 reload 时整体替换，
// 请求协程经 System()/Access()/Error()/Safe() 读取，
// 永远拿到完整的新旧某一个，不会读到半初始化状态。
var (
	systemLog atomic.Pointer[zerolog.Logger]
	accessLog atomic.Pointer[zerolog.Logger]
	errorLog  atomic.Pointer[zerolog.Logger]
	safeLog   atomic.Pointer[zerolog.Logger]
)

// System 返回系统日志器（记录启动、重载与运行期提示）。
func System() *zerolog.Logger { return systemLog.Load() }

// Access 返回访问日志器（逐请求，写入量最大的一路）。
func Access() *zerolog.Logger { return accessLog.Load() }

// Error 返回错误日志器。
func Error() *zerolog.Logger { return errorLog.Load() }

// Safe 返回安全日志器（限流、黑名单等安全事件）。
func Safe() *zerolog.Logger { return safeLog.Load() }

// DefaultMaxLogFileSize 与 DefaultMaxLogBackups 是四路文件日志的进程内兜底轮转上限，
// 默认值与 /etc/logrotate.d/fast-https（maxsize 100M / rotate 14）对齐：
// 即使系统 logrotate 仅按天触发、或运行在无 logrotate 的容器/归档/Windows 环境，
// 单个日志文件也不会无上限膨胀把 /var/log 写满。
const (
	DefaultMaxLogFileSize int64 = 100 << 20
	DefaultMaxLogBackups  int   = 14
)

var (
	logMu          sync.Mutex
	logFiles       []*rotatingFile
	maxLogFileSize atomic.Int64
	maxLogBackups  atomic.Int32
	// errorFile 是 error.log 的文件写入器（不含 stdout 回显）。
	// ConsoleLog 的 Warn 及以上往这里镜像；Open 之前为 nil，不缓冲。
	errorFile atomic.Pointer[rotatingFile]

	// logRetireGrace 控制 reload 切换新日志文件后延迟关闭旧句柄的宽限期，
	// 避免刚拿到旧 *zerolog.Logger 指针但尚未进入 Write 的在途请求收到 os.ErrClosed。
	// 进程停机调用 CloseLogFiles 时会立即取消所有延迟定时器并同步关闭全部句柄。
	logRetireGrace = 200 * time.Millisecond
	retiredMu      sync.Mutex
	retiredBatches = map[*retiredLogBatch]struct{}{}
)

type retiredLogBatch struct {
	timer *time.Timer
	files []*rotatingFile
	once  sync.Once
}

func (b *retiredLogBatch) closeAll() {
	b.once.Do(func() {
		for _, f := range b.files {
			_ = f.Close()
		}
	})
}

func retireLogFiles(files []*rotatingFile) {
	if len(files) == 0 {
		return
	}
	grace := logRetireGrace
	if grace <= 0 {
		for _, f := range files {
			_ = f.Close()
		}
		return
	}
	batch := &retiredLogBatch{files: files}
	retiredMu.Lock()
	retiredBatches[batch] = struct{}{}
	batch.timer = time.AfterFunc(grace, func() {
		retiredMu.Lock()
		delete(retiredBatches, batch)
		retiredMu.Unlock()
		batch.closeAll()
	})
	retiredMu.Unlock()
}

func flushRetiredLogFiles() {
	retiredMu.Lock()
	batches := make([]*retiredLogBatch, 0, len(retiredBatches))
	for b := range retiredBatches {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(retiredBatches, b)
		batches = append(batches, b)
	}
	retiredMu.Unlock()
	for _, b := range batches {
		b.closeAll()
	}
}

// SetRotationLimits 设置文件日志进程内单文件字节上限与保留备份份数；
// maxBytes <= 0 时关闭进程内按大小轮转（仅依赖外部 logrotate）。
func SetRotationLimits(maxBytes int64, maxBackups int) {
	maxLogFileSize.Store(maxBytes)
	if maxBackups < 0 {
		maxBackups = 0
	}
	maxLogBackups.Store(int32(maxBackups))
}

// consoleEcho 控制四路文件日志是否同时回显到标准输出。
// 后台子进程把标准输出指向 logs/daemon.log 时必须关掉：否则同一行写两遍，
// 访问日志还会把 daemon.log 一路撑大，等于多一份没有轮转的副本。
var consoleEcho atomic.Bool

// SetConsoleEcho 开关文件日志的标准输出回显。只允许在启动阶段、
// logging.Open 之前调用（后台子进程在 exec 后立刻设置）。
func SetConsoleEcho(on bool) { consoleEcho.Store(on) }

func init() {
	zerolog.TimeFieldFormat = TimeFormat
	ConsoleLog = consoleLogger(zerolog.InfoLevel)
	consoleEcho.Store(true)
	maxLogFileSize.Store(DefaultMaxLogFileSize)
	maxLogBackups.Store(int32(DefaultMaxLogBackups))
	// 文件日志在 Open 之前保持静默，避免零值 Logger 写入 nil writer。
	nop := zerolog.Nop()
	systemLog.Store(&nop)
	accessLog.Store(&nop)
	errorLog.Store(&nop)
	safeLog.Store(&nop)
}

// consoleOut 与 consoleLevel 记住控制台日志器当前的目标和级别，
// 这样 SetLevel 与 SetConsoleOutput 各改各的，互不覆盖。
var (
	consoleOut   io.Writer = os.Stdout
	consoleLevel           = zerolog.InfoLevel
)

// consoleLogger 构造控制台日志器。写出时经 consoleWriter：原样到控制台，
// Warn 及以上再镜像一份到 error.log（kind=error, source=console）。
func consoleLogger(level zerolog.Level) zerolog.Logger {
	return zerolog.New(consoleWriter{}).
		Level(level).
		With().
		Timestamp().
		Str(FieldKind, KindConsole).
		Logger()
}

// consoleWriter 把控制台日志写到当前 consoleOut，并按级别镜像到 error.log。
type consoleWriter struct{}

func (consoleWriter) Write(p []byte) (int, error) {
	n, err := consoleOut.Write(p)
	mirrorConsoleToError(p)
	return n, err
}

func mirrorConsoleToError(p []byte) {
	if !consoleLevelMirrored(p) {
		return
	}
	w := errorFile.Load()
	if w == nil {
		return
	}
	line := rewriteErrorMirror(p)
	if len(line) == 0 {
		return
	}
	_, _ = w.Write(line)
}

func consoleLevelMirrored(p []byte) bool {
	i := bytes.Index(p, []byte(`"level":"`))
	if i < 0 {
		return false
	}
	rest := p[i+len(`"level":"`):]
	return bytes.HasPrefix(rest, []byte(`warn"`)) ||
		bytes.HasPrefix(rest, []byte(`error"`)) ||
		bytes.HasPrefix(rest, []byte(`fatal"`)) ||
		bytes.HasPrefix(rest, []byte(`panic"`))
}

func rewriteErrorMirror(p []byte) []byte {
	var rec map[string]any
	if err := json.Unmarshal(p, &rec); err != nil {
		return nil
	}
	rec[FieldKind] = KindError
	rec[FieldSource] = SourceConsole
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return nil
	}
	return buf.Bytes()
}

// SetLevel 设置控制台输出级别。文件日志固定记录 debug 及以上，不受影响。
// 只允许在启动阶段调用，服务运行期间并发调用不受保护。
func SetLevel(level zerolog.Level) {
	consoleLevel = level
	ConsoleLog = consoleLogger(level)
}

// SetConsoleOutput 改变控制台日志的输出目标。CLI 的 --json 模式用它把日志
// 挪到标准错误，保证标准输出只有一个 JSON 文档。
// 只允许在启动阶段、logging.Open 之前调用，约束与 SetLevel 相同。
func SetConsoleOutput(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	consoleOut = w
	ConsoleLog = consoleLogger(consoleLevel)
}

// Open 打开四路日志文件，同时用于启动与 reload。
//
// 全程持 logMu：先打开新文件并原子切换日志器，再关闭旧文件，避免并发 Open 泄漏 FD 或误关新文件。
func Open(logRootPath string) error {
	logMu.Lock()
	defer logMu.Unlock()

	files, errW, err := openLogSet(logRootPath)
	if err != nil {
		ConsoleLog.Error().Err(err).Msg("log to file disabled")
		return err
	}
	oldFiles := logFiles
	logFiles = files
	errorFile.Store(errW)
	retireLogFiles(oldFiles)
	return nil
}

// CloseLogFiles 关闭四路日志文件并把日志器重置为 Nop，避免停机后写入已关闭句柄。
func CloseLogFiles() {
	logMu.Lock()
	defer logMu.Unlock()
	nop := zerolog.Nop()
	systemLog.Store(&nop)
	accessLog.Store(&nop)
	errorLog.Store(&nop)
	safeLog.Store(&nop)
	errorFile.Store(nil)
	for _, file := range logFiles {
		_ = file.Close()
	}
	logFiles = nil
	flushRetiredLogFiles()
}

// openLogSet 打开四个文件并重建四路日志器。
func openLogSet(path string) ([]*rotatingFile, *rotatingFile, error) {
	dir, err := mkdirLogDir(path)
	if err != nil {
		return nil, nil, err
	}
	names := [...]string{SystemLogName, AccessLogName, ErrorLogName, SafeLogName}
	opened := make([]*rotatingFile, 0, len(names))
	for _, name := range names {
		rf, err := openRotatingFile(filepath.Join(dir, name))
		if err != nil {
			for _, f := range opened {
				_ = f.Close()
			}
			return nil, nil, err
		}
		opened = append(opened, rf)
	}

	sys := fileLogger(opened[0], KindSystem)
	acc := fileLogger(opened[1], KindAccess)
	errFile := opened[2]
	errL := fileLogger(errFile, KindError)
	saf := fileLogger(opened[3], KindSafe)

	// 全部打开成功后再统一发布指针。
	systemLog.Store(&sys)
	accessLog.Store(&acc)
	errorLog.Store(&errL)
	safeLog.Store(&saf)
	return opened, errFile, nil
}

// fileLogger 构造一路文件日志器。默认同时回显到标准输出；
// 后台子进程关掉回显后只写文件。
func fileLogger(file io.Writer, kind string) zerolog.Logger {
	var out io.Writer = file
	if consoleEcho.Load() {
		out = io.MultiWriter(os.Stdout, file)
	}
	return zerolog.New(&syncWriter{w: out}).
		Level(zerolog.DebugLevel).
		With().
		Timestamp().
		Str(FieldKind, kind).
		Logger()
}

// mkdirLogDir 解析并创建日志目录。空路径、"." 与 "./" 使用 DefaultLogRoot。
func mkdirLogDir(logPath string) (string, error) {
	cleaned := strings.TrimSpace(logPath)
	if cleaned == "" || cleaned == "." || cleaned == "./" || cleaned == `.\` {
		cleaned = DefaultLogRoot
	}
	if err := os.MkdirAll(cleaned, 0o755); err != nil {
		return "", err
	}
	return cleaned, nil
}

// syncWriter 串行化写入，避免多个连接协程同时写同一个输出流时行交错。
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// rotatingFile 为单路日志文件提供线程安全的追加写入与按大小上限自动轮转，
// 并与外部 logrotate (copytruncate) 无缝协同。
type rotatingFile struct {
	mu     sync.Mutex
	path   string
	file   *os.File
	size   int64
	closed bool
}

func openRotatingFile(path string) (*rotatingFile, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	var size int64
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	return &rotatingFile{path: path, file: f, size: size}, nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed || r.file == nil {
		return 0, os.ErrClosed
	}
	limit := maxLogFileSize.Load()
	if limit > 0 && r.size > 0 && r.size+int64(len(p)) > limit {
		// 先复核底层 inode 的实际大小：若外部 logrotate (copytruncate) 已在外部截断该文件，
		// 则同步实际长度继续追加，不触发多余的二次轮转。
		if info, err := r.file.Stat(); err == nil && info.Size()+int64(len(p)) <= limit {
			r.size = info.Size()
		} else if err := r.rotateLocked(int(maxLogBackups.Load())); err != nil {
			return 0, err
		}
	}
	n, err := r.file.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotatingFile) rotateLocked(keep int) error {
	// 先关闭当前句柄再重命名，兼容 Windows 文件锁定语义。
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
	if keep >= 1 {
		_ = os.Remove(fmt.Sprintf("%s.%d", r.path, keep))
		for i := keep - 1; i >= 1; i-- {
			from := fmt.Sprintf("%s.%d", r.path, i)
			to := fmt.Sprintf("%s.%d", r.path, i+1)
			if _, err := os.Stat(from); err == nil {
				_ = os.Rename(from, to)
			}
		}
		_ = os.Rename(r.path, r.path+".1")
	}
	f, err := os.OpenFile(r.path, os.O_APPEND|os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	r.file = f
	r.size = 0
	return nil
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}
