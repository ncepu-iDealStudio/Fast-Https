package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

// redactedConfigSnapshot 是用于生成运行时有效配置摘要（config_sha256）的脱敏规范化投影。
//
// 脱敏边界：
//   - 排除 Basic Auth 用户名与密码明文（仅保留是否启用、认证类型与 Realm）；
//   - 排除 ACME 账号邮箱、EAB KeyID 与 HMAC 密钥（仅保留开关、挑战方式、CA 名称与是否配置 EAB）；
//   - 排除证书与私钥文件内容及路径敏感细节（仅保留是否配置证书/密钥与 TLS 协议/密码套件策略）；
//   - 对 proxy_set_header 中敏感请求头（Authorization/Cookie/Token/Secret/Key/Password 等）的值统一脱敏；
//   - 不包含运行时控制面内存 overlay（如 safe.AddBlacklist 运行时临时黑名单）。
//
// 可识别变更范围：
//   - 监听端口、虚拟主机、location 路由/类型/代理上游/缓存/改写/方法限制/限流/WAF 规则集；
//   - 全局 WAF 模式/阈值/检测器/倍率/排除规则、安全响应头与 Host 校验、代理可信网段与超时、TLS 协议与套件、日志与限流参数。
type redactedConfigSnapshot struct {
	Schema      string                  `json:"schema"`
	LogRoot     string                  `json:"log_root,omitempty"`
	DefaultType string                  `json:"default_type,omitempty"`
	LogFormat   []string                `json:"log_format,omitempty"`
	Limit       ServerLimit             `json:"limit"`
	BlackList   []string                `json:"blacklist,omitempty"`
	Cache       []CacheZone             `json:"cache,omitempty"`
	WAF         *redactedWAFConfig      `json:"waf,omitempty"`
	Security    *SecurityConfig         `json:"security,omitempty"`
	TLS         redactedTLSConfig       `json:"tls"`
	Proxy       redactedProxyConfig     `json:"proxy"`
	ACME        *redactedACMEConfig     `json:"acme,omitempty"`
	Servers     []redactedServerSnapshot `json:"servers,omitempty"`
}

type redactedWAFConfig struct {
	Mode           string             `json:"mode"`
	BlockThreshold int                `json:"block_threshold"`
	LogThreshold   int                `json:"log_threshold"`
	Detectors      []string           `json:"detectors,omitempty"`
	Multipliers    map[string]float64 `json:"multipliers,omitempty"`
	Exclusions     []WAFExclusion     `json:"exclusions,omitempty"`
}

type redactedTLSConfig struct {
	HasDefaultCertificate bool     `json:"has_default_certificate"`
	SSLProtocols          []string `json:"ssl_protocols,omitempty"`
	SSLCiphers            []string `json:"ssl_ciphers,omitempty"`
}

type redactedProxyConfig struct {
	TrustedProxies      []string `json:"trusted_proxies,omitempty"`
	RealIPHeader        string   `json:"real_ip_header,omitempty"`
	SetRealIPFrom       []string `json:"set_real_ip_from,omitempty"`
	ForwardedForMaxHops int      `json:"forwarded_for_max_hops,omitempty"`
	PreserveHost        bool     `json:"preserve_host"`
	UpstreamTimeout     int      `json:"upstream_timeout,omitempty"`
	TunnelIdleTimeout   int      `json:"tunnel_idle_timeout,omitempty"`
}

type redactedACMECA struct {
	Name      string `json:"name,omitempty"`
	Directory string `json:"directory,omitempty"`
	HasEAB    bool   `json:"has_eab"`
}

type redactedACMEConfig struct {
	Enabled            bool             `json:"enabled"`
	Staging            bool             `json:"staging"`
	Challenge          []string         `json:"challenge,omitempty"`
	RenewBeforeDays    int              `json:"renew_before_days,omitempty"`
	FallbackSelfSigned bool             `json:"fallback_self_signed"`
	CAs                []redactedACMECA `json:"cas,omitempty"`
}

type redactedServerSnapshot struct {
	Listen     string                 `json:"listen"`
	ServerName string                 `json:"server_name,omitempty"`
	HasSSL     bool                   `json:"has_ssl"`
	Paths      []redactedPathSnapshot `json:"paths,omitempty"`
}

type redactedPathSnapshot struct {
	PathName       string           `json:"path_name"`
	PathType       uint16           `json:"path_type"`
	Zip            uint16           `json:"zip,omitempty"`
	ZipMinLength   int              `json:"zip_min_length,omitempty"`
	ZipSkipTypes   []string         `json:"zip_skip_types,omitempty"`
	Root           string           `json:"root,omitempty"`
	SymlinkPolicy  string           `json:"symlink_policy"`
	Index          []string         `json:"index,omitempty"`
	Rewrite        string           `json:"rewrite,omitempty"`
	RewriteStatus  int              `json:"rewrite_status,omitempty"`
	RewriteMode    string           `json:"rewrite_mode,omitempty"`
	Trys           []Try            `json:"trys,omitempty"`
	ProxyData      string           `json:"proxy_data,omitempty"`
	ProxyPeers     []string         `json:"proxy_peers,omitempty"`
	ProxyPassPath  string           `json:"proxy_pass_path,omitempty"`
	ProxySetHeader []Header         `json:"proxy_set_header,omitempty"`
	ProxySSL       redactedProxySSL `json:"proxy_ssl"`
	ProxyUpstream          ProxyUpstream    `json:"proxy_upstream"`
	HealthCheck            ProxyHealthCheck `json:"health_check"`
	ProxyConnectTimeout    int              `json:"proxy_connect_timeout,omitempty"`
	ProxyReadTimeout       int              `json:"proxy_read_timeout,omitempty"`
	ProxySendTimeout       int              `json:"proxy_send_timeout,omitempty"`
	ProxyBufferingDisabled bool             `json:"proxy_buffering_disabled,omitempty"`
	AppFireWall            []string         `json:"appfirewall,omitempty"`
	ProxyCache     string           `json:"proxy_cache,omitempty"`
	Limit          PathLimit        `json:"limit"`
	AuthEnabled    bool             `json:"auth_enabled"`
	AuthType       string           `json:"auth_type,omitempty"`
	AuthRealm      string           `json:"auth_realm,omitempty"`
	ErrorNotFound  string           `json:"error_not_found,omitempty"`
	ErrorProxy     string           `json:"error_proxy,omitempty"`
	AllowMethods   []string         `json:"allow_methods,omitempty"`
}

type redactedProxySSL struct {
	HasCustomCA        bool   `json:"has_custom_ca,omitempty"`
	ServerName         string `json:"server_name,omitempty"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify,omitempty"`
}

// CanonicalRedactedConfig 返回脱敏且规范化后的有效配置 JSON 表示，绝不读取磁盘文件。
func CanonicalRedactedConfig(cfg *Fast_Https) ([]byte, error) {
	if cfg == nil {
		cfg = &Fast_Https{}
	}
	snap := redactedConfigSnapshot{
		Schema:      "fast-https-effective-config-v1",
		LogRoot:     strings.TrimSpace(cfg.LogRoot),
		DefaultType: strings.TrimSpace(cfg.DefaultType),
		LogFormat:   cloneSlice(cfg.LogFormat),
		Limit:       cfg.Limit,
		BlackList:   sortedTrimmed(cfg.BlackList),
		Cache:       cloneCacheZones(cfg.Cache),
		Security:    cfg.Security,
		TLS: redactedTLSConfig{
			HasDefaultCertificate: cfg.TLS.HasDefaultCertificate(),
			SSLProtocols:          sortedTrimmed(cfg.TLS.SSLProtocols),
			SSLCiphers:            sortedTrimmed(cfg.TLS.SSLCiphers),
		},
		Proxy: redactedProxyConfig{
			TrustedProxies:      sortedTrimmed(cfg.Proxy.TrustedProxies),
			RealIPHeader:        strings.TrimSpace(cfg.Proxy.RealIPHeader),
			SetRealIPFrom:       sortedTrimmed(cfg.Proxy.SetRealIPFrom),
			ForwardedForMaxHops: cfg.Proxy.ForwardedForMaxHops,
			PreserveHost:        cfg.Proxy.PreserveHost,
			UpstreamTimeout:     cfg.Proxy.UpstreamTimeout,
			TunnelIdleTimeout:   cfg.Proxy.TunnelIdleTimeout,
		},
	}

	if cfg.Waf != nil {
		excls := make([]WAFExclusion, 0, len(cfg.Waf.Exclusions))
		for _, ex := range cfg.Waf.Exclusions {
			excls = append(excls, WAFExclusion{
				Path:      strings.TrimSpace(ex.Path),
				Detectors: sortedTrimmed(ex.Detectors),
				Reason:    strings.TrimSpace(ex.Reason),
			})
		}
		sort.Slice(excls, func(i, j int) bool {
			if excls[i].Path != excls[j].Path {
				return excls[i].Path < excls[j].Path
			}
			return strings.Join(excls[i].Detectors, ",") < strings.Join(excls[j].Detectors, ",")
		})
		mode := strings.ToLower(strings.TrimSpace(cfg.Waf.Mode))
		if mode == "" {
			mode = "enforce"
		}
		snap.WAF = &redactedWAFConfig{
			Mode:           mode,
			BlockThreshold: cfg.Waf.BlockThreshold,
			LogThreshold:   cfg.Waf.LogThreshold,
			Detectors:      sortedTrimmed(cfg.Waf.Detectors),
			Multipliers:    cfg.Waf.Multipliers,
			Exclusions:     excls,
		}
	}

	if cfg.Acme != nil {
		cas := make([]redactedACMECA, 0, len(cfg.Acme.CAs))
		for _, ca := range cfg.Acme.CAs {
			cas = append(cas, redactedACMECA{
				Name:      strings.TrimSpace(ca.Name),
				Directory: strings.TrimSpace(ca.Directory),
				HasEAB:    strings.TrimSpace(ca.EABKid) != "" || strings.TrimSpace(ca.EABHmacKey) != "",
			})
		}
		snap.ACME = &redactedACMEConfig{
			Enabled:            cfg.Acme.Enabled,
			Staging:            cfg.Acme.Staging,
			Challenge:          sortedTrimmed(cfg.Acme.Challenge),
			RenewBeforeDays:    cfg.Acme.RenewBeforeDays,
			FallbackSelfSigned: cfg.Acme.FallbackSelfSignedEnabled(),
			CAs:                cas,
		}
	}

	if len(cfg.Servers) > 0 {
		snap.Servers = make([]redactedServerSnapshot, 0, len(cfg.Servers))
		for _, srv := range cfg.Servers {
			rs := redactedServerSnapshot{
				Listen:     strings.TrimSpace(srv.Listen),
				ServerName: strings.Join(srv.ServerNames(), " "),
				HasSSL:     strings.TrimSpace(srv.SSLCertificate) != "" || strings.TrimSpace(srv.SSLCertificateKey) != "",
			}
			if len(srv.Path) > 0 {
				rs.Paths = make([]redactedPathSnapshot, 0, len(srv.Path))
				for _, p := range srv.Path {
					rs.Paths = append(rs.Paths, redactedPathSnapshot{
						PathName:       p.PathName,
						PathType:       p.PathType,
						Zip:            p.Zip,
						ZipMinLength:   p.ZipMinLength,
						ZipSkipTypes:   sortedTrimmed(p.ZipSkipTypes),
						Root:           p.Root,
						SymlinkPolicy:  NormalizeSymlinkPolicy(p.SymlinkPolicy),
						Index:          cloneSlice(p.Index),
						Rewrite:        p.Rewrite,
						RewriteStatus:  p.RewriteStatus,
						RewriteMode:    strings.ToLower(strings.TrimSpace(p.RewriteMode)),
						Trys:           p.Trys,
						ProxyData:      p.ProxyData,
						ProxyPeers:     cloneSlice(p.ProxyPeers),
						ProxyPassPath:  p.ProxyPassPath,
						ProxySetHeader: redactProxyHeaders(p.ProxySetHeader),
						ProxySSL: redactedProxySSL{
							HasCustomCA:        strings.TrimSpace(p.ProxySSL.CA) != "",
							ServerName:         strings.TrimSpace(p.ProxySSL.ServerName),
							InsecureSkipVerify: p.ProxySSL.InsecureSkipVerify,
						},
						ProxyUpstream:          p.ProxyUpstream,
						HealthCheck:            p.HealthCheck,
						ProxyConnectTimeout:    p.ProxyConnectTimeout,
						ProxyReadTimeout:       p.ProxyReadTimeout,
						ProxySendTimeout:       p.ProxySendTimeout,
						ProxyBufferingDisabled: p.ProxyBufferingDisabled,
						AppFireWall:            sortedTrimmed(p.AppFireWall),
						ProxyCache:    p.ProxyCache,
						Limit:         p.Limit,
						AuthEnabled:   !p.Auth.IsZero(),
						AuthType:      strings.TrimSpace(p.Auth.AuthType),
						AuthRealm:     strings.TrimSpace(p.Auth.Realm),
						ErrorNotFound: p.ErrorNotFound,
						ErrorProxy:    p.ErrorProxy,
						AllowMethods:  sortedUpper(p.AllowMethods),
					})
				}
			}
			snap.Servers = append(snap.Servers, rs)
		}
	}

	return json.Marshal(snap)
}

// EffectiveConfigSHA256 计算脱敏规范化有效配置的 SHA-256 十六进制摘要（64 位小写 hex）。
func EffectiveConfigSHA256(cfg *Fast_Https) string {
	raw, err := CanonicalRedactedConfig(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func cloneSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func sortedTrimmed(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

func sortedUpper(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if t := strings.ToUpper(strings.TrimSpace(s)); t != "" {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

func cloneCacheZones(in []CacheZone) []CacheZone {
	if len(in) == 0 {
		return nil
	}
	out := make([]CacheZone, len(in))
	copy(out, in)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func redactProxyHeaders(in []Header) []Header {
	if len(in) == 0 {
		return nil
	}
	out := make([]Header, 0, len(in))
	for _, h := range in {
		val := h.HeaderValue
		if isSensitiveHeaderKey(h.HeaderKey) {
			val = "[REDACTED]"
		}
		out = append(out, Header{HeaderKey: h.HeaderKey, HeaderValue: val})
	}
	return out
}

func isSensitiveHeaderKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, marker := range []string{"authorization", "cookie", "token", "secret", "password", "passwd", "api-key", "apikey"} {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}
