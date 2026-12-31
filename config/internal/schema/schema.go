// Package schema 是配置文件的 JSON 结构：文件键名与运行期结构在这里解耦，
// 解析结果由 loader 转成运行期配置。listen 的 flex 类型也在这里，
// 让主配置与站点文件对 listen 的写法保持一致。
package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"fast-https/config/internal/model"
	"fast-https/infra/jsonc"
)

// Unmarshal 解析配置文件。格式是 infra/jsonc 支持的 JSONC：允许
// // 与 /* */ 注释、尾随逗号，解析结果与纯 JSON 完全一致。
func Unmarshal(data []byte, v any) error {
	return jsonc.Unmarshal(data, v)
}

// FlexString 兼容 "listen": 8080（数字）与 "listen": "8080"（字符串）两种写法。
type FlexString string

func (s *FlexString) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var v string
		if err := json.Unmarshal(trimmed, &v); err != nil {
			return err
		}
		*s = FlexString(v)
		return nil
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&num); err != nil {
		return err
	}
	v, err := strconv.ParseInt(num.String(), 10, 64)
	if err != nil {
		return fmt.Errorf("listen must be an integer or string, got %s", num.String())
	}
	*s = FlexString(strconv.FormatInt(v, 10))
	return nil
}

// FlexList 兼容 "listen": 8080、"listen": "8080" 与
// "listen": ["80", "443 ssl h2"]：一个 server 块可以同时监听多个端口。
// 加载阶段会把多监听展开成多个运行期 server 块（同 server_name、同 location、
// 同证书），端口监听与路由表因此不需要知道"一个块多个监听"这件事。
type FlexList []string

func (l *FlexList) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		list := make(FlexList, 0, len(items))
		for _, item := range items {
			var one FlexString
			if err := one.UnmarshalJSON(item); err != nil {
				return err
			}
			list = append(list, string(one))
		}
		*l = list
		return nil
	}
	var one FlexString
	if err := one.UnmarshalJSON(trimmed); err != nil {
		return err
	}
	*l = FlexList{string(one)}
	return nil
}

// ProxyPassList 兼容 "proxy_pass": "http://10.0.0.1:8080" 与
// "proxy_pass": ["http://10.0.0.1:8080", "http://10.0.0.2:8080"]。
// 单个字符串的配置与以前完全一样。
type ProxyPassList []string

func (l *ProxyPassList) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*l = nil
		return nil
	}
	if trimmed[0] == '[' {
		var items []string
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return err
		}
		*l = ProxyPassList(items)
		return nil
	}
	var one string
	if err := json.Unmarshal(trimmed, &one); err != nil {
		return err
	}
	if strings.TrimSpace(one) == "" {
		*l = nil
		return nil
	}
	*l = ProxyPassList{one}
	return nil
}

func (l ProxyPassList) MarshalJSON() ([]byte, error) {
	if len(l) == 1 {
		return json.Marshal(l[0])
	}
	return json.Marshal([]string(l))
}

// First 取首个上游地址。多节点的协议和 URI 在 validate 中统一校验。
func (l ProxyPassList) First() string {
	if len(l) == 0 {
		return ""
	}
	return strings.TrimSpace(l[0])
}

// MarshalJSON 单个监听按标量输出（纯端口写数字），既有配置与 site show 的
// 写法保持不变；多个监听才写成数组。
func (l FlexList) MarshalJSON() ([]byte, error) {
	if len(l) == 1 {
		return json.Marshal(listenValue(l[0]))
	}
	values := make([]any, 0, len(l))
	for _, item := range l {
		values = append(values, listenValue(item))
	}
	return json.Marshal(values)
}

// listenValue 纯数字监听写成 JSON 数字，带 "ssl"/"h2" 时保持字符串。
func listenValue(listen string) any {
	if port, err := strconv.Atoi(strings.TrimSpace(listen)); err == nil {
		return port
	}
	return listen
}

// ListenPort 从 listen 写法里取端口号，取不到返回 0。
// 写法形如 "80"、"443 ssl h2"、":8080"，端口必须是第一段。
func ListenPort(listen string) int {
	fields := strings.Fields(strings.TrimSpace(listen))
	if len(fields) == 0 {
		return 0
	}
	port, err := strconv.Atoi(strings.TrimPrefix(fields[0], ":"))
	if err != nil {
		return 0
	}
	return port
}

type Path struct {
	URL            string          `json:"url"`
	Type           string          `json:"type"`
	Root           string          `json:"root"`
	SymlinkPolicy  string          `json:"symlink_policy,omitempty"`
	Index          []string        `json:"index"`
	Rewrite        string          `json:"rewrite"`
	RewriteStatus  int             `json:"rewrite_status,omitempty"`
	RewriteMode    string          `json:"rewrite_mode,omitempty"`
	ProxyPass           ProxyPassList          `json:"proxy_pass"`
	ProxySetHeader      []model.Header         `json:"proxy_set_header"`
	ProxySSL            model.ProxySSL         `json:"proxy_ssl"`
	ProxyUpstream       model.ProxyUpstream    `json:"proxy_upstream"`
	HealthCheck         model.ProxyHealthCheck `json:"health_check"`
	ProxyConnectTimeout int                    `json:"proxy_connect_timeout,omitempty"`
	ProxyReadTimeout    int                    `json:"proxy_read_timeout,omitempty"`
	ProxySendTimeout    int                    `json:"proxy_send_timeout,omitempty"`
	ProxyBuffering      *bool                  `json:"proxy_buffering,omitempty"`
	AppFireWall         []string               `json:"appfirewall"`
	ProxyCache     CacheRef        `json:"proxy_cache"`
	Limit          model.PathLimit `json:"limit"`
	Auth           model.PathAuth  `json:"auth"`
	ErrorPage      ErrorPage       `json:"error_page"`
	Zip            []string        `json:"zip"`
	// ZipMinLength 是压缩阈值（字节），0 表示不限制；小于该值的文件不压缩。
	ZipMinLength int `json:"zip_min_length"`
	// ZipSkipTypes 是跳过压缩的 MIME 类型；留空使用内置的已压缩类型清单，非空整体替换。
	ZipSkipTypes []string    `json:"zip_skip_types"`
	Try          []model.Try `json:"try"`
	AllowMethods []string    `json:"allow_methods"`
}

type ErrorPage struct {
	NotFound string `json:"not_found"`
	Proxy    string `json:"proxy"`
}

type Server struct {
	Listen            FlexList `json:"listen"`
	ServerName        string   `json:"server_name"`
	SSLCertificate    string   `json:"ssl_certificate"`
	SSLCertificateKey string   `json:"ssl_certificate_key"`
	Locations         []Path   `json:"location"`
}

type Engine struct {
	IsMaster     bool   `json:"is_master"`
	ID           int    `json:"id"`
	RegisterPort int    `json:"register_port"`
	SlaveIP      string `json:"slave_ip"`
	SlavePort    int    `json:"slave_port"`
}

type HTTP struct {
	Include     []string          `json:"include"`
	DefaultType string            `json:"default_type"`
	Limit       model.ServerLimit `json:"servers_limit"`
	BlackList   []string          `json:"blaklist"` // 历史拼写，配置兼容
	LogFormat   []string          `json:"log_format"`
	Servers     []Server          `json:"server"`
}

type Config struct {
	Pid      string                `json:"pid"`
	LogRoot  string                `json:"log_root"`
	Engine   Engine                `json:"engine"`
	Cache    []CacheZone           `json:"cache"`
	WAF      *model.WAFConfig      `json:"waf"`
	Acme     *model.AcmeConfig     `json:"acme"`
	Security *model.SecurityConfig `json:"security"`
	TLS      TLS                   `json:"tls"`
	Proxy    Proxy                 `json:"proxy"`
	HTTP     HTTP                  `json:"http"`
}

// CacheZone 是主配置 cache 段的元素。
type CacheZone struct {
	Name    string   `json:"name"`
	Path    string   `json:"path"`
	Valid   []string `json:"valid"`
	MaxSize int      `json:"max_size"`
}

// CacheRef 是 location 上的负责任引用：只接受缓存区名。
// 旧写法（对象形式的 path/valid/key）在解析期就报错，避免把整块目录配置
// 悄悄留在站点文件里，与主配置的缓存区定义并存。
type CacheRef string

func (r *CacheRef) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return fmt.Errorf("proxy_cache 现在只接受缓存区名；目录、容量与有效期请移到主配置的 cache 段")
	}
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*r = ""
		return nil
	}
	var v string
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return fmt.Errorf("proxy_cache 必须是缓存区名（字符串）：%w", err)
	}
	*r = CacheRef(strings.TrimSpace(v))
	return nil
}

// Proxy 是全局代理策略段：可信代理、X-Forwarded-For 链长上限与 Host 透传。
type Proxy struct {
	TrustedProxies    []string     `json:"trusted_proxies"`
	RealIPHeader      string       `json:"real_ip_header,omitempty"`
	SetRealIPFrom     []string     `json:"set_real_ip_from,omitempty"`
	ForwardedFor      ForwardedFor `json:"forwarded_for"`
	PreserveHost      *bool        `json:"preserve_host"`
	UpstreamTimeout   int          `json:"upstream_timeout"`
	TunnelIdleTimeout int          `json:"tunnel_idle_timeout"`
}

// ForwardedFor 是 X-Forwarded-For 链的配置。max_hops 为 0 表示不限制。
type ForwardedFor struct {
	MaxHops int `json:"max_hops"`
}

// TLS 是全局 TLS 段。default_certificate 只在 SNI 未命中任何站点证书时
// 兜底，不改变按域名选证书的行为；ssl_protocols / ssl_ciphers 控制 TLS 版本与密码套件。
type TLS struct {
	DefaultCertificate Certificate `json:"default_certificate"`
	SSLProtocols       []string    `json:"ssl_protocols,omitempty"`
	SSLCiphers         []string    `json:"ssl_ciphers,omitempty"`
}

// Certificate 是一对证书文件路径。
type Certificate struct {
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
}
