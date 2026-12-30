// Package model 定义运行期配置模型：类型、常量、编译期路径基址与配置快照。
// 本包不读文件、不校验，只被 config 内部其他包与外部读取方使用。
package model

import (
	"crypto/tls"
	"net"
	"net/netip"
	"strings"
	"time"
)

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

// CacheZone 是主配置 cache 段里的一个缓存区：目录、容量与有效期只在这里
// 定义一次，站点通过名字引用。对齐 nginx 的 proxy_cache_path + proxy_cache。
type CacheZone struct {
	Name    string   `json:"name"`
	Path    string   `json:"path"`
	Valid   []string `json:"valid"`
	MaxSize int      `json:"max_size"`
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
	// 超时单位为秒，0 表示用默认值（读 30s、写 30s、body 每轮 1s、优雅停机 5s）。
	ReadTimeout     int `json:"read_timeout"`
	WriteTimeout    int `json:"write_timeout"`
	BodyTimeout     int `json:"body_timeout"`
	ShutdownTimeout int `json:"shutdown_timeout,omitempty"`
	Rate            int `json:"limit"`
	Burst           int `json:"burst"`
}

// ShutdownTimeoutDuration 返回优雅停机等待在途连接的超时时间；未配置时默认 5s（RT-067）。
func (l ServerLimit) ShutdownTimeoutDuration() time.Duration {
	if l.ShutdownTimeout <= 0 {
		return 5 * time.Second
	}
	return time.Duration(l.ShutdownTimeout) * time.Second
}

// ReadTimeoutDuration 返回请求头读取超时；未配置时用默认值。
func (l ServerLimit) ReadTimeoutDuration() time.Duration {
	return timeoutDuration(l.ReadTimeout, DEFAULT_READ_TIMEOUT)
}

// WriteTimeoutDuration 返回响应写出超时；未配置时用默认值。
func (l ServerLimit) WriteTimeoutDuration() time.Duration {
	return timeoutDuration(l.WriteTimeout, DEFAULT_WRITE_TIMEOUT)
}

// BodyTimeoutDuration 返回读取 body 时单次读的超时；未配置时用默认值。
func (l ServerLimit) BodyTimeoutDuration() time.Duration {
	return timeoutDuration(l.BodyTimeout, DEFAULT_BODY_TIMEOUT)
}

func timeoutDuration(seconds, fallback int) time.Duration {
	if seconds <= 0 {
		seconds = fallback
	}
	return time.Duration(seconds) * time.Second
}

type Try struct {
	Uri   string   `json:"uri"`
	Files []string `json:"file"`
	Next  string   `json:"next"`
}

// ProxyUpstream 配置多上游负载均衡策略与被动熔断（P2-1/P2-2）。
type ProxyUpstream struct {
	Policy      string `json:"policy,omitempty"`       // round_robin / weighted_rr / least_conn / ip_hash
	Weights     []int  `json:"weights,omitempty"`      // 各上游权重，默认 1
	MaxFails    int    `json:"max_fails,omitempty"`    // 连续失败阈值，0 表示关闭被动熔断
	FailTimeout int    `json:"fail_timeout,omitempty"` // 熔断冷却秒数，默认 10s
}

func (u ProxyUpstream) IsZero() bool {
	return strings.TrimSpace(u.Policy) == "" && len(u.Weights) == 0 && u.MaxFails == 0 && u.FailTimeout == 0
}

// ProxyHealthCheck 配置反向代理上游的隔离主动健康检测。
// 默认关闭（Enabled=false）；开启后只发只读相对路径 GET，不改变选路与摘除名单，
// 也不计入业务流量、缓存或被动健康计数。
type ProxyHealthCheck struct {
	Enabled            bool   `json:"enabled,omitempty"`
	Path               string `json:"path,omitempty"`
	Host               string `json:"host,omitempty"`
	ExpectStatus       []int  `json:"expect_status,omitempty"`
	IntervalSec        int    `json:"interval_seconds,omitempty"`
	TimeoutMS          int    `json:"timeout_ms,omitempty"`
	UnhealthyThreshold int    `json:"unhealthy_threshold,omitempty"`
	HealthyThreshold   int    `json:"healthy_threshold,omitempty"`
}

// IsZero 报告是否完全未配置主动健康检查。
func (h ProxyHealthCheck) IsZero() bool {
	return !h.Enabled &&
		strings.TrimSpace(h.Path) == "" &&
		strings.TrimSpace(h.Host) == "" &&
		len(h.ExpectStatus) == 0 &&
		h.IntervalSec == 0 &&
		h.TimeoutMS == 0 &&
		h.UnhealthyThreshold == 0 &&
		h.HealthyThreshold == 0
}

// ProxySSL 配置反向代理连接 HTTPS 上游时的 TLS 校验策略。
// 零值代表默认开启严格校验（系统根 CA + 从 proxy_pass 拆出的主机名）。
type ProxySSL struct {
	CA                 string `json:"ca,omitempty"`
	ServerName         string `json:"server_name,omitempty"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify,omitempty"`
}

// IsEmpty 判断是否未显式配置任何上游 TLS 选项。
func (p ProxySSL) IsEmpty() bool {
	return strings.TrimSpace(p.CA) == "" &&
		strings.TrimSpace(p.ServerName) == "" &&
		!p.InsecureSkipVerify
}

type Path struct {
	PathName string
	PathType uint16
	Zip      uint16
	// ZipMinLength 是压缩阈值（字节），0 表示不限制。
	ZipMinLength int
	// ZipSkipTypes 是跳过压缩的 MIME 类型；空时用 static 包的内置清单。
	ZipSkipTypes []string
	Root         string
	// SymlinkPolicy 控制站点根下符号链接的处理方式，取值见 SYMLINK_* 常量。
	SymlinkPolicy string
	Index         []string
	Rewrite       string
	RewriteStatus int
	RewriteMode   string
	Trys          []Try
	ProxyData     string
	ProxyPeers    []string
	// ProxyPassPath 是 proxy_pass 里的 URI 部分（如 http://x/v1/ 的 /v1/）。
	// 非空时按 nginx 语义用它替换命中的 location 前缀；为空则原样转发请求路径。
	ProxyPassPath          string
	ProxySetHeader         []Header
	ProxySSL               ProxySSL
	ProxyUpstream          ProxyUpstream
	HealthCheck            ProxyHealthCheck
	ProxyConnectTimeout    int
	ProxyReadTimeout       int
	ProxySendTimeout       int
	ProxyBufferingDisabled bool
	AppFireWall            []string
	ProxyCache     string
	Limit          PathLimit
	Auth           PathAuth
	ErrorNotFound  string
	ErrorProxy     string
	AllowMethods   []string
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

// WAFExclusion 定义单条有作用域的误报排除规则：
// 仅对指定路径前缀跳过指定检测器，禁止隐式全局免检。
type WAFExclusion struct {
	Path      string   `json:"path"`
	Detectors []string `json:"detectors"`
	Reason    string   `json:"reason,omitempty"`
}

// WAFConfig 是全局应用防火墙（GuardianWAF）的配置。
// 不配置 waf 块且无任何 location 配置 appfirewall 时不构建引擎（零开销）。
type WAFConfig struct {
	// Mode 引擎模式：enforce（默认，命中阻断）、monitor（只记录不阻断）、
	// disabled（等价于不启用）。
	Mode string `json:"mode,omitempty"`
	// BlockThreshold 阻断评分阈值；0 表示使用默认值 50。
	BlockThreshold int `json:"block_threshold,omitempty"`
	// LogThreshold 记录评分阈值；0 表示使用默认值 25，需小于 BlockThreshold。
	LogThreshold int `json:"log_threshold,omitempty"`
	// Detectors 全局默认启用的检测器列表；留空时由 location 决定或启用全部检测器。
	Detectors []string `json:"detectors,omitempty"`
	// Multipliers 按检测器调整灵敏度倍率，范围 (0, 5.0]。
	Multipliers map[string]float64 `json:"multipliers,omitempty"`
	// Exclusions 有明确路径前缀与检测器作用域的误报排除规则。
	Exclusions []WAFExclusion `json:"exclusions,omitempty"`
}

// Fast_Https 是运行期配置快照。schema 里的预留字段（pid、engine）保留以
// 兼容存量配置；nginx 风格的调优字段（autoindex、sendfile、tcp_nopush 等）
// 从未被任何模块读取，已删除。
type Fast_Https struct {
	Pid     string
	LogRoot string

	Servers []Server
	// Cache 是主配置里的缓存区定义，站点只按名字引用。
	Cache        []CacheZone
	ServerEngine Engine
	Limit        ServerLimit
	BlackList    []string
	LogFormat    []string
	Include      []string
	DefaultType  string
	Waf          *WAFConfig
	Acme         *AcmeConfig
	Security     *SecurityConfig
	TLS          TLSConfig
	Proxy        Proxy
}

// CacheZoneByName 返回指定名字的缓存区。名字为空或未定义时返回 false。
func (c *Fast_Https) CacheZoneByName(name string) (CacheZone, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return CacheZone{}, false
	}
	for _, zone := range c.Cache {
		if zone.Name == name {
			return zone, true
		}
	}
	return CacheZone{}, false
}

// ForwardedForConfig 是 proxy.forwarded_for 段的原始配置。
type ForwardedForConfig struct {
	MaxHops int `json:"max_hops"`
}

// ProxyConfig 是顶层 proxy 段的原始写法，供命令行读写使用。
// PreserveHost 用指针区分「没写」（默认 true）与显式 false。
type ProxyConfig struct {
	TrustedProxies    []string           `json:"trusted_proxies"`
	RealIPHeader      string             `json:"real_ip_header,omitempty"`
	SetRealIPFrom     []string           `json:"set_real_ip_from,omitempty"`
	ForwardedFor      ForwardedForConfig `json:"forwarded_for"`
	PreserveHost      *bool              `json:"preserve_host"`
	UpstreamTimeout   int                `json:"upstream_timeout"`
	TunnelIdleTimeout int                `json:"tunnel_idle_timeout"`
}

// PreserveHostEnabled 报告是否透传客户端 Host。未配置时为 true。
func (p ProxyConfig) PreserveHostEnabled() bool {
	return p.PreserveHost == nil || *p.PreserveHost
}

// Proxy 是运行期代理策略。TrustedPrefixes 是 TrustedProxies 编译后的
// 网段列表，只在进程内使用，不参与 JSON 序列化。
type Proxy struct {
	TrustedProxies      []string
	RealIPHeader        string
	SetRealIPFrom       []string
	ForwardedForMaxHops int
	PreserveHost        bool
	UpstreamTimeout     int
	TunnelIdleTimeout   int
	TrustedPrefixes     []netip.Prefix
	RealIPPrefixes      []netip.Prefix
}

// EffectiveRealIPPrefixes 返回用于提取真实客户端 IP 的受信代理网段列表：
// 优先使用 set_real_ip_from；若显式配置了 real_ip_header 且未单设 set_real_ip_from，则复用 trusted_proxies。
func (p Proxy) EffectiveRealIPPrefixes() []netip.Prefix {
	if len(p.RealIPPrefixes) > 0 {
		return p.RealIPPrefixes
	}
	if strings.TrimSpace(p.RealIPHeader) != "" {
		return p.TrustedPrefixes
	}
	return nil
}

// EffectiveRealIPHeader 返回提取真实客户端 IP 所用的请求头名（未配置 set_real_ip_from/real_ip_header 时为空）。
func (p Proxy) EffectiveRealIPHeader() string {
	if len(p.EffectiveRealIPPrefixes()) == 0 {
		return ""
	}
	if h := strings.TrimSpace(p.RealIPHeader); h != "" {
		return h
	}
	return "X-Forwarded-For"
}

// IsRealIPTrusted 报告给定的 TCP 对端地址（可含端口）是否落在真实 IP 受信代理网段内。
func (p Proxy) IsRealIPTrusted(remoteAddr string) bool {
	prefixes := p.EffectiveRealIPPrefixes()
	if len(prefixes) == 0 || remoteAddr == "" {
		return false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	} else {
		host = strings.Trim(remoteAddr, "[]")
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// UpstreamTimeoutDuration 返回代理到上游的整体超时；未配置时为 20s。
func (p Proxy) UpstreamTimeoutDuration() time.Duration {
	if p.UpstreamTimeout <= 0 {
		return DEFAULT_UPSTREAM_TIMEOUT * time.Second
	}
	return time.Duration(p.UpstreamTimeout) * time.Second
}

// TunnelIdleTimeoutDuration 返回 websocket / tcp 隧道的空闲断开时间；
// 0 表示不启用（保持历史行为：一直保持连接）。
func (p Proxy) TunnelIdleTimeoutDuration() time.Duration {
	if p.TunnelIdleTimeout <= 0 {
		return 0
	}
	return time.Duration(p.TunnelIdleTimeout) * time.Second
}

// TLSConfig 是全局 TLS 段。DefaultCertificate 只在 SNI 未命中任何站点
// 证书时兜底；未配置时沿用历史行为（回落证书列表第一张）。
// SSLProtocols 与 SSLCiphers 用于合规场景限制 TLS 最低/最高版本与允许的密码套件（CFG-015）。
type TLSConfig struct {
	DefaultCertificate Certificate `json:"default_certificate"`
	SSLProtocols       []string    `json:"ssl_protocols,omitempty"`
	SSLCiphers         []string    `json:"ssl_ciphers,omitempty"`
}

// ParseTLSProtocol 把配置里的 TLS 协议名解析为 crypto/tls 版本常量。
// 仅允许安全版本 TLSv1.2 与 TLSv1.3，拒绝已弃用的 TLSv1.0/TLSv1.1/SSLv3。
func ParseTLSProtocol(name string) (uint16, bool) {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "TLSV1.2", "TLS1.2":
		return tls.VersionTLS12, true
	case "TLSV1.3", "TLS1.3":
		return tls.VersionTLS13, true
	default:
		return 0, false
	}
}

// ParseTLSCipherSuite 按 IANA 名称查找 Go 标准库认可的安全密码套件 ID。
func ParseTLSCipherSuite(name string) (uint16, bool) {
	target := strings.ToUpper(strings.TrimSpace(name))
	for _, suite := range tls.CipherSuites() {
		if strings.EqualFold(suite.Name, target) {
			return suite.ID, true
		}
	}
	return 0, false
}

// ApplyToTLSConfig 把配置的协议版本范围与密码套件应用到 *tls.Config。
// 未配置 ssl_protocols 时默认最低 TLS 1.2。
func (t TLSConfig) ApplyToTLSConfig(dst *tls.Config) {
	if dst == nil {
		return
	}
	minVer := uint16(tls.VersionTLS12)
	maxVer := uint16(0)
	if len(t.SSLProtocols) > 0 {
		minVer = 0
		for _, raw := range t.SSLProtocols {
			v, ok := ParseTLSProtocol(raw)
			if !ok {
				continue
			}
			if minVer == 0 || v < minVer {
				minVer = v
			}
			if v > maxVer {
				maxVer = v
			}
		}
		if minVer == 0 {
			minVer = tls.VersionTLS12
		}
	}
	dst.MinVersion = minVer
	dst.MaxVersion = maxVer

	if len(t.SSLCiphers) > 0 {
		suites := make([]uint16, 0, len(t.SSLCiphers))
		for _, raw := range t.SSLCiphers {
			if id, ok := ParseTLSCipherSuite(raw); ok {
				suites = append(suites, id)
			}
		}
		if len(suites) > 0 {
			dst.CipherSuites = suites
		}
	}
}

// Certificate 是一对证书文件路径。
type Certificate struct {
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
}

// HasDefaultCertificate 报告是否配置了兜底证书。
func (t TLSConfig) HasDefaultCertificate() bool {
	return strings.TrimSpace(t.DefaultCertificate.Certificate) != "" &&
		strings.TrimSpace(t.DefaultCertificate.Key) != ""
}

// Path 的符号链接策略取值。默认 check-at-load：加载/重载时站点根下出现
// 符号链接即拒绝；reject 在请求期把逃出站点根的链接按未找到处理；
// allow 保持历史行为。
const (
	SYMLINK_ALLOW         = "allow"
	SYMLINK_REJECT        = "reject"
	SYMLINK_CHECK_AT_LOAD = "check-at-load"
)

// NormalizeSymlinkPolicy 统一符号链接策略写法：空值按默认 check-at-load。
func NormalizeSymlinkPolicy(policy string) string {
	policy = strings.ToLower(strings.TrimSpace(policy))
	if policy == "" {
		return SYMLINK_CHECK_AT_LOAD
	}
	return policy
}

// ACMECA 是降级链中的一个 CA。ZeroSSL 这类 CA 要求账户绑定 EAB，
// EAB 缺失时该 CA 会被跳过，不做匿名注册尝试。
type ACMECA struct {
	Name       string `json:"name"`
	Directory  string `json:"directory"`
	EABKid     string `json:"eab_kid,omitempty"`
	EABHmacKey string `json:"eab_hmac_key,omitempty"`
}

// AcmeConfig 是顶层 acme 段。缺省时 enabled=false。
type AcmeConfig struct {
	Enabled   bool     `json:"enabled"`
	Email     string   `json:"email"`
	Staging   bool     `json:"staging"`
	Challenge []string `json:"challenge"`
	// RenewBeforeDays 证书到期前的续期提前量，0 表示用默认 30 天。
	RenewBeforeDays int `json:"renew_before_days"`
	// FallbackSelfSigned 用指针区分「没写」与「显式 false」：默认回落自签。
	FallbackSelfSigned *bool    `json:"fallback_self_signed"`
	Storage            string   `json:"storage"`
	CAs                []ACMECA `json:"cas"`
}

// FallbackSelfSignedEnabled 报告是否允许签发失败时继续用自签证书。
func (c *AcmeConfig) FallbackSelfSignedEnabled() bool {
	if c == nil || c.FallbackSelfSigned == nil {
		return true
	}
	return *c.FallbackSelfSigned
}

// Active 报告 acme 段是否启用。缺省段（nil）视为关闭。
func (c *AcmeConfig) Active() bool {
	return c != nil && c.Enabled
}

// UsesChallenge 报告配置的挑战列表是否可能落到指定挑战。
// auto 表示由进程按可用性排序，因此对任一挑战都返回真。
func (c *AcmeConfig) UsesChallenge(name string) bool {
	if c == nil {
		return false
	}
	for _, v := range c.Challenge {
		if v == name || v == ACMEChallengeAuto {
			return true
		}
	}
	return false
}
