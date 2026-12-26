// Package config 是配置的公开入口：运行期类型、快照与加载/校验函数。
//
// 实现按域放在 internal 下，本包只做类型别名与函数转发，外部调用点
// （runtime、modules、management、cmd…）看到的 API 与重构前一致：
//
//	internal/model    运行期类型、常量、编译期路径基址、配置快照
//	internal/schema   配置文件的 JSON 结构与 JSONC 解码
//	internal/source   http.include 展开与 MIME 表读取
//	internal/paths    相对路径解析、候选树约束
//	internal/acme     acme 段：默认值、校验、http-01 告警、写回
//	internal/loader   schema → 运行期转换、默认值、加载/重载入口
//	internal/validate check 与 reload 的完整校验（含站点文件）
//	internal/sitefile conf.d 站点文件的生成、解析、补丁与快照
//	internal/scan     监听端口与证书声明扫描
package config

import (
	"fast-https/config/internal/loader"
	"fast-https/config/internal/model"
)

<<<<<<< HEAD
const (
	ZIP_NONE    = 0
	ZIP_GZIP    = 1
	ZIP_BR      = 2
	ZIP_GZIP_BR = 10

	Host        = 100
	XRealIp     = 101
	XForwardFor = 102
)

/*
// path type
*/
const (
	LOCAL       = 0
	PROXY_HTTP  = 1
	PROXY_HTTPS = 2
	PROXY_TCP   = 3
	REWRITE     = 4

	DEVMOD = 10
)

// ---------- 配置类型 ----------
// json 标签即配置文件键名；历史拼写（如 http.blaklist）原样保留以兼容存量配置。

type Header struct {
	HeaderKey   string `json:"HeaderKey"`
	HeaderValue string `json:"HeaderValue"`
}

type Cache struct {
	Path    string   `json:"path"`
	Valid   []string `json:"valid"`
	Key     string   `json:"key"`
	Methods []string `json:"methods"` // 允许读写的请求方法，留空等价于 GET 与 HEAD
	MaxSize int      `json:"max_size"`
}

// IsZero 报告这个缓存配置是否等于「未配置」：没有 path 就没有缓存目录，
// 此时删掉 proxy_cache 键。
func (c Cache) IsZero() bool {
	return strings.TrimSpace(c.Path) == "" && len(c.Valid) == 0 &&
		strings.TrimSpace(c.Key) == "" && len(c.Methods) == 0 && c.MaxSize == 0
}

type PathAuth struct {
	AuthType string `json:"type"`
	User     string `json:"user"`
	Pswd     string `json:"pswd"`
	// Realm 是 401 响应里 WWW-Authenticate 的 realm，留空时用站点名。
	Realm string `json:"realm"`
}

// IsZero 报告这个 auth 是否等于「未配置」：四个字段全空。
// 全空时 site update 删掉 auth 键，等于关闭该 location 的 Basic 认证。
func (a PathAuth) IsZero() bool {
	return a == PathAuth{}
}

type PathLimit struct {
	Size    int  `json:"mem"`
	Rate    int  `json:"rate"`
	Burst   int  `json:"burst"`
	Nodelay bool `json:"nodelay"`
}

// IsZero 报告这个 limit 是否等于「未配置」。全零时 site update 会删掉
// limit 键而不是写一个 `"limit": {}`——后者会被校验当成配了限流但全是 0。
func (l PathLimit) IsZero() bool {
	return l == PathLimit{}
}

type ServerLimit struct {
	MaxBodySize   int `json:"max_body_size"`
	MaxHeaderSize int `json:"max_header_size"`
	Rate          int `json:"limit"`
	Burst         int `json:"burst"`
}

type Try struct {
	Uri   string   `json:"uri"`
	Files []string `json:"file"`
	Next  string   `json:"next"`
}

// 静态根符号链接策略。默认 check-at-load：运行时零开销，配置者必须显式清理。
const (
	SymlinkPolicyAllow       = "allow"
	SymlinkPolicyReject      = "reject"
	SymlinkPolicyCheckAtLoad = "check-at-load"
)

// ForwardedFor 控制代理追加 X-Forwarded-For 的策略。
// TrustedProxies 为空时一律不信任客户端自带的链路。
type ForwardedFor struct {
	MaxHops        int
	TrustedProxies []string
}

// Compress 是压缩协商的附加约束。
type Compress struct {
	// MinLength 大于 0 时，小于该字节数的响应不压缩。
	MinLength int
	// SkipTypes 是需要跳过压缩的扩展名列表（含点，比较时忽略大小写）。
	SkipTypes []string
}

// DefaultCompressSkipTypes 是默认跳过的已压缩类型。
// 这些格式本身已压缩，再压一次只会浪费 CPU 并可能略微变大。
var DefaultCompressSkipTypes = []string{
	".jpg", ".jpeg", ".png", ".gif", ".webp", ".avif",
	".zip", ".gz", ".br", ".7z", ".rar", ".zst",
	".woff", ".woff2", ".mp4", ".webm", ".mov",
}

type Path struct {
	PathName       string
	PathType       uint16
	Zip            uint16
	Root           string
	Index          []string
	Rewrite        string
	Trys           []Try
	ProxyData      string
	ProxySetHeader []Header
	AppFireWall    []string
	ProxyCache     Cache
	Limit          PathLimit
	Auth           PathAuth
	ErrorNotFound  string
	ErrorProxy     string
	AllowMethods   []string
	SymlinkPolicy  string
	PreserveHost   bool
	ForwardedFor   ForwardedFor
	Compress       Compress
}

type Server struct {
	Listen string

	ServerName        string
	SSLCertificate    string
	SSLCertificateKey string
	Path              []Path
}

// ServerNames 把 server_name 按空白分割成域名列表（nginx 风格多域名写法：
// "a.example b.example"）。单域名配置返回单元素切片，行为与之前一致。
// 返回的每个域名已 TrimSpace，空段被丢弃。
func (s Server) ServerNames() []string {
	return strings.Fields(s.ServerName)
}

// PrimaryServerName 返回第一个域名（主域名），用于证书文件名、ACME 申请、
// 日志展示等需要单值的场景。空 server_name 返回空串。
func (s Server) PrimaryServerName() string {
	names := s.ServerNames()
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

type Engine struct {
	IsMaster     bool
	Id           int
	RegisterPort int    // master uses, default 9099
	SlaveIp      string // slave uses
	SlavePort    int    // slave uses
}

// WAFConfig 是全局应用防火墙（GuardianWAF）的最小配置。
// 不配置 waf 块且无任何 location 配置 appfirewall 时不构建引擎（零开销）。
type WAFConfig struct {
	// Mode 引擎模式：enforce（默认，命中阻断）、monitor（只记录不阻断）、
	// disabled（等价于不启用）。
	Mode string `json:"mode"`
}

// Fast_Https 是运行期配置快照。schema 里的预留字段（pid、engine）保留以
// 兼容存量配置；nginx 风格的调优字段（autoindex、sendfile、tcp_nopush 等）
// 从未被任何模块读取，已删除。
type Fast_Https struct {
	Pid     string
	LogRoot string

	Servers      []Server
	ServerEngine Engine
	Limit        ServerLimit
	BlackList    []string
	LogFormat    []string
	Include      []string
	DefaultType  string
	Waf          *WAFConfig
	Acme         *AcmeConfig
	Security     *SecurityConfig
	TLS          *TLSConfig
}

// 运行时配置快照。reload 校验通过后整体替换快照，读取端要么看到完整的
// 旧配置、要么看到完整的新配置，失败时旧快照保持不动。
// （架构收敛计划阶段 4b：消除对进程级全局配置的无同步读写。）
var (
	currentConfig atomic.Pointer[Fast_Https]
	currentMIME   atomic.Pointer[map[string]string]
)

func init() {
	currentConfig.Store(&Fast_Https{})
	emptyMIME := map[string]string{}
	currentMIME.Store(&emptyMIME)
}

=======
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
// Current 返回当前生效的配置快照。尚未加载配置时是零值快照。
func Current() *Fast_Https { return model.Current() }

// MIME 返回当前生效的 MIME 表。表在发布后不再修改，读取方无需加锁。
func MIME() map[string]string { return model.MIME() }

// Store 替换配置快照。加载入口在校验全部通过后调用；
// 导出是为了测试能够保存与恢复快照。
func Store(cfg *Fast_Https, mime map[string]string) { model.Store(cfg, mime) }

// Init 加载编译期基址上的主配置文件。
func Init() error { return loader.Init() }

// LoadFile 读取一份配置与 MIME 表，然后整体替换配置快照。
// 任何一步失败都不改动现有快照，读取方不会看到清空或半成品。
func LoadFile(path string) error { return loader.LoadFile(path) }

// Reload 重新加载编译期基址上的主配置。
func Reload() error { return loader.Reload() }

// ReloadFile 先校验再加载，校验或加载失败都保留原快照。
func ReloadFile(path string) error { return loader.ReloadFile(path) }
