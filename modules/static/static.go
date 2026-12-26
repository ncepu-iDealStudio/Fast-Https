// Package static 提供本地文件、目录索引与 gzip 压缩的静态资源服务。
package static

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/modules/compress"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/listener"
	"fast-https/runtime/response"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Register installs the static file handler for location type local.
func Register() {
	core.RegisterHandler(config.LOCAL, HandelSlash, StaticEvent, nil)
}

// don't forget closing file.
func fileFdSize(pathName string) (file *os.File, size int64, modtime time.Time) {
	var err error
	file, err = os.Open(pathName)
	if err != nil {
		logging.PrintWarn("no such file")
		return nil, -1, time.Time{}
	}

	var info fs.FileInfo
	info, err = file.Stat()
	if err != nil {
		file.Close()
		return nil, -1, time.Time{}
	}
	size = info.Size()
	if info.IsDir() { // pathName is a dir
		file.Close()
		return nil, -1, time.Time{}
	}
	return file, size, info.ModTime()
}

func writeHeader(rr *core.RRcircle, firstLineCode int, reason string) {
	rr.Res.SetFirstLine(firstLineCode, reason)
	rr.Res.SetHeader("Server", "Fast-Https")
	rr.Res.SetHeader("Date", response.CachedDate())
}

// logReject 写一条统一字段的拒绝日志（R-10）。只记客户端 IP 与规则名，
// 不记原始请求路径，避免把可能含敏感参数的编码带进日志。
func logReject(ev *core.Event, reason, rule string) {
	var conn net.Conn
	if ev != nil {
		conn = ev.Conn
	}
	logging.RejectWarn(reason, rule, logging.RemoteIP(conn)).Msg("request rejected")
}

// fileReadWrite 把文件流式写给客户端。
// io.Copy 经 net.TCPConn.ReadFrom 自动走 sendfile 零拷贝（Linux），
// Windows 上回退普通拷贝。
func fileReadWrite(file *os.File, ev *core.Event) int {
	if _, err := io.Copy(ev.Conn, file); err != nil {
		file.Close()
		return -10
	}
	file.Close()
	return 0
}

// dofind 在 path 上查找可直接返回的文件：路径本身、索引数组、try.Next。
// 每个真正要打开的候选都过一遍 symlink_policy：索引文件和 try.Next 是
// 请求路径的延伸，只在入口检查 realPath 会漏掉它们的符号链接。
// symlinkHit 表示本次查找有候选被 reject 策略拦下，调用方据此记拒绝日志。
func dofind(path string, try *listener.Try, staticRoot, policy string) (found bool, file *os.File, file_size int64, modtime time.Time, symlinkHit bool) {
	if symlinkBlocked(policy, staticRoot, path) {
		return false, nil, -1, time.Time{}, true
	}
	file, file_size, modtime = fileFdSize(path)

	if file == nil { // Not Found
		for _, item := range try.Files { // Find files in default Index array
			// Join 而不是裸拼接：realPath 经 Clean 后目录请求不再带
			// 结尾的 "/"，靠请求路径的结尾斜杠拼索引文件会拼出
			// "rootindex.html" 这样的路径
			p := filepath.Join(path, item)
			cleanP, inRoot := staticPathInRoot(staticRoot, p)
			if !inRoot {
				continue
			}
			if symlinkBlocked(policy, staticRoot, cleanP) {
				symlinkHit = true
				continue
			}
			file, file_size, modtime = fileFdSize(cleanP)
			if file != nil {
				found = true
				break
			}
		}
	} else {
		found = true
	}

	if !found && try.Next != "" {
		next := staticRoot + "/" + try.Next
		if cleanNext, inRoot := staticPathInRoot(staticRoot, next); inRoot {
			if symlinkBlocked(policy, staticRoot, cleanNext) {
				symlinkHit = true
			} else {
				file, file_size, modtime = fileFdSize(cleanNext)
				if file != nil {
					found = true
				}
			}
		}
	}

	return found, file, file_size, modtime, symlinkHit
}

func getResBytes(log *dynlog.DynLogger, lisdata *listener.ListenCfg,
	path string, connection string, ev *core.Event) int {

	rr := ev.RR
	// Handle request like this :
	// Simple-Line-Icons4c82.ttf?-i3a2kk
	path_type := strings.Split(path, "?")

	realPath := path_type[0]
	// 隐藏路径（.git/config、.env、.htaccess 等）按未找到处理。
	// 判定用请求路径而不是拼好的文件路径：站点根本身可能落在 .local 这类
	// 带点目录下，拿文件路径判会把整个站点误杀。
	if hiddenPathSegment(rr.Req.Path) {
<<<<<<< HEAD
		rejectStatic(ev, log, "hidden_path", "static.hidden_path_segment")
=======
		logReject(ev, "hidden_path", "hidden_path_segment")
		log.Status(404)
		log.Size(50)
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
		return -1
	}
	// /../ 之类的逃逸路径按未找到处理，不读任何文件
	cleanPath, inRoot := staticPathInRoot(lisdata.StaticRoot, realPath)
	if !inRoot {
<<<<<<< HEAD
		rejectStatic(ev, log, "path_traversal", "static.root")
		return -1
	}
	// R-01：reject 策略下，请求路径解析后（含符号链接）仍须落在站点根内，
	// 且末段本身不能是符号链接。
	if lisdata.SymlinkPolicy == config.SymlinkPolicyReject &&
		symlinkRejected(lisdata.StaticRoot, realPath) {
		rejectStatic(ev, log, "symlink_rejected", "location.symlink_policy")
=======
		reason, rule := "path_traversal", "static_root"
		// Windows 上保留设备名、尾点/尾空格规范化后的空段不是“逃逸”，
		// 用更准确的枚举，避免把 /CON 误报成路径穿越。
		if r := windowsPathRejectRule(filepath.Clean(realPath)); r != "" {
			reason, rule = "invalid_path", r
		}
		logReject(ev, reason, rule)
		log.Status(404)
		log.Size(50)
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
		return -1
	}
	realPath = cleanPath
	// var file_data = cache.Get_data_from_cache(realPath)
	// var file_data = []byte("cache.Get_data_from_cache(realPath)")

	var file *os.File   // file fd
	var file_size int64 // file size
	var modtime time.Time
	var found bool
	symlinkHit := false

	for _, try := range lisdata.Trys {
		if mathed := try.UriRe.Match([]byte(rr.Req.Path)); !mathed && try.Next == "" {
			continue
		}
		var blocked bool
		found, file, file_size, modtime, blocked = dofind(realPath, &try, lisdata.StaticRoot, lisdata.SymlinkPolicy)
		symlinkHit = symlinkHit || blocked
		if found || try.Next != "" {
			break
		}
	}

	if lisdata.Trys == nil {
		var blocked bool
		found, file, file_size, modtime, blocked = dofind(realPath, &listener.Try{Files: lisdata.StaticIndex},
			lisdata.StaticRoot, lisdata.SymlinkPolicy)
		symlinkHit = symlinkHit || blocked
	}

	if !found {
		if symlinkHit {
			logReject(ev, "symlink_rejected", "symlink_policy")
		}
		log.Status(404)
		log.Size(50)
		return -1
	}

	name := file.Name()
	lastModified := modtime.UTC().Format(http.TimeFormat)

	// 304/416 无正文：h2 交给协议层统一写出，h1 直接写头返回
	writeNoBody := func(code int, reason string) int {
		if rr.Req != nil && rr.Req.H2 {
			log.Status(code)
			log.Size(0)
			return 1
		}
		response.ApplySecurityHeaders(ev.RR.Res)
		ev.SetWriteTimeout()
		if _, err := ev.Conn.Write(ev.RR.Res.GenerateHeaderBytes()); err != nil {
			return -10
		}
		log.Status(code)
		log.Size(0)
		return 1
	}

	// 条件请求：If-Modified-Since 不早于文件修改时间 → 304
	if ims := rr.Req.HeaderFold("If-Modified-Since"); ims != "" {
		if t, err := http.ParseTime(ims); err == nil && !modtime.Truncate(time.Second).After(t) {
			file.Close()
			writeHeader(&rr, 304, "Not Modified")
			rr.Res.SetHeader("Last-Modified", lastModified)
			rr.Res.SetHeader("Connection", connection)
			return writeNoBody(304, "Not Modified")
		}
	}

	// Range 只对 GET 生效；存在 Range 时跳过压缩协商（单段范围）。
	rngStart, rngEnd := int64(-1), int64(-1)
	if rr.Req != nil && rr.Req.Method == "GET" {
		if spec := rr.Req.HeaderFold("Range"); spec != "" {
			s, e, st := parseRange(spec, file_size)
			if st < 0 {
				// 416：范围无法满足
				file.Close()
				writeHeader(&rr, 416, "Range Not Satisfiable")
				rr.Res.SetHeader("Content-Range", "bytes */"+strconv.FormatInt(file_size, 10))
				rr.Res.SetHeader("Content-Length", "0")
				rr.Res.SetHeader("Connection", connection)
				return writeNoBody(416, "Range Not Satisfiable")
			}
			if st > 0 {
				rngStart, rngEnd = s, e
			}
		}
	}

	contentType := getContentType(name)

	var payload []byte
	encoding := ""
	stream := true
	// 压缩条件：无 Range（压缩后 Range 语义失效）、文件达到 min_length
	// 阈值、Content-Type 不在已压缩类型清单里。三条任一不满足就流式
	// 原样返回，避免为几字节的响应付出压缩成本或把已压缩内容再压一遍。
	// 跳过原因写 debug 级拒绝日志：不改响应，但在排障时能定位是哪条配置。
	if rngStart == -1 {
<<<<<<< HEAD
		encoding = encodingWanted(lisdata.Zip, acceptEncoding(ev))
		if encoding != "" && !compressible(lisdata, name, file_size) {
			encoding = ""
		}
		if encoding != "" {
			raw, err := io.ReadAll(file)
			file.Close()
			file = nil
			if err != nil {
				return -10
=======
		if rule := compressibleReason(lisdata, contentType, file_size); rule != "" {
			if lisdata.Zip != config.ZIP_NONE {
				logger := logging.RejectDebug("compression_skipped", rule, logging.RemoteIP(ev.Conn))
				logger.Msg("static response compression skipped by config")
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
			}
		} else {
			encoding = compress.Wanted(lisdata.Zip, acceptEncoding(ev))
			if encoding != "" {
				// 按块从文件流式压缩，避免把原文整体读进内存；输出缓冲
				// 是为了先拿到压缩体长度写 Content-Length。
				compressed, err := compress.CompressReader(file, encoding)
				file.Close()
				file = nil
				if err != nil {
					return -10
				}
				payload = compressed
				stream = false
			} else {
				// 配置允许压缩、文件也满足条件，只剩客户端没要（或只要了
				// 未启用的编码）。与配置跳过区分开，便于排查“为什么没压缩”。
				logging.RejectDebug("compression_skipped", "accept_encoding", logging.RemoteIP(ev.Conn)).
					Msg("static response compression skipped: client accepts no configured encoding")
			}
		}
	}
	// 压缩后 Content-Length 必须是压缩后的字节数：写成原始文件大小会让
	// 客户端按错误的长度截断或一直等后续字节。
	payloadLen := file_size
	if rngStart >= 0 {
		payloadLen = rngEnd - rngStart + 1
	} else if !stream {
		payloadLen = int64(len(payload))
	}
	if !stream {
		// 压缩后正文长度变了，Content-Length 必须改用压缩体长度，
		// 否则客户端会按原文件大小读取，把后续响应或连接关闭当正文。
		payloadLen = int64(len(payload))
	}

	if rngStart >= 0 {
		writeHeader(&rr, 206, "Partial Content")
		rr.Res.SetHeader("Content-Range", "bytes "+
			strconv.FormatInt(rngStart, 10)+"-"+strconv.FormatInt(rngEnd, 10)+"/"+
			strconv.FormatInt(file_size, 10))
	} else {
		writeHeader(&rr, 200, "OK")
	}
	rr.Res.SetHeader("Content-Type", contentType)
	rr.Res.SetHeader("Content-Length", strconv.Itoa(int(payloadLen)))
	rr.Res.SetHeader("Last-Modified", lastModified)
	if !stream {
		rr.Res.SetHeader("Content-Encoding", encoding)
	}
	if lisdata.Zip != config.ZIP_NONE {
		// 响应随 Accept-Encoding 变化，告知下游缓存不要把压缩结果
		// 串给不支持该编码的客户端
		rr.Res.SetHeader("Vary", "Accept-Encoding")
	}
	rr.Res.SetHeader("Connection", connection)

	// HTTP/2 由协议层负责分帧与流控，不能直接写底层连接，
	// 把响应体交给 Res，由 EventWrite 统一写出。
	if rr.Req != nil && rr.Req.H2 {
		var body []byte
		switch {
		case rngStart >= 0:
			if _, err := file.Seek(rngStart, io.SeekStart); err != nil {
				file.Close()
				return -10
			}
			var err error
			body, err = io.ReadAll(io.LimitReader(file, rngEnd-rngStart+1))
			file.Close()
			if err != nil {
				return -10
			}
		case !stream:
			body = payload
		default:
			var err error
			body, err = io.ReadAll(file)
			file.Close()
			if err != nil {
				return -10
			}
		}
		rr.Res.Body = body
		if rngStart >= 0 {
			log.Status(206)
		} else {
			log.Status(200)
		}
		log.Size(len(body))
		return 1
	}

	// 静态文件直接写连接，绕过了 core.WriteResponse，这里补一次安全响应头。
	response.ApplySecurityHeaders(ev.RR.Res)
	ev.SetWriteTimeout()
	if _, err := ev.Conn.Write(ev.RR.Res.GenerateHeaderBytes()); err != nil {
		if file != nil {
			file.Close()
		}
		return -10
	}

	if ev.RR.Req == nil || ev.RR.Req.Method != "HEAD" {
		switch {
		case rngStart >= 0:
			if _, err := file.Seek(rngStart, io.SeekStart); err != nil {
				file.Close()
				return -10
			}
			if _, err := io.CopyN(ev.Conn, file, rngEnd-rngStart+1); err != nil {
				file.Close()
				return -10
			}
			file.Close()
		case !stream:
			if _, err := ev.Conn.Write(payload); err != nil {
				return -10
			}
		default:
			if fileReadWrite(file, ev) != 0 {
				return -10
			}
		}
	} else if file != nil {
		file.Close()
	}

	// log
	if rngStart >= 0 {
		log.Status(206)
	} else {
		log.Status(200)
	}
	log.Size(int(payloadLen))

	return 1 // find source
}

// parseRange 解析单段 "bytes=" 范围请求。
// 返回 (start, end, status)：status 1 = 有效范围；0 = 无可应用的
// 范围（多段范围或单位不是 bytes，按 200 全量返回）；-1 = 畸形或
// 越界范围，应回 416。
func parseRange(spec string, size int64) (int64, int64, int) {
	const prefix = "bytes="
	if !strings.HasPrefix(spec, prefix) {
		return 0, 0, 0
	}
	spec = spec[len(prefix):]
	if strings.Contains(spec, ",") { // 多段范围：忽略，全量返回
		return 0, 0, 0
	}
	dash := strings.Index(spec, "-")
	if dash < 0 {
		return 0, 0, -1
	}
	startStr, endStr := spec[:dash], spec[dash+1:]

	if startStr == "" { // 后缀范围：-N 取最后 N 字节
		n, err := strconv.ParseInt(endStr, 10, 64)
		if err != nil || n <= 0 || size <= 0 {
			return 0, 0, -1
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, 1
	}

	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, -1
	}
	end := size - 1
	if endStr != "" {
		end, err = strconv.ParseInt(endStr, 10, 64)
		if err != nil || end < start {
			return 0, 0, -1
		}
		if end >= size {
			end = size - 1
		}
	}
	return start, end, 1
}

// directoryRedirect 判断请求指向一个真实存在的目录却没有结尾斜杠，
// 返回应当 301 过去的地址（query 原样带上）。
func directoryRedirect(root, reqPath, filePath string) (string, bool) {
	if reqPath == "" || strings.HasSuffix(reqPath, "/") {
		return "", false
	}
	pathOnly, query, _ := strings.Cut(reqPath, "?")
	// 末段带 "." 基本是文件请求（css/js/图片/html），跳过这次 Stat，
	// 不给每个静态资源都多叠一次系统调用。
	if last := pathOnly[strings.LastIndex(pathOnly, "/")+1:]; last == "" || strings.Contains(last, ".") {
		return "", false
	}
	fsPath, _, _ := strings.Cut(filePath, "?")

	fsPath, inRoot := staticPathInRoot(root, fsPath)
	if !inRoot {
		return "", false
	}
	info, err := os.Stat(fsPath)
	if err != nil || !info.IsDir() {
		return "", false
	}

	target := pathOnly + "/"
	if query != "" {
		target += "?" + query
	}
	return target, true
}

// wellKnownPrefix 是 ACME http-01 约定的公开目录（RFC 8555 §8.3）。
// 站点根下自托管的挑战文件就在它下面，不能跟着隐藏文件一起拦掉。
const wellKnownPrefix = "/.well-known/"

// hiddenPathSegment 报告请求路径里是否存在以 "." 开头的路径段。
//
// .git、.env、.htaccess 这类文件是部署残留或凭据，nginx 用户要靠
// `location ~ /\.` 自己拦，漏配就是源码与密钥被直接下载。这里默认不提供，
// 只放行 /.well-known/ 一层；".." 交给 staticPathInRoot 的逃逸检查处理。
func hiddenPathSegment(target string) bool {
	path, _, _ := strings.Cut(target, "?")
	if rest, ok := strings.CutPrefix(path, wellKnownPrefix); ok {
		path = "/" + rest
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			continue
		}
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// windowsPathRejectRule 返回 Windows 路径被拒绝时命中的规则；不需要
// 特殊处理时返回空串。只影响日志的 rule 字段，不改变拒绝行为。
func windowsPathRejectRule(full string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	for _, part := range strings.Split(full, string(filepath.Separator)) {
		if part == "" || part == "." || part == ".." {
			continue
		}
		trimmed := strings.TrimRight(part, ". ")
		if trimmed == "" {
			return "windows_path_normalization"
		}
		if reservedDeviceName(trimmed) {
			return "windows_reserved_name"
		}
	}
	return ""
}

// staticPathInRoot 清洗拼接后的文件路径并校验没有逃出站点根目录。
// StaticRoot 在配置加载时已解析为绝对路径；rooted 是 StaticRoot 与
// URL 路径直接拼接的结果。本服务不做 URL 解码，%2e%2e 不会被还原
// 成 ..。返回清洗后的路径；ok=false 表示逃逸，调用方按 404 处理。
//
// Windows 上额外处理文件系统语义：尾点/尾空格按实际打开时的行为裁剪，
// 保留设备名（CON、NUL、COM1…）直接拒绝——它们会把请求重定向到设备，
// 与站点目录无关。
func staticPathInRoot(root, rooted string) (string, bool) {
	rootAbs := filepath.Clean(root)
	full := filepath.Clean(rooted)
	if runtime.GOOS == "windows" {
		normalized, ok := normalizeWindowsPath(full)
		if !ok {
			return "", false
		}
		// 裁剪尾点后可能出现新的 ..（如 ".. "），必须再 Clean 一次
		// 才能做前缀校验。
		full = filepath.Clean(normalized)
	}
	if full != rootAbs && !strings.HasPrefix(full, rootAbs+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

<<<<<<< HEAD
// rejectStatic 按 404 处理并写一条结构化拒绝日志（R-10）。
func rejectStatic(ev *core.Event, log *dynlog.DynLogger, reason, rule string) {
	ip := ""
	if ev != nil && ev.Conn != nil {
		ip = ev.Conn.RemoteAddr().String()
	}
	logging.Safe().Warn().
		Str("reject_reason", reason).
		Str("reason", reason).
		Str("rule", rule).
		Str("remote_ip", ip).
		Msg("static request rejected")
	log.Status(404)
	log.Size(50)
}

// symlinkRejected 报告 path 是否应当按符号链接策略拒绝：
// 末段本身是符号链接，或解析后逃出了站点根。
func symlinkRejected(root, path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		// 路径不存在：交给后续 open 走 404，不需要在这里判
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		// 解析不出来的现有路径一律按拒绝处理：无法证明它在根内
		return true
	}
	rootResolved, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return true
	}
	rel, err := filepath.Rel(rootResolved, resolved)
	if err != nil {
		return true
	}
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// compressible 判断该文件是否值得压缩：小于 min_length 的文件、
// 以及扩展名命中跳过列表的已压缩格式都跳过。
func compressible(cfg *listener.ListenCfg, name string, size int64) bool {
	if cfg == nil {
		return true
	}
	if cfg.CompressMin > 0 && size < int64(cfg.CompressMin) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return true
	}
	for _, skip := range cfg.CompressSkip {
		s := strings.ToLower(strings.TrimSpace(skip))
		if s == "" {
			continue
		}
		if !strings.HasPrefix(s, ".") {
			s = "." + s
		}
		if ext == s {
			return false
		}
	}
	return true
=======
// normalizeWindowsPath 按 Windows 打开文件时的语义逐段裁剪尾点与尾空格，
// 并拒绝保留设备名。ok=false 表示该路径命中保留设备名或裁剪后为空。
func normalizeWindowsPath(full string) (string, bool) {
	parts := strings.Split(full, string(filepath.Separator))
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			continue
		}
		trimmed := strings.TrimRight(part, ". ")
		if trimmed == "" {
			return "", false
		}
		if reservedDeviceName(trimmed) {
			return "", false
		}
		parts[i] = trimmed
	}
	return strings.Join(parts, string(filepath.Separator)), true
}

// reservedDeviceName 报告该路径段是否命中 Windows 保留设备名。
// Windows 只看第一个点之前的部分，因此 CON.txt 同样保留。
func reservedDeviceName(segment string) bool {
	name := segment
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	name = strings.ToUpper(name)
	switch name {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(name) == 4 && name[3] >= '1' && name[3] <= '9' &&
		(strings.HasPrefix(name, "COM") || strings.HasPrefix(name, "LPT")) {
		return true
	}
	return false
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
}

// get this endpoint's content type
// user can define mime in config/mime.json
func getContentType(path string) string {
	ext, ok := contentTypeExt(path)
	if !ok {
		return defaultContentType()
	}
	if contentType := mimeType(ext); contentType != "" {
		return contentType
	}
	return defaultContentType()
}

// contentTypeExt 取路径最后一段扩展名，并剥掉 ?query。
// 返回 ok=false 表示没有扩展名（无点、以点结尾或点后为空）。
func contentTypeExt(path string) (string, bool) {
	dot := strings.LastIndexByte(path, '.')
	if dot < 0 || dot == len(path)-1 {
		return "", false
	}
	ext := path[dot+1:]
	if q := strings.IndexByte(ext, '?'); q >= 0 {
		ext = ext[:q]
	}
	return ext, ext != ""
}

// mimeType 查表：先按原样查，查不到再按小写查一次。
// 表里的键全是小写，IMG.PNG 不该因为大小写落到默认类型。
func mimeType(ext string) string {
	if contentType := config.MIME()[ext]; contentType != "" {
		return contentType
	}
	lower := strings.ToLower(ext)
	if lower == ext {
		return ""
	}
	return config.MIME()[lower]
}

// defaultContentType 返回 http.default_type：配置未加载或没写这一项时
// 用内置常量。快照在 reload 后整体替换，这里每次重新读即可。
func defaultContentType() string {
	if contentType := config.Current().DefaultType; contentType != "" {
		return contentType
	}
	return config.HTTP_DEFAULT_CONTENT_TYPE
}

/*
 *************************************
 ****** Interfaces are as follows ****
 *************************************
 */

func acceptEncoding(ev *core.Event) string {
	if ev == nil || ev.RR.Req == nil {
		return ""
	}
	return ev.RR.Req.HeaderFold("Accept-Encoding")
}

func NotFoundResponse(cfg *listener.ListenCfg) *response.Response {
	res := response.DefaultNotFound()
	if cfg != nil {
		response.UseFile(res, cfg.ErrorNotFound)
	}
	return res
}

func HandelSlash(cfg *listener.ListenCfg, ev *core.Event) bool {
	originPath, query, hasQuery := strings.Cut(ev.RR.OriginPath, "?")
	if originPath == "" && cfg.Path != "/" && len(ev.RR.PathLocation) >= 2 {
		matched := ev.RR.Req.Path[ev.RR.PathLocation[0]:ev.RR.PathLocation[1]]
		if !strings.HasSuffix(matched, "/") {
			target := matched + "/"
			if hasQuery && query != "" {
				target += "?" + query
			}
			event301(ev, target)
			return false
		}
	}
	// 应用防火墙检查已收敛到 events.EventHandler 统一执行
	return true
}

// handle static events
// if requests want to keep-alive, we use write bytes,
// if Content-Type is close, we write bytes and close this connection
func StaticEvent(cfg *listener.ListenCfg, ev *core.Event) {
	rr := ev.RR
	path := rr.OriginPath
	if cfg.Path != "/" {
		if path != "" && !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "?") {
			path = "/" + path
		}
		path = cfg.StaticRoot + path
	} else {
		path = cfg.StaticRoot + rr.Req.Path
	}

	// 目录请求缺结尾斜杠：先 301 补齐，再谈取文件。
	// nginx 的 try_files $uri/ 就是这个行为，缺了它 /about 会直接 404，
	// 页面里的相对链接也会因为基准路径不同而失效。
	if target, ok := directoryRedirect(cfg.StaticRoot, rr.Req.Path, path); ok {
		event301(ev, target)
		return
	}

	log := dynlog.DynLogger{}

	if rr.Req.IsKeepalive() {
		res := getResBytes(&log, cfg, path, rr.Req.GetConnection(), ev)
		if res == -1 {
			ev.RR.Res = NotFoundResponse(cfg)
			_ = ev.WriteResponse(nil)
		}
		if res == -10 {
			ev.Reuse = false
			if !rr.Req.H2 {
				ev.Close()
			}
		} else {
			ev.Reuse = true
		}
	} else {
		res := getResBytes(&log, cfg, path, rr.Req.GetConnection(), ev)
		if res == -1 {
			ev.RR.Res = NotFoundResponse(cfg)
			_ = ev.WriteResponse(nil)
		}
		if !rr.Req.H2 {
			ev.Close()
		}
	}

	dynlog.Log(&log, ev)
}
