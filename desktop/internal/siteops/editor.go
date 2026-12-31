package siteops

// 站点写操作全部转交主程序 site 命令的配置事务（校验、临时备份、reload、
// 可回滚），桌面端不自己改站点文件；读取走 site show。这里只做三件纯 UI
// 的事：表单校验（快速反馈，权威校验仍在 CLI）、弹窗字段与命令 flag 的
// 翻译、结果文案。

import (
	"encoding/json"
	"errors"
	"fast-https-desktop/internal/cli"
	"fast-https-desktop/internal/model"
	"fast-https-desktop/internal/pathutil"
	"fast-https-desktop/internal/view"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// SiteInput 是「添加 / 编辑站点」弹窗提交的字段。
type SiteInput = model.SiteInput

// SiteDetail 是详情弹窗一次拉取的内容。
type SiteDetail = model.SiteDetail

// parsedSite 是 SiteInput 校验并归一化后的结果。
type parsedSite struct {
	names   []string
	typ     string
	root    string
	pass    string
	listens []string
	tls     bool
	cert    string
	certKey string
}

// parseSiteInput 做快速校验并归一化。站点名以创建事务返回的文件名为准，
// 多域名时空格分隔（nginx 风格），第一个是主域名。
func parseSiteInput(in SiteInput) (parsedSite, error) {
	var p parsedSite
	p.names = strings.Fields(in.Name)
	if len(p.names) == 0 {
		return p, fmt.Errorf("server_name 不能为空")
	}
	for _, name := range p.names {
		if strings.ContainsAny(name, "/\\:@#?&=+$,;!*'\"<>[]{}|") {
			return p, fmt.Errorf("域名 %q 包含非法字符", name)
		}
	}
	p.typ = strings.TrimSpace(in.Type)
	if p.typ != "local" && p.typ != "proxy" {
		return p, fmt.Errorf("站点类型只能是 local 或 proxy")
	}
	p.root = strings.TrimSpace(in.Root)
	p.pass = strings.TrimSpace(in.ProxyPass)
	if p.typ == "local" && p.root == "" {
		return p, fmt.Errorf("静态站点需要填写 root（站点根目录）")
	}
	if p.typ == "proxy" {
		if p.pass == "" {
			return p, fmt.Errorf("反向代理需要填写 proxy_pass")
		}
		if err := validateProxyPeers(p.pass); err != nil {
			return p, err
		}
		p.pass = strings.Join(strings.Fields(p.pass), " ")
	}
	for _, raw := range strings.FieldsFunc(in.Listen, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		fields := strings.Fields(raw)
		port, err := strconv.Atoi(strings.TrimPrefix(fields[0], ":"))
		if err != nil || port < 1 || port > 65535 {
			return p, fmt.Errorf("监听项 %q 不是合法端口（1-65535）", raw)
		}
		p.listens = append(p.listens, raw)
		if strings.Contains(raw, "ssl") {
			p.tls = true
		}
	}
	if len(p.listens) == 0 {
		return p, fmt.Errorf("listen 至少需要一个监听端口")
	}
	p.cert = strings.TrimSpace(in.Cert)
	p.certKey = strings.TrimSpace(in.CertKey)
	if (p.cert == "") != (p.certKey == "") {
		return p, fmt.Errorf("证书与私钥路径要一起填，或者都留空交给首次启动自动生成")
	}
	if p.cert != "" && !p.tls {
		return p, fmt.Errorf("填了证书就必须有 ssl 监听（协议选 HTTPS 或 HTTP + HTTPS）")
	}
	return p, nil
}

// txnMessage 从事务结果封套里取 operation_id / version，拼结果文案。
func txnMessage(data any, verb, name string) string {
	m := cli.AsMap(data)
	msg := fmt.Sprintf("已%s站点 %s", verb, name)
	var extra []string
	if id := cli.Str(m, "operation_id"); id != "" {
		extra = append(extra, "操作 "+id)
	}
	if v := cli.Str(m, "version"); v != "" {
		extra = append(extra, "配置版本 "+v)
	}
	if len(extra) > 0 {
		msg += "（" + strings.Join(extra, "，") + "）"
	}
	return msg + view.WriteNote()
}

// 新建站点的压缩默认值，与 management/siteops.DefaultZip* 保持一致。
// 前端新增模式也会预填同一组值；这里兜底直接调用或旧前端的场景。
var (
	defaultZip          = []string{"br", "gzip"}
	defaultZipSkipTypes = []string{
		"image/*", "video/*", "audio/*",
		"font/woff2", "application/zip", "application/gzip",
	}
)

const defaultZipMinLength = 1024

// planAdd 把弹窗输入翻译成 CLI 参数：site add 建站，
// 多域名时再用 site update --server-name 补全 server_name。
func planAdd(in SiteInput) ([][]string, error) {
	p, err := parseSiteInput(in)
	if err != nil {
		return nil, err
	}
	add := []string{"site", "add", "--domain", p.names[0]}
	for _, l := range p.listens {
		add = append(add, "--listen", l)
	}
	if p.typ == "proxy" {
		add = append(add, "--proxy-pass", proxyArgument(p.pass))
	} else {
		add = append(add, "--root", p.root)
	}
	// 压缩默认值随建站一起写入，避免建好后再补一条 update。
	// 静态与代理响应都支持压缩，两种站点都带这组参数。
	// 前端新增模式会显式提交默认值；Zip 为 nil 时（旧前端或直接调用）
	// 这里也补同一组默认值，与 CLI 的 site add 保持一致。
	zip, minLen, skip := in.Zip, in.ZipMinLength, in.ZipSkipTypes
	if zip == nil {
		zip, minLen, skip = defaultZip, defaultZipMinLength, defaultZipSkipTypes
	}
	add = append(add, zipArgs(zip)...)
	add = append(add, "--zip-min-length", strconv.Itoa(minLen))
	add = append(add, zipSkipTypesArgs(skip)...)
	if zone := strings.TrimSpace(in.CacheZone); zone != "" {
		// 缓存区随 site add 一起写入：区名写错时建站直接失败，不会留下半个站点。
		add = append(add, "--cache-zone", zone)
	}
	if p.typ == "proxy" {
		if in.ProxyConnectTimeout > 0 {
			add = append(add, "--proxy-connect-timeout", strconv.Itoa(in.ProxyConnectTimeout))
		}
		if in.ProxyReadTimeout > 0 {
			add = append(add, "--proxy-read-timeout", strconv.Itoa(in.ProxyReadTimeout))
		}
		if in.ProxySendTimeout > 0 {
			add = append(add, "--proxy-send-timeout", strconv.Itoa(in.ProxySendTimeout))
		}
		if !proxyBufferingEnabled(in.ProxyBuffering) {
			add = append(add, "--proxy-buffering=false")
		}
	}
	if p.tls {
		add = append(add, "--tls")
	}
	// 证书留空就走 CLI 的默认约定（首次 start 生成）；填写则指定路径，
	// 用于多站点共用同一张证书（如通配符证书）。
	if p.cert != "" {
		add = append(add, "--ssl-certificate", p.cert, "--ssl-certificate-key", p.certKey)
	}
	add = append(add, "--yes")
	plan := [][]string{add}

	// 压缩已随 site add 写入；其余高级字段（限流/认证/缓存/符号链接）
	// 仍需建好后补一条 site update，与多域名补 server_name 同一套路。
	var extra []string
	if len(p.names) > 1 {
		extra = append(extra, "--server-name", strings.Join(p.names, " "))
	}
	if hasNonZipAdvanced(in) {
		extra = append(extra, nonZipAdvancedArgs(in)...)
	}
	if len(extra) > 0 {
		plan = append(plan, append([]string{"site", "update", p.names[0]}, append(extra, "--yes")...))
	}
	return plan, nil
}

// runSite 统一执行站点 CLI：原样转交 args（不注入任何额外参数——不同命令
// 支持的 flag 各不相同，统一加参数会让命令报 unknown flag），失败时把
// 封套错误翻译成人话（cli.FriendlyError）。
func runSite(dir string, args ...string) (any, error) {
	data, _, err := cli.RunJSON[any](dir, args...)
	if err != nil {
		return nil, fmt.Errorf("%s", cli.FriendlyError(err, strings.Join(args, " ")))
	}
	return data, nil
}

// AddSite 受控新增站点：转交 site add（多域名再补一条 site update），
// 有额外 location 时再调一次 site location set。
func AddSite(dir string, in SiteInput) (string, error) {
	if err := requireAbsRoot(in.Root); err != nil {
		return "", err
	}
	if err := validateExtraLocations(in.Locations); err != nil {
		return "", err
	}
	plan, err := planAdd(in)
	if err != nil {
		return "", err
	}
	primary := strings.ToLower(strings.Fields(in.Name)[0])
	var msgs []string
	for i, args := range plan {
		if i > 0 && args[1] == "update" {
			args[2] = primary
		}
		data, err := runSite(dir, args...)
		if err != nil {
			if len(msgs) > 0 {
				_, _ = runSite(dir, "site", "delete", primary, "--yes")
				return "", fmt.Errorf("补充站点配置失败（已回滚新建站点）：%w", err)
			}
			return "", err
		}
		// 同域名跨端口时返回的名称带端口后缀。补写和回滚都只能作用于新文件。
		if i == 0 {
			if name := cli.Str(cli.AsMap(data), "site_name"); name != "" {
				primary = name
			}
		}
		msgs = append(msgs, txnMessage(data, "创建", primary))
	}
	if len(in.Locations) > 0 {
		args, err := locationSetArgs(primary, in.Locations)
		if err != nil {
			_, _ = runSite(dir, "site", "delete", primary, "--yes")
			return "", err
		}
		data, err := runSite(dir, args...)
		if err != nil {
			_, _ = runSite(dir, "site", "delete", primary, "--yes")
			return "", fmt.Errorf("路径代理保存失败（已回滚新建站点）：%w", err)
		}
		msgs = append(msgs, txnMessage(data, "创建", primary))
	}
	msg := msgs[0]
	if len(plan) > 1 {
		msg += "多域名已通过 site update 补全。"
	}
	if len(in.Locations) > 0 {
		msg += "路径代理已保存（site location set）。"
	}
	return msg, nil
}

// DeleteSite 受控删除站点配置（不删内容目录与证书），转交 site delete。
func DeleteSite(dir, id string) (string, error) {
	id = strings.TrimSuffix(strings.TrimSpace(id), ".json")
	if id == "" {
		return "", fmt.Errorf("缺少站点名")
	}
	data, err := runSite(dir, "site", "delete", id, "--yes")
	if err != nil {
		return "", err
	}
	// 证书按域名落在 config/cert 下、删除站点时刻意保留：这里明确说一句，
	// 免得用户以为证书跟着 json 一起没了（CLI 的同类提示写在 stderr，桌面端拿不到）。
	return txnMessage(data, "删除", id) + "\n提示：证书文件仍保留在 config/cert，重建同名站点可直接复用。", nil
}

// SetSiteEnabled 转交 site enable/disable 的配置事务。
// 桌面端不改文件名：事务会处理校验、临时备份与 reload，和命令行语义一致。
//
// Windows 特殊处理：事务的 reload 阶段用 GenerateConsoleCtrlEvent 给服务
// 进程发信号，而该 API 只能发给整个控制台进程组——服务会被打断（表现为
// 点「禁用」后服务停了，操作记录停在 recovery_required / reloaded）。
// 所以事务结束后复核服务状态，掉了就自动拉起来，让「禁用站点」不影响
// 服务可用性。
func SetSiteEnabled(dir, id string, enabled bool) (string, error) {
	name := strings.TrimSpace(id)
	name = strings.TrimSuffix(name, ".disabled")
	name = strings.TrimSuffix(name, ".json")
	if name == "" {
		return "", fmt.Errorf("缺少站点名")
	}
	action, word := "disable", "停用"
	if enabled {
		action, word = "enable", "启用"
	}
	data, err := runSite(dir, "site", action, name)
	if err != nil {
		return "", err
	}
	msg := txnMessage(data, word, name)
	if note := view.EnsureServerRunning(dir); note != "" {
		msg += note
	}
	return msg, nil
}

// ReadSiteDetail 转交 site show：表单字段 + 只读信息（证书、首页、原文）。
// 内联在主配置 http.server[] 里的站点返回 Editable=false 加提示。
func ReadSiteDetail(dir, id string) (SiteDetail, error) {
	id = strings.TrimSuffix(strings.TrimSpace(id), ".json")
	if id == "" {
		return SiteDetail{}, fmt.Errorf("缺少站点名")
	}
	paths := view.ResolvePaths(dir)
	data, err := runSite(dir, "site", "show", id)
	if err != nil {
		return SiteDetail{}, err
	}
	m := cli.AsMap(data)
	srv := cli.AsMap(m["server"])
	d := SiteDetail{
		Id:      id,
		Raw:     prettyJSON(srv),
		Name:    cli.Str(srv, "server_name"),
		Cert:    cli.Str(srv, "ssl_certificate"),
		CertKey: cli.Str(srv, "ssl_certificate_key"),
	}
	d.Source = cli.Str(m, "source")
	if rel, err := filepath.Rel(filepath.Dir(paths.Config), d.Source); err == nil && !strings.HasPrefix(rel, "..") {
		d.Path = filepath.ToSlash(rel)
	} else {
		d.Path = d.Source
	}
	d.Listen = formatListenValue(srv["listen"])
	locs := cli.AsSlice(srv["location"])
	// 主 location 按 url 定位（"/" 或省略），不能假定它是第一个：
	// 手写的站点文件可能把 /api 写在前面。
	mainIdx := -1
	for i, item := range locs {
		loc, ok := item.(map[string]any)
		if !ok {
			continue
		}
		u := strings.TrimSpace(cli.Str(loc, "url"))
		if u != "" && u != "/" {
			continue
		}
		mainIdx = i
		d.Type = cli.Str(loc, "type")
		// 站点根统一用绝对路径展示：默认配置里的 ./httpdoc/root 看不出基准。
		d.Root = pathutil.Resolve(dir, cli.Str(loc, "root"))
		d.ProxyPass = proxyText(loc)
		d.Index = strings.Join(cli.Strs(loc, "index"), " ")
		fillAdvanced(&d, loc)
		break
	}
	// 除主 location 外的额外路径：/api 反代、/static 子目录等。
	for i, item := range locs {
		if i == mainIdx {
			continue
		}
		loc, ok := item.(map[string]any)
		if !ok {
			continue
		}
		u := strings.TrimSpace(cli.Str(loc, "url"))
		if u == "" || u == "/" {
			continue
		}
		d.Locations = append(d.Locations, model.SiteLocation{
			URL:       u,
			Type:      cli.Str(loc, "type"),
			Root:      pathutil.Resolve(dir, cli.Str(loc, "root")),
			ProxyPass: proxyText(loc),
		})
	}
	if d.Type == "" {
		d.Type = "local"
	}
	d.Editable = !sameFile(d.Source, paths.Config)
	if !d.Editable {
		d.Note = "该站点内联在主配置 http.server[] 里，请到设置页的主配置表单里修改"
	}
	return d, nil
}

// fillAdvanced 把 site show 的 location 高级配置填进详情。
// auth.pswd 已被 site show 脱敏成 ***，原样保留：前端留空即不改密码。
func fillAdvanced(d *SiteDetail, loc map[string]any) {
	d.Zip = cli.Strs(loc, "zip")
	d.ZipMinLength = cli.Int(loc, "zip_min_length")
	d.ZipSkipTypes = cli.Strs(loc, "zip_skip_types")
	d.SymlinkPolicy = cli.Str(loc, "symlink_policy")

	if limit := cli.AsMap(loc["limit"]); limit != nil {
		d.LimitRate = cli.Int(limit, "rate")
		d.LimitBurst = cli.Int(limit, "burst")
		d.LimitMem = cli.Int(limit, "mem")
		d.LimitNodelay = cli.Bool(limit, "nodelay")
	}

	if auth := cli.AsMap(loc["auth"]); auth != nil {
		d.AuthOn = cli.Str(auth, "type") != "" || cli.Str(auth, "user") != ""
		d.AuthUser = cli.Str(auth, "user")
		d.AuthPass = cli.Str(auth, "pswd")
		d.AuthRealm = cli.Str(auth, "realm")
	}

	if zone, ok := loc["proxy_cache"].(string); ok {
		d.CacheZone = strings.TrimSpace(zone)
	}
	d.ProxyConnectTimeout = cli.Int(loc, "proxy_connect_timeout")
	d.ProxyReadTimeout = cli.Int(loc, "proxy_read_timeout")
	d.ProxySendTimeout = cli.Int(loc, "proxy_send_timeout")
	if _, exists := loc["proxy_buffering"]; exists {
		b := cli.Bool(loc, "proxy_buffering")
		d.ProxyBuffering = &b
	}
}

// planUpdate 比较弹窗当前值与 site show 的原值，翻译成 site update 的参数。
// 至少要有一个实际变更；listen 文本是 TLS 的唯一事实来源（含 ssl 即启用）。
func planUpdate(id string, cur SiteDetail, in SiteInput) ([]string, error) {
	p, err := parseSiteInput(in)
	if err != nil {
		return nil, err
	}
	args := []string{"site", "update", id}
	changed := false

	if strings.Join(p.names, " ") != strings.Join(strings.Fields(cur.Name), " ") {
		args = append(args, "--server-name", strings.Join(p.names, " "))
		changed = true
	}
	newListen := strings.Join(p.listens, ",")
	oldListen := strings.Join(splitListenText(cur.Listen), ",")
	if newListen != oldListen {
		for _, l := range p.listens {
			args = append(args, "--listen", l)
		}
		changed = true
	}
	if p.typ == "proxy" {
		if p.typ != cur.Type || p.pass != cur.ProxyPass {
			args = append(args, "--proxy-pass", proxyArgument(p.pass))
			changed = true
		}
	} else if p.typ != cur.Type || p.root != cur.Root {
		// 只有真的改了 root 才要求绝对路径：老配置里写的是相对路径，
		// 不动它就不该因为「顺手保存其它字段」被拦下来。
		if err := requireAbsRoot(p.root); err != nil {
			return nil, err
		}
		args = append(args, "--root", p.root)
		changed = true
	}
	if advArgs, advChanged := planAdvanced(cur, in); advChanged {
		args = append(args, advArgs...)
		changed = true
	}
	// 证书路径：留空表示交回默认约定（CLI 侧清空后由首次 start 重新生成）。
	// 用 --flag=value 形式传，避免路径里的空格或中文被拆开。
	if p.cert != strings.TrimSpace(cur.Cert) {
		args = append(args, "--ssl-certificate="+p.cert)
		changed = true
	}
	if p.certKey != strings.TrimSpace(cur.CertKey) {
		args = append(args, "--ssl-certificate-key="+p.certKey)
		changed = true
	}
	if !changed {
		return nil, errNoChanges
	}
	args = append(args, "--yes")
	return args, nil
}

// planAdvanced 把弹窗的高级配置翻译成 --zip / --limit-* / --auth-* / --cache-*。
//
// 只在真的有变化时才产出参数：没动过的块完全不出现在命令行里，CLI 那边的
// 指针就是 nil，配置文件里对应键原样保留。密码按「留空或 *** 视为不改」
// 处理，避免把脱敏值当成新口令写回去。
func planAdvanced(cur SiteDetail, in SiteInput) ([]string, bool) {
	var args []string
	changed := false

	if !sameStringSet(cur.Zip, in.Zip) {
		args = append(args, zipArgs(in.Zip)...)
		changed = true
	}

	if cur.ZipMinLength != in.ZipMinLength {
		args = append(args, "--zip-min-length", strconv.Itoa(in.ZipMinLength))
		changed = true
	}

	if !sameStringSet(cur.ZipSkipTypes, in.ZipSkipTypes) {
		args = append(args, zipSkipTypesArgs(in.ZipSkipTypes)...)
		changed = true
	}

	if strings.TrimSpace(cur.SymlinkPolicy) != strings.TrimSpace(in.SymlinkPolicy) {
		args = append(args, "--symlink-policy="+strings.TrimSpace(in.SymlinkPolicy))
		changed = true
	}

	if cur.LimitRate != in.LimitRate || cur.LimitBurst != in.LimitBurst ||
		cur.LimitMem != in.LimitMem || cur.LimitNodelay != in.LimitNodelay {
		args = append(args, limitArgs(in)...)
		changed = true
	}

	if authArgs, authChanged := planAuth(cur, in); authChanged {
		args = append(args, authArgs...)
		changed = true
	}

	if strings.TrimSpace(cur.CacheZone) != strings.TrimSpace(in.CacheZone) {
		args = append(args, cacheZoneArgs(in)...)
		changed = true
	}

	if strings.TrimSpace(in.Type) == "proxy" || strings.TrimSpace(in.Type) == "" && strings.TrimSpace(cur.Type) == "proxy" {
		if cur.ProxyConnectTimeout != in.ProxyConnectTimeout {
			args = append(args, "--proxy-connect-timeout", strconv.Itoa(in.ProxyConnectTimeout))
			changed = true
		}
		if cur.ProxyReadTimeout != in.ProxyReadTimeout {
			args = append(args, "--proxy-read-timeout", strconv.Itoa(in.ProxyReadTimeout))
			changed = true
		}
		if cur.ProxySendTimeout != in.ProxySendTimeout {
			args = append(args, "--proxy-send-timeout", strconv.Itoa(in.ProxySendTimeout))
			changed = true
		}
		if proxyBufferingEnabled(cur.ProxyBuffering) != proxyBufferingEnabled(in.ProxyBuffering) {
			if proxyBufferingEnabled(in.ProxyBuffering) {
				args = append(args, "--proxy-buffering=true")
			} else {
				args = append(args, "--proxy-buffering=false")
			}
			changed = true
		}
	}

	return args, changed
}

func proxyBufferingEnabled(v *bool) bool {
	return v == nil || *v
}

// 新建站点时压缩与缓存区直接随 site add 写入，剩下的字段才需要补 site update。
func nonZipAdvancedArgs(in SiteInput) []string {
	var args []string
	if p := strings.TrimSpace(in.SymlinkPolicy); p != "" {
		args = append(args, "--symlink-policy="+p)
	}
	args = append(args, limitArgs(in)...)
	args = append(args, authArgs(in)...)
	return args
}

// hasNonZipAdvanced 报告除压缩与缓存区外是否还填了高级配置。
func hasNonZipAdvanced(in SiteInput) bool {
	return strings.TrimSpace(in.SymlinkPolicy) != "" ||
		in.LimitRate > 0 || in.LimitBurst > 0 || in.LimitMem > 0 ||
		in.LimitNodelay || in.AuthOn
}

// hasAdvanced 报告用户是否在弹窗里填过任何高级配置。
// 编辑站点据此决定要不要跑 site update。
func hasAdvanced(in SiteInput) bool {
	return len(in.Zip) > 0 || in.ZipMinLength > 0 || len(in.ZipSkipTypes) > 0 ||
		strings.TrimSpace(in.SymlinkPolicy) != "" ||
		in.LimitRate > 0 || in.LimitBurst > 0 || in.LimitMem > 0 ||
		in.LimitNodelay || in.AuthOn || strings.TrimSpace(in.CacheZone) != "" ||
		in.ProxyConnectTimeout > 0 || in.ProxyReadTimeout > 0 || in.ProxySendTimeout > 0 ||
		!proxyBufferingEnabled(in.ProxyBuffering)
}

// zipArgs 生成响应压缩参数。空列表用 --zip= 表示清除，
// 因为 CLI 只认「显式给了空值」为删除、没给为不改。
func zipArgs(zip []string) []string {
	var args []string
	if len(zip) == 0 {
		return []string{"--zip="}
	}
	for _, z := range zip {
		if s := strings.TrimSpace(z); s != "" {
			args = append(args, "--zip", s)
		}
	}
	if len(args) == 0 {
		return []string{"--zip="}
	}
	return args
}

// zipSkipTypesArgs 生成跳过压缩的 MIME 类型参数。空列表用 --zip-skip-types=
// 表示回落内置清单（CLI 侧把单个空值当成删除）。
func zipSkipTypesArgs(types []string) []string {
	var args []string
	for _, t := range types {
		if s := strings.TrimSpace(t); s != "" {
			args = append(args, "--zip-skip-types", s)
		}
	}
	if len(args) == 0 {
		return []string{"--zip-skip-types="}
	}
	return args
}

// limitArgs 生成限流参数。三个数字全为 0 且没开 nodelay 时，
// 仍显式写 0，让 CLI 删掉整个 limit 键而不是留一个全零对象。
func limitArgs(in SiteInput) []string {
	args := []string{
		"--limit-rate", strconv.Itoa(in.LimitRate),
		"--limit-burst", strconv.Itoa(in.LimitBurst),
		"--limit-mem", strconv.Itoa(in.LimitMem),
	}
	if in.LimitNodelay {
		args = append(args, "--limit-nodelay")
	}
	return args
}

// cacheZoneArgs 生成反向代理缓存参数。区名留空表示清除 proxy_cache。
func cacheZoneArgs(in SiteInput) []string {
	zone := strings.TrimSpace(in.CacheZone)
	if zone == "" {
		return []string{"--cache-zone="}
	}
	return []string{"--cache-zone", zone}
}

// planAuth 处理 Basic 认证：关掉时清空四个值，开着时只在密码真的变了才传
// --auth-pass——留空或 *** 都不传，CLI 侧沿用文件里的原口令。
func planAuth(cur SiteDetail, in SiteInput) ([]string, bool) {
	if !in.AuthOn {
		if !cur.AuthOn {
			return nil, false
		}
		return []string{"--auth-type="}, true
	}
	pass := strings.TrimSpace(in.AuthPass)
	keepPass := pass == "" || pass == "***"
	same := cur.AuthOn && cur.AuthUser == in.AuthUser &&
		strings.TrimSpace(cur.AuthRealm) == strings.TrimSpace(in.AuthRealm) && keepPass
	if same {
		return nil, false
	}
	return authArgs(in), true
}

// authArgs 生成 Basic 认证参数，不做「和当前值比」的过滤（新建站点用）。
func authArgs(in SiteInput) []string {
	if !in.AuthOn {
		return []string{"--auth-type="}
	}
	args := []string{"--auth-type", "basic", "--auth-user", in.AuthUser}
	pass := strings.TrimSpace(in.AuthPass)
	if pass != "" && pass != "***" {
		args = append(args, "--auth-pass", pass)
	}
	if realm := strings.TrimSpace(in.AuthRealm); realm != "" {
		args = append(args, "--auth-realm", realm)
	}
	return args
}

// sameStringSet 按集合比较两个字符串切片，忽略顺序与首尾空白。
func sameStringSet(a, b []string) bool {
	clean := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, raw := range in {
			if v := strings.ToLower(strings.TrimSpace(raw)); v != "" {
				out = append(out, v)
			}
		}
		sort.Strings(out)
		return out
	}
	ca, cb := clean(a), clean(b)
	if len(ca) != len(cb) {
		return false
	}
	for i := range ca {
		if ca[i] != cb[i] {
			return false
		}
	}
	return true
}

// SaveSiteDetail 受控更新站点的白名单字段（server_name / listen / root /
// proxy_pass），转交 site update；未涉及的 location 与未知键由 CLI 保留。
func SaveSiteDetail(dir string, in SiteInput) (string, error) {
	id := strings.TrimSuffix(strings.TrimSpace(in.Id), ".json")
	if id == "" {
		return "", fmt.Errorf("缺少站点名")
	}
	cur, err := ReadSiteDetail(dir, id)
	if err != nil {
		return "", err
	}
	if !cur.Editable {
		return "", fmt.Errorf("主配置里的内联站点请在设置页修改")
	}
	args, err := planUpdate(id, cur, in)
	mainChanged := err == nil
	if err != nil && !errors.Is(err, errNoChanges) {
		return "", err
	}
	extrasChanged := !sameLocations(cur.Locations, in.Locations)
	if !mainChanged && !extrasChanged {
		return "", errNoChanges
	}
	if err := validateExtraLocations(in.Locations); err != nil {
		return "", err
	}
	msg := ""
	if mainChanged {
		data, err := runSite(dir, args...)
		if err != nil {
			return "", err
		}
		msg = txnMessage(data, "更新", id)
	}
	if extrasChanged {
		setArgs, err := locationSetArgs(id, in.Locations)
		if err != nil {
			return "", err
		}
		data, err := runSite(dir, setArgs...)
		if err != nil {
			if msg != "" {
				return "", fmt.Errorf("站点已更新但路径代理保存失败：%w", err)
			}
			return "", err
		}
		if msg == "" {
			msg = txnMessage(data, "更新", id) + "（路径代理）。"
		}
	}
	return msg, nil
}

// errNoChanges 表示表单没有任何变化：调用方可以据此区分「保存成功」与「无事可做」。
var errNoChanges = errors.New("没有需要保存的改动")

// cliLocation 是传给 `site location set --location` 的 JSON：字段名与站点文件一致。
type cliLocation struct {
	URL       string `json:"url"`
	Type      string `json:"type"`
	Root      string `json:"root,omitempty"`
	ProxyPass string `json:"proxy_pass,omitempty"`
}

// locationSetArgs 生成整体替换额外 location 的命令；空列表表示清空。
func locationSetArgs(id string, extras []model.SiteLocation) ([]string, error) {
	args := []string{"site", "location", "set", id}
	for _, loc := range extras {
		value, err := json.Marshal(cliLocation{
			URL: strings.TrimSpace(loc.URL), Type: strings.TrimSpace(loc.Type),
			Root: strings.TrimSpace(loc.Root), ProxyPass: proxyArgument(strings.TrimSpace(loc.ProxyPass)),
		})
		if err != nil {
			return nil, err
		}
		args = append(args, "--location", string(value))
	}
	// 桌面端没有可交互终端，必须显式确认。
	args = append(args, "--yes")
	return args, nil
}

// validateExtraLocations 在调用 CLI 前做同样的基础校验，避免站点已经改完
// 才发现路径代理不合法，留下半套配置。
func validateExtraLocations(extras []model.SiteLocation) error {
	seen := make(map[string]bool, len(extras))
	for _, loc := range extras {
		u := strings.TrimSpace(loc.URL)
		if u == "" || !strings.HasPrefix(u, "/") || u == "/" || strings.ContainsAny(u, " \t") {
			return fmt.Errorf("路径代理必须以 / 开头、不能是 /，也不能含空格：%q", loc.URL)
		}
		if seen[u] {
			return fmt.Errorf("路径代理重复：%s", u)
		}
		seen[u] = true
		switch strings.TrimSpace(loc.Type) {
		case "proxy":
			p := strings.TrimSpace(loc.ProxyPass)
			if err := validateProxyPeers(p); err != nil {
				return fmt.Errorf("路径代理 %s: %w", u, err)
			}
		case "local", "":
			if strings.TrimSpace(loc.Root) == "" {
				return fmt.Errorf("静态路径 %s 需要填目录", u)
			}
			if err := requireAbsRoot(loc.Root); err != nil {
				return err
			}
		default:
			return fmt.Errorf("路径 %s 的类型只支持 local 或 proxy", u)
		}
	}
	return nil
}

// sameLocations 按字段比较额外 location 列表，未改动时不触发第二次事务。
func sameLocations(a, b []model.SiteLocation) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimSpace(a[i].URL) != strings.TrimSpace(b[i].URL) ||
			strings.TrimSpace(a[i].Type) != strings.TrimSpace(b[i].Type) ||
			strings.TrimSpace(a[i].Root) != strings.TrimSpace(b[i].Root) ||
			strings.TrimSpace(a[i].ProxyPass) != strings.TrimSpace(b[i].ProxyPass) {
			return false
		}
	}
	return true
}

// requireAbsRoot 校验站点根目录：必须是存在的绝对路径。
//
// 之前试过把相对路径按运行目录展开，结果 "..\..\..\front\www" 被算成
// "E:\front\www" —— 用户根本不知道是相对谁算的，报错也看不懂。根目录就
// 该是绝对路径：浏览… 返回的本来就是绝对路径，手填也写绝对路径，没有歧义。
// 空值放行（proxy 站点不需要 root）。
func requireAbsRoot(root string) error {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil
	}
	if !filepath.IsAbs(root) {
		return fmt.Errorf(`站点根目录要填绝对路径（例如 D:\www\site），也可以点「浏览…」选目录`)
	}
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("站点根目录不存在：%s", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("站点根目录不是文件夹：%s", root)
	}
	return nil
}

// splitListenText 把弹窗的监听输入拆成单条监听。
func splitListenText(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// formatListenValue 把 site show 的 listen（数字 / 字符串 / 数组）拼成
// 弹窗输入框的写法："80, 443 ssl h2"。
func formatListenValue(v any) string {
	switch t := v.(type) {
	case []any:
		items := make([]string, 0, len(t))
		for _, x := range t {
			items = append(items, fmt.Sprint(x))
		}
		return strings.Join(items, ", ")
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

func sameFile(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return filepath.Clean(absA) == filepath.Clean(absB)
}

func prettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

func proxyArgument(pass string) string {
	peers := strings.Fields(pass)
	if len(peers) < 2 {
		return pass
	}
	raw, _ := json.Marshal(peers)
	return string(raw)
}

func proxyText(loc map[string]any) string {
	if peers := cli.Strs(loc, "proxy_pass"); len(peers) > 0 {
		return strings.Join(peers, " ")
	}
	return cli.Str(loc, "proxy_pass")
}

func validateProxyPeers(pass string) error {
	peers := strings.Fields(pass)
	if len(peers) == 0 {
		return fmt.Errorf("反向代理需要填写 proxy_pass")
	}
	var scheme, path string
	for i, peer := range peers {
		u, err := url.Parse(peer)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return fmt.Errorf("proxy_pass 必须是以空格分隔的完整 HTTP 或 HTTPS 地址")
		}
		if i > 0 && (u.Scheme != scheme || u.EscapedPath() != path) {
			return fmt.Errorf("同一组上游的协议和 URI 路径必须相同")
		}
		scheme, path = u.Scheme, u.EscapedPath()
	}
	return nil
}
