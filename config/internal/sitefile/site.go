// Package sitefile 是 conf.d/<name>.json 站点文件的读写支撑：
// 生成、解析可编辑子集、按服务器名快照。校验在 validate 包。
package sitefile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"fast-https/config/internal/model"
	"fast-https/config/internal/paths"
	"fast-https/config/internal/schema"
)

// IsTreeConfigFile 判断文件名是否属于配置树：主/站点 json，以及停用的 *.json.disabled。
func IsTreeConfigFile(name string) bool {
	n := strings.ToLower(name)
	if n == "manifest.json" {
		return false
	}
	return strings.HasSuffix(n, ".json") || strings.HasSuffix(n, ".json.disabled")
}

// 站点文件（config/conf.d/<name>.json）与 http.server[] 的元素同构，
// 合并后就是主配置里的一个 server 块。这里只暴露 CLI 需要编辑的子集：
// 没列出的字段（rewrite、try、error_page、appfirewall…）由用户手写，
// 读写时原样保留。

// SiteLocation 是站点文件里一个 location 的可编辑子集。
//
// Zip / Limit / Auth 用指针表示「本次不改」：nil 表示这个字段不参与
// 差异比对，文件里的原值原样保留。这样 site update 只改用户点名的字段，
// 不会把没动过的高级配置写成零值。
//
// ProxyCache 是缓存区名字符串，空串表示不启用缓存。目录、容量与有效期
// 都属于主配置 cache 段，站点文件只引用缓存区名。
type SiteLocation struct {
	URL  string `json:"url"`
	Type string `json:"type"`
	Root string `json:"root,omitempty"`
	// SymlinkPolicy 只对 local 生效，取值 allow / reject / check-at-load；
	// 留空表示默认策略。
	SymlinkPolicy string    `json:"symlink_policy,omitempty"`
	Index         []string  `json:"index,omitempty"`
	ProxyPass     string    `json:"proxy_pass,omitempty"`
	Zip           *[]string `json:"zip,omitempty"`
	// ZipMinLength 是压缩阈值（字节）；nil 表示不改，0 表示不限制（删键）。
	ZipMinLength *int `json:"zip_min_length,omitempty"`
	// ZipSkipTypes 是跳过压缩的 MIME 类型；nil 表示不改，空列表表示删键回内置清单。
	ZipSkipTypes *[]string        `json:"zip_skip_types,omitempty"`
	Limit               *model.PathLimit `json:"limit,omitempty"`
	Auth                *model.PathAuth  `json:"auth,omitempty"`
	ProxyCache          string           `json:"proxy_cache,omitempty"`
	ProxyConnectTimeout *int             `json:"proxy_connect_timeout,omitempty"`
	ProxyReadTimeout    *int             `json:"proxy_read_timeout,omitempty"`
	ProxySendTimeout    *int             `json:"proxy_send_timeout,omitempty"`
	ProxyBuffering      *bool            `json:"proxy_buffering,omitempty"`
}

// 站点编辑接口保留单地址文本，多地址以 JSON 数组文本传给 CLI。
// 读写文件时使用原生数组，避免改其他字段时丢掉备用节点。
type siteLocationFields SiteLocation

func (loc *SiteLocation) UnmarshalJSON(data []byte) error {
	var wire struct {
		siteLocationFields
		Peers json.RawMessage `json:"proxy_pass"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*loc = SiteLocation(wire.siteLocationFields)
	if len(wire.Peers) == 0 {
		return nil
	}
	if wire.Peers[0] != '[' {
		return json.Unmarshal(wire.Peers, &loc.ProxyPass)
	}
	var peers []string
	if err := json.Unmarshal(wire.Peers, &peers); err != nil {
		return err
	}
	compact, _ := json.Marshal(peers)
	loc.ProxyPass = string(compact)
	return nil
}

func (loc SiteLocation) MarshalJSON() ([]byte, error) {
	pass, err := siteProxyValue(loc.ProxyPass)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		siteLocationFields
		Peers json.RawMessage `json:"proxy_pass,omitempty"`
	}{siteLocationFields(loc), pass})
}

func siteProxyValue(s string) (json.RawMessage, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "[") {
		var peers []string
		if err := json.Unmarshal([]byte(s), &peers); err != nil {
			return nil, fmt.Errorf("proxy_pass: %w", err)
		}
		return json.Marshal(peers)
	}
	return json.Marshal(s)
}

// SiteInput 是生成 conf.d/<name>.json 的输入。
// Listens 可以有多条（例如 ["80", "443 ssl h2"]），站点文件里就写成数组。
type SiteInput struct {
	Listens           []string
	ServerName        string
	SSLCertificate    string
	SSLCertificateKey string
	Locations         []SiteLocation
}

// ListenSummary 把监听列表合成一行，供 CLI 输出与 site list 使用。
func (in SiteInput) ListenSummary() string {
	return strings.Join(normalizeListens(in.Listens), ", ")
}

// siteFileJSON 是落盘格式。listen 允许数字、字符串或数组（与 schema.Server 的
// FlexList 一致）：纯数字写成数字，带 "ssl"/"h2" 时写成字符串。
type siteFileJSON struct {
	Listen            schema.FlexList `json:"listen"`
	ServerName        string          `json:"server_name"`
	SSLCertificate    string          `json:"ssl_certificate,omitempty"`
	SSLCertificateKey string          `json:"ssl_certificate_key,omitempty"`
	Locations         []SiteLocation  `json:"location"`
}

// MarshalJSONFile 生成站点文件内容，缩进与主配置一致（两个空格）。
// 单个监听写成标量，多个写成数组，两种写法加载时等价。
func (in SiteInput) MarshalJSONFile() ([]byte, error) {
	listens := normalizeListens(in.Listens)
	if len(listens) == 0 {
		listens = []string{"80"}
	}
	payload := siteFileJSON{
		Listen:            schema.FlexList(listens),
		ServerName:        strings.TrimSpace(in.ServerName),
		SSLCertificate:    strings.TrimSpace(in.SSLCertificate),
		SSLCertificateKey: strings.TrimSpace(in.SSLCertificateKey),
		Locations:         in.Locations,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal site file: %w", err)
	}
	return append(data, '\n'), nil
}

// normalizeListens 去掉空白与空项，保持书写顺序（顺序即 site list 的展示顺序）。
func normalizeListens(listens []string) []string {
	out := make([]string, 0, len(listens))
	for _, listen := range listens {
		if value := strings.TrimSpace(listen); value != "" {
			out = append(out, value)
		}
	}
	return out
}

// ParseSiteInput 读取站点文件的可编辑子集。未列出的字段不会出现在结果里，
// 因此这个结果只能用于摘要、向导预填和差异比对；回写走 PatchSiteFile，
// 它只改真正变化的路径，不会把未建模的字段写没。
func ParseSiteInput(raw []byte) (SiteInput, error) {
	var payload siteFileJSON
	if err := schema.Unmarshal(raw, &payload); err != nil {
		return SiteInput{}, err
	}
	in := SiteInput{
		Listens:           normalizeListens(payload.Listen),
		ServerName:        payload.ServerName,
		SSLCertificate:    payload.SSLCertificate,
		SSLCertificateKey: payload.SSLCertificateKey,
		Locations:         payload.Locations,
	}
	return in, nil
}

// SiteDirsFromFile 从指定配置文件读取 include 目录，不替换运行期快照。
// site 命令的 --config 走它，才能既支持自定义路径又不污染进程状态。
func SiteDirsFromFile(path string) ([]string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file failed: %w", err)
	}
	var root schema.Config
	if err := schema.Unmarshal(content, &root); err != nil {
		return nil, fmt.Errorf("parse config json failed: %w", err)
	}
	return siteDirsFromInclude(root.HTTP.Include, filepath.Dir(path)), nil
}

// siteDirsFromInclude 把 include 配置转成存在的目录绝对路径列表。
// 相对路径先按主配置所在目录解析（自定义 --config 也能用），
// 再回落到工作目录与运行期 ETC 基址。
func siteDirsFromInclude(includes []string, baseDir string) []string {
	var dirs []string
	seen := make(map[string]struct{}, len(includes))
	for _, includePath := range includes {
		if strings.TrimSpace(includePath) == "" {
			continue
		}
		candidates := []string{includePath}
		if !filepath.IsAbs(includePath) {
			if baseDir != "" {
				candidates = append(candidates, filepath.Join(baseDir, includePath))
			}
			candidates = append(candidates, paths.ETCPath(includePath))
		}
		fullPath := ""
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				fullPath = candidate
				break
			}
		}
		if fullPath == "" {
			continue
		}
		abs, err := filepath.Abs(fullPath)
		if err != nil {
			abs = fullPath
		}
		if _, dup := seen[abs]; dup {
			continue
		}
		seen[abs] = struct{}{}
		dirs = append(dirs, abs)
	}
	sort.Strings(dirs)
	return dirs
}

// SnapshotServer 按 server_name 在"主配置 + include"合并视图里找 server 块，
// 返回该块的 JSON 与来源文件。直接序列化 schema 对象，不做运行期对象反推，
// 因此字段与配置文件逐字一致。
func SnapshotServer(mainPath, name string) ([]byte, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", fmt.Errorf("site name is required")
	}

	content, err := os.ReadFile(mainPath)
	if err != nil {
		return nil, "", fmt.Errorf("read config file failed: %w", err)
	}
	var root schema.Config
	if err := schema.Unmarshal(content, &root); err != nil {
		return nil, "", fmt.Errorf("parse config json failed: %w", err)
	}

	dirs := siteDirsFromInclude(root.HTTP.Include, filepath.Dir(mainPath))

	// 先按站点名（文件名主干）找：site show 的参数就是 site init 用的名字，
	// 与 server_name 不一定相同。必须限制为单段安全文件名，防止 "../fast-https" 越界读取。
	if isSafeSiteBaseName(name) {
		for _, dir := range dirs {
			path := filepath.Join(dir, name+".json")
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var server schema.Server
			if err := schema.Unmarshal(raw, &server); err != nil {
				return nil, "", fmt.Errorf("parse %s: %w", path, err)
			}
			data, err := marshalServerSpec(&server)
			return data, path, err
		}
	}

	for i := range root.HTTP.Servers {
		if root.HTTP.Servers[i].ServerName == name {
			data, err := marshalServerSpec(&root.HTTP.Servers[i])
			return data, mainPath, err
		}
	}

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var server schema.Server
			if err := schema.Unmarshal(raw, &server); err != nil {
				continue
			}
			if server.ServerName == name {
				data, err := marshalServerSpec(&server)
				return data, path, err
			}
		}
	}
	return nil, "", fmt.Errorf("%w with server_name %q", ErrNoServerBlock, name)
}

// ErrNoServerBlock 表示合并视图里没有指定名字的 server 块，调用方据此区分「不存在」与其它读取错误。
var ErrNoServerBlock = errors.New("no server block")

func isSafeSiteBaseName(name string) bool {
	if name == "" || name == "." || name == ".." || name != strings.TrimSpace(name) {
		return false
	}
	if strings.ContainsAny(name, `/\:`+"\x00") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func marshalServerSpec(server *schema.Server) ([]byte, error) {
	data, err := json.MarshalIndent(server, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal server block: %w", err)
	}
	return append(data, '\n'), nil
}
