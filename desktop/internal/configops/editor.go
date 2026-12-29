package configops

// 设置页是「按字段填表」，不是编辑整份 JSON：
// Go 侧维护字段清单（纯 UI 元数据），前端按分组通用渲染。
//
// 读取转交 config show（敏感值由主程序脱敏，保存只回写被改动的字段，
// 脱敏值不触碰就不会被写回）；保存搭建候选配置树后转交 config apply 的
// 配置事务——校验、差异、临时备份、切换、reload、失败自动回滚，与命令行
// 语义一致。桌面端只准备候选，不直接改线上配置文件。

import (
	"bytes"
	"encoding/json"
	"fast-https-desktop/internal/cli"
	"fast-https-desktop/internal/model"
	"fast-https-desktop/internal/view"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type ConfigField = model.ConfigField
type ConfigForm = model.ConfigForm

type fieldSpec struct {
	path, label, group, typ, help string
	options                       []string
	// browse 表示这个字段是一个路径，界面要给「浏览…」按钮：
	//   "dir"  → 选目录（include 目录、ACME 缓存目录）
	//   "file" → 选文件（pid 文件、日志根等）
	// 空表示普通值，不提供浏览。
	browse string
}

// 字段名与 config/schema.go、config/config.go、config/acme.go 保持一致，
// 包括历史拼写 http.blaklist。http.server[] 与 acme.cas 结构复杂，不进表单。
//
// group / label / help 都是给界面用的元数据。group 用稳定 id（basic、security…）
// 由前端按当前语言翻译；label / help 是中文兜底文案，前端同样按字段 path
// 取字典项，缺失时回落到这里的原文。
//
// 控件选择按字段的业务含义来，不要一律用文本框：
//   - 枚举值（off/warn/enforce 这类）用下拉，避免用户手打错
//   - 开关用勾选框
//   - 多选（挑战方式、日志字段）用勾选组
//   - 路径给浏览按钮（目录用 dir，文件用 file）
//   - 只有真正自由文本（HSTS 策略、CSP、MIME 类型）才用输入框
var configSpecs = []fieldSpec{
	{"pid", "pid 文件路径", "basic", "text", "预留字段，通常留空", nil, "file"},
	{"log_root", "日志根目录", "basic", "text", "相对路径按启动目录解析；留空用默认 ./logs", nil, "dir"},

	{"security.host_check", "Host 校验", "security", "select", "off 回落首个 server；warn 只记录；enforce 返回 421", []string{"off", "warn", "enforce"}, ""},
	{"security.headers.nosniff", "X-Content-Type-Options", "security", "bool", "写入 nosniff 响应头", nil, ""},
	{"security.headers.hsts", "HSTS", "security", "text", "留空关闭；例 max-age=31536000; includeSubDomains。误开会让 HTTP 站点被浏览器锁死", nil, ""},
	{"security.headers.x_frame_options", "X-Frame-Options", "security", "select", "留空关闭", []string{"", "DENY", "SAMEORIGIN"}, ""},
	{"security.headers.referrer_policy", "Referrer-Policy", "security", "select", "留空关闭", []string{"", "no-referrer", "no-referrer-when-downgrade", "origin", "origin-when-cross-origin", "same-origin", "strict-origin", "strict-origin-when-cross-origin", "unsafe-url"}, ""},
	{"security.headers.content_security_policy", "Content-Security-Policy", "security", "textarea", "留空关闭；策略较长时可分行写", nil, ""},

	{"waf.mode", "WAF 模式", "waf", "select", "enforce 阻断 / monitor 只记录 / disabled 不启用", []string{"", "enforce", "monitor", "disabled"}, ""},
	{"waf.block_threshold", "WAF 阻断阈值", "waf", "number", "0 表示使用默认值 50；需大于记录阈值", nil, ""},
	{"waf.log_threshold", "WAF 记录阈值", "waf", "number", "0 表示使用默认值 25；达到后记入安全日志", nil, ""},
	{"waf.detectors", "WAF 全局检测器", "waf", "multiselect", "留空时按站点 location 配置或启用全部检测器", []string{"sqli", "xss", "lfi", "cmdi", "xxe", "ssrf", "ssti", "nosqli", "smuggling", "openredirect", "graphql", "crlf", "ldapi"}, ""},

	{"acme.enabled", "启用自动签发", "acme", "bool", "关闭后走静态证书", nil, ""},
	{"acme.email", "ACME 邮箱", "acme", "email", "用于注册 ACME 账户", nil, ""},
	{"acme.staging", "使用 staging 环境", "acme", "bool", "测试时避免触发正式 CA 速率限制", nil, ""},
	{"acme.challenge", "挑战方式", "acme", "multiselect", "至少选一个（选 auto 时由系统自动选择）", []string{"auto", "http-01", "tls-alpn-01"}, ""},
	{"acme.renew_before_days", "提前续期天数", "acme", "number", "0 表示用默认 30 天", nil, ""},
	{"acme.fallback_self_signed", "证书失败回落自签", "acme", "bool", "默认回落；显式 false 则不回落", nil, ""},
	{"acme.storage", "ACME 缓存目录", "acme", "text", "留空用默认路径", nil, "dir"},

	{"tls.default_certificate.certificate", "默认证书", "tls", "text", "未知 SNI 时使用；与私钥成对配置，留空则回落该端口第一张证书", nil, "file"},
	{"tls.default_certificate.key", "默认证书私钥", "tls", "text", "与默认证书成对出现", nil, "file"},

	{"proxy.trusted_proxies", "可信代理", "proxy", "list", "只有来自这些 IP/CIDR 的请求才保留入站 X-Forwarded-For；每行一个", nil, ""},
	{"proxy.forwarded_for.max_hops", "X-Forwarded-For 链长上限", "proxy", "number", "0 表示不限制；达到上限后不再追加并记一条告警日志", nil, ""},
	{"proxy.preserve_host", "透传客户端 Host", "proxy", "bool", "默认开启；关闭时转发给上游的 Host 改成上游地址", nil, ""},
	{"proxy.upstream_timeout", "上游超时（秒）", "proxy", "number", "0 表示默认 20 秒", nil, ""},
	{"proxy.tunnel_idle_timeout", "隧道空闲断开（秒）", "proxy", "number", "websocket / tcp 隧道无数据超过该时长即断开；0 表示不断开", nil, ""},

	{"http.include", "include 目录 / 文件", "http", "pathlist", "每行一个；站点文件通常放在 conf.d", nil, "dir"},
	{"http.default_type", "默认 MIME 类型", "http", "text", "", nil, ""},
	{"http.servers_limit.max_header_size", "请求头上限（字节）", "http", "number", "", nil, ""},
	{"http.servers_limit.max_body_size", "请求体上限（字节）", "http", "number", "", nil, ""},
	{"http.servers_limit.read_timeout", "读请求超时（秒）", "http", "number", "0 表示默认 30 秒", nil, ""},
	{"http.servers_limit.write_timeout", "写响应超时（秒）", "http", "number", "0 表示默认 30 秒", nil, ""},
	{"http.servers_limit.body_timeout", "读 body 单次超时（秒）", "http", "number", "0 表示默认 1 秒", nil, ""},
	{"http.servers_limit.limit", "限流 rate", "http", "number", "0 表示不限", nil, ""},
	{"http.servers_limit.burst", "限流 burst", "http", "number", "0 表示不限", nil, ""},
	{"http.blaklist", "黑名单", "http", "list", "历史键名 blaklist，每行一个", nil, ""},
	{"http.log_format", "访问日志字段", "http", "multiselect", "按需勾选，顺序即日志字段顺序", []string{"ip_port", "time", "type", "method", "path", "host", "status", "size", "user_agent"}, ""},
}

// engine（is_master / id / register_port / slave_*）是 schema 里为兼容存量配置
// 保留的集群占位，当前没有任何模块读取，项目也未启用集群，因此不进表单。
// 若配置里仍带 engine 段，会列入 ConfigForm.Preserved 并在保存时原样保留。
var configTopLevel = map[string]bool{
	"pid": true, "log_root": true,
	"waf": true, "acme": true, "security": true, "tls": true, "proxy": true, "http": true,
}

// ReadConfigForm 转交 config show 取表单字段值（敏感值已脱敏）；
// 文件大小、修改时间与可写标记是纯 UI 元数据，本地 stat。
func ReadConfigForm(dir string) (ConfigForm, error) {
	paths := view.ResolvePaths(dir)
	form := ConfigForm{Path: paths.Config}
	info, err := os.Stat(paths.Config)
	if err != nil {
		return form, fmt.Errorf("读不到主配置 %s：%w", paths.Config, err)
	}
	form.Size = info.Size()
	form.Modified = info.ModTime().Format("2006-01-02 15:04:05")
	if f, err := os.OpenFile(paths.Config, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
		form.Writable = true
	}

	data, _, err := cli.RunJSON[any](dir, "config", "show")
	if err != nil {
		return form, err
	}
	root := cli.AsMap(cli.AsMap(data)["config"])
	for k := range root {
		if !configTopLevel[k] {
			form.Preserved = append(form.Preserved, k)
		}
	}
	sort.Strings(form.Preserved)
	for _, s := range configSpecs {
		f := ConfigField{Path: s.path, Label: s.label, Group: s.group, Type: s.typ, Help: s.help, Options: s.options, Browse: s.browse}
		if v, ok := lookupPath(root, s.path); ok {
			f.Value = formatFieldValue(v, s.typ)
		} else {
			f.Missing = true
			f.Value = defaultFieldValue(s)
		}
		form.Fields = append(form.Fields, f)
	}
	return form, nil
}

// SaveConfigForm 只把「被改动的字段」写进候选配置树，再转交 config apply
// 的配置事务。事务负责校验、临时备份、切换与 reload，失败自动回滚。
func SaveConfigForm(dir string, values map[string]string) (string, error) {
	paths := view.ResolvePaths(dir)
	raw, err := os.ReadFile(paths.Config)
	if err != nil {
		return "", fmt.Errorf("读不到主配置 %s：%w", paths.Config, err)
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(view.StripJSONC(raw)))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return "", fmt.Errorf("主配置不是合法的 JSON 对象：%w", err)
	}
	changed := 0
	tlsSubmitted := false
	proxySubmitted := false
	wafSubmitted := false
	for _, s := range configSpecs {
		text, ok := values[s.path]
		if !ok {
			continue
		}
		v, err := parseFieldValue(s, text)
		if err != nil {
			return "", fmt.Errorf("%s：%w", s.label, err)
		}
		setPath(root, s.path, v)
		changed++
		if strings.HasPrefix(s.path, "tls.default_certificate.") {
			tlsSubmitted = true
		}
		if strings.HasPrefix(s.path, "proxy.") {
			proxySubmitted = true
		}
		if strings.HasPrefix(s.path, "waf.") {
			wafSubmitted = true
		}
	}
	if changed == 0 {
		return "", fmt.Errorf("没有需要保存的改动")
	}
	if tlsSubmitted {
		pruneEmptyTLS(root)
	}
	if proxySubmitted {
		pruneEmptyProxy(root)
	}
	if wafSubmitted {
		pruneEmptyWAF(root)
	}

	cand, err := buildCandidate(paths, root)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(cand) }()

	data, _, err := cli.RunJSON[any](dir, "config", "apply", "--candidate", cand, "--yes")
	if err != nil {
		return "", err
	}
	m := cli.AsMap(data)
	msg := fmt.Sprintf("已保存 %d 个字段并应用（配置事务完成）", changed)
	var extra []string
	if id := cli.Str(m, "operation_id"); id != "" {
		extra = append(extra, "操作 "+id)
	}
	if v := cli.Str(m, "version"); v != "" {
		extra = append(extra, "配置快照 "+v)
	}
	if len(extra) > 0 {
		msg += "（" + strings.Join(extra, "，") + "）"
	}
	return msg + view.WriteNote(), nil
}

// pruneEmptyWAF 在 waf 段全部为默认/空值且不含自定义排除/倍率时删掉 waf 段，
// 防止写入空的 "waf": {"mode": ""} 意外触发全 13 类检测器 enforce 模式。
func pruneEmptyWAF(root map[string]any) {
	wafMap, ok := root["waf"].(map[string]any)
	if !ok {
		return
	}
	if strings.TrimSpace(cli.Str(wafMap, "mode")) != "" {
		return
	}
	if isNonZeroNumber(wafMap["block_threshold"]) || isNonZeroNumber(wafMap["log_threshold"]) {
		return
	}
	if len(stringSlice(wafMap["detectors"])) > 0 || len(cli.AsSlice(wafMap["exclusions"])) > 0 {
		return
	}
	if mult, ok := wafMap["multipliers"].(map[string]any); ok && len(mult) > 0 {
		return
	}
	delete(root, "waf")
}

func isNonZeroNumber(v any) bool {
	switch n := v.(type) {
	case float64:
		return n != 0
	case int:
		return n != 0
	case json.Number:
		f, err := n.Float64()
		return err == nil && f != 0
	}
	return false
}

// pruneEmptyTLS 在两项都留空时删掉 tls.default_certificate（tls 段空了
// 就整段删掉），与 `config tls --cert= --key=` 的落盘结果一致；只清空
// 一项时保留原样，交给校验报「必须成对」。
func pruneEmptyTLS(root map[string]any) {
	tlsMap, ok := root["tls"].(map[string]any)
	if !ok {
		return
	}
	dc, ok := tlsMap["default_certificate"].(map[string]any)
	if !ok {
		return
	}
	if strings.TrimSpace(cli.Str(dc, "certificate")) != "" || strings.TrimSpace(cli.Str(dc, "key")) != "" {
		return
	}
	delete(tlsMap, "default_certificate")
	if len(tlsMap) == 0 {
		delete(root, "tls")
	}
}

// pruneEmptyProxy 在三项都是默认值时删掉整个 proxy 段，与
// `config proxy set` 的落盘结果一致。只改其中一项时保留其余字段。
func pruneEmptyProxy(root map[string]any) {
	proxyMap, ok := root["proxy"].(map[string]any)
	if !ok {
		return
	}
	maxHops := 0
	if ff, ok := proxyMap["forwarded_for"].(map[string]any); ok {
		switch v := ff["max_hops"].(type) {
		case json.Number:
			if n, err := strconv.Atoi(v.String()); err == nil {
				maxHops = n
			}
		case float64:
			maxHops = int(v)
		}
	}
	preserve := true
	if v, ok := proxyMap["preserve_host"].(bool); ok {
		preserve = v
	}
	upstreamTimeout := jsonInt(proxyMap["upstream_timeout"])
	tunnelIdleTimeout := jsonInt(proxyMap["tunnel_idle_timeout"])
	if listLen(proxyMap["trusted_proxies"]) == 0 && maxHops == 0 && preserve &&
		upstreamTimeout == 0 && tunnelIdleTimeout == 0 {
		delete(root, "proxy")
	}
}

func jsonInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := strconv.Atoi(n.String()); err == nil {
			return i
		}
	}
	return 0
}

// listLen 统计列表元素个数；内存树里是 []string，JSON 往返后是 []any。
func listLen(v any) int {
	switch list := v.(type) {
	case []string:
		return len(list)
	case []any:
		return len(list)
	}
	return 0
}

// buildCandidate 复刻主程序 siteops.CloneLiveTree 搭一棵候选配置树：
// 改过字段的 fast-https.json + conf.d 下的站点文件副本（含停用文件）。
// 事务引擎按相对路径把候选树整体切换到线上，因此站点文件必须放在
// conf.d 下；http.include 带绝对路径时改写成 ["conf.d"]，与 site add
// 的事务行为一致。
func buildCandidate(paths model.RuntimePaths, root map[string]any) (string, error) {
	cand, err := os.MkdirTemp("", "fast-https-cand-")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(cand)
		}
	}()
	if err := os.MkdirAll(filepath.Join(cand, "conf.d"), 0o755); err != nil {
		return "", err
	}
	etcDir := filepath.Dir(paths.Config)

	var includes []string
	needRewrite := false
	if http, ok := root["http"].(map[string]any); ok {
		for _, s := range stringSlice(http["include"]) {
			trimmed := strings.TrimSpace(s)
			if trimmed == "" {
				continue
			}
			clean := filepath.Clean(trimmed)
			// 候选树统一把所有 include 站点文件拷入 cand/conf.d/，
			// 因此绝对路径或非 conf.d 的相对路径（如 sites / ./sites.d）都必须改写为 ["conf.d"]。
			if filepath.IsAbs(trimmed) || clean != "conf.d" {
				needRewrite = true
			}
			includes = append(includes, s)
		}
	}
	for _, inc := range includes {
		target := view.EtcPath(etcDir, inc)
		for _, f := range collectTreeFiles(target) {
			data, err := os.ReadFile(f)
			if err != nil {
				return "", err
			}
			dst := filepath.Join(cand, "conf.d", filepath.Base(f))
			if err := os.WriteFile(dst, data, 0o644); err != nil {
				return "", err
			}
		}
	}
	if needRewrite {
		setPath(root, "http.include", []string{"conf.d"})
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(cand, "fast-https.json"), append(out, '\n'), 0o644); err != nil {
		return "", err
	}
	ok = true
	return cand, nil
}

// collectTreeFiles 收集 include 目标下的站点文件（*.json 与停用的
// *.json.disabled），目标是单个文件时直接返回它。
func collectTreeFiles(target string) []string {
	info, err := os.Stat(target)
	if err != nil {
		return nil
	}
	if !info.IsDir() {
		name := strings.ToLower(filepath.Base(target))
		if strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.disabled") {
			return []string{target}
		}
		return nil
	}
	var files []string
	_ = filepath.WalkDir(target, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := strings.ToLower(d.Name())
		if strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.disabled") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files
}

func lookupPath(m map[string]any, path string) (any, bool) {
	var cur any = m
	for _, k := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = obj[k]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func setPath(root map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	cur := root
	for i, k := range parts {
		if i == len(parts)-1 {
			cur[k] = v
			return
		}
		next, ok := cur[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[k] = next
		}
		cur = next
	}
}

func formatFieldValue(v any, typ string) string {
	if typ == "list" || typ == "multiselect" || typ == "pathlist" {
		if arr, ok := v.([]any); ok {
			items := make([]string, 0, len(arr))
			for _, x := range arr {
				items = append(items, fmt.Sprint(x))
			}
			return strings.Join(items, "\n")
		}
	}
	if typ == "bool" {
		if b, ok := v.(bool); ok {
			return strconv.FormatBool(b)
		}
	}
	switch n := v.(type) {
	case string:
		return n
	case float64:
		// JSON 数字默认解码成 float64，大数会被 %v 打成科学计数法。
		if n == float64(int64(n)) {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	case json.Number:
		return n.String()
	}
	return fmt.Sprint(v)
}

func stringSlice(v any) []string {
	switch xs := v.(type) {
	case []string:
		return xs
	case []any:
		out := make([]string, 0, len(xs))
		for _, x := range xs {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func defaultFieldValue(s fieldSpec) string {
	switch s.path {
	case "security.headers.nosniff", "acme.fallback_self_signed", "proxy.preserve_host":
		return "true"
	}
	switch s.typ {
	case "number":
		return "0"
	case "bool":
		return "false"
	case "select":
		if len(s.options) > 0 {
			return s.options[0]
		}
	}
	return ""
}

func parseFieldValue(s fieldSpec, raw string) (any, error) {
	switch s.typ {
	case "bool":
		if raw != "true" && raw != "false" {
			return nil, fmt.Errorf("布尔值只能是 true/false")
		}
		return raw == "true", nil
	case "number":
		t := strings.TrimSpace(raw)
		if t == "" {
			t = "0"
		}
		n, err := strconv.ParseFloat(t, 64)
		if err != nil {
			return nil, fmt.Errorf("不是合法数字：%q", raw)
		}
		return json.Number(strconv.FormatFloat(n, 'f', -1, 64)), nil
	case "pathlist":
		parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' })
		items := make([]string, 0, len(parts))
		for _, x := range parts {
			if x = strings.TrimSpace(x); x != "" {
				items = append(items, x)
			}
		}
		return items, nil
	case "list", "multiselect":
		parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' })
		items := make([]string, 0, len(parts))
		for _, x := range parts {
			if x = strings.TrimSpace(x); x != "" {
				items = append(items, x)
			}
		}
		return items, nil
	case "select":
		t := strings.TrimSpace(raw)
		for _, o := range s.options {
			if o == t {
				return t, nil
			}
		}
		return nil, fmt.Errorf("取值必须是 %s", strings.Join(s.options, " / "))
	default:
		return raw, nil
	}
}
