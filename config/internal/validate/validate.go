// Package validate 是 check 与 reload 路径的完整校验：主配置、include 展开
// 与逐个 server 块。校验与解析共用 schema 包的结构，避免两套代码对配置
// 结构的理解各自漂移。
package validate

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"fast-https/config/internal/acme"
	"fast-https/config/internal/model"
	"fast-https/config/internal/paths"
	"fast-https/config/internal/schema"
	"fast-https/config/internal/source"
	"fast-https/infra/logging"
	"fast-https/infra/timeutil"
)

// CheckConfig check whether config is correct
func CheckConfig() error {
	return ValidateConfigFile(model.CONFIG_FILE_PATH)
}

// ValidateConfigFile validates the main json config file and included json files.
// 告警只写控制台日志；需要拿到告警文本的调用方用 ValidateConfigFileWithWarnings。
func ValidateConfigFile(configPath string) error {
	warnings, err := ValidateConfigFileWithWarnings(configPath)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		logging.ConsoleLog.Warn().Msg(w)
	}
	return nil
}

// ValidateConfigFileWithWarnings 与 ValidateConfigFile 做同样的校验，
// 但把非致命的告警作为返回值交给调用方，不写日志。校验失败时不返回告警。
func ValidateConfigFileWithWarnings(configPath string) ([]string, error) {
	return validateConfigAt(configPath, liveValidateOpts(filepath.Dir(configPath)))
}

// ValidateConfigTree 校验一棵候选目录：<root>/fast-https.json 与其 http.include。
// include 与相对证书路径按 root 解析，不读线上 conf.d；证书若不在候选树里，
// 再查额外的解析基准（线上配置目录）与运行期证书目录。
func ValidateConfigTree(root string, certBases ...string) ([]string, error) {
	return ValidateTreeWithCerts(root, nil, certBases...)
}

// ValidateTreeWithCerts 用待恢复文件覆盖对应的线上路径，仅在校验时生效。
func ValidateTreeWithCerts(root string, sources map[string]string, certBases ...string) ([]string, error) {
	abs, err := paths.ResolveCandidateRoot(root)
	if err != nil {
		return nil, err
	}
	main := filepath.Join(abs, "fast-https.json")
	if _, err := os.Stat(main); err != nil {
		return nil, err
	}
	return validateConfigAt(main, validateOpts{
		includeBase: abs,
		treeRoot:    abs,
		certBase:    abs,
		certBases:   certBases,
		certSources: sources,
	})
}

func liveValidateOpts(configDir string) validateOpts {
	return validateOpts{
		includeBase:      model.FAST_HTTPS_ETC_DIR,
		includeFallbacks: []string{"."},
		certBase:         configDir,
	}
}

type validateOpts struct {
	includeBase      string
	includeFallbacks []string
	// treeRoot 非空表示候选树：include 不得逃出该根；证书先查树内再查运行期证书目录。
	treeRoot string
	certBase string
	// certBases 是候选树之外的证书解析基准（线上配置目录）。候选树只复制
	// json、不带证书，相对路径必须按线上目录解析，不能靠进程工作目录——
	// 桌面端从快捷方式启动时 CWD 可能根本不在安装目录。
	certBases   []string
	certSources map[string]string
	// warn 非 nil 时，非致命的校验问题写进调用方的告警列表而不是报错。
	warn *[]string
}

func validateConfigAt(configPath string, opts validateOpts) ([]string, error) {
	content, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read config file failed: %w", err)
	}

	var root schema.Config
	if err := schema.Unmarshal(content, &root); err != nil {
		return nil, fmt.Errorf("parse config json failed: %w", err)
	}

	var warnings []string
	// 告警统一由这里收集，逐 server 校验只负责记录。
	opts.warn = &warnings

	baseDir := opts.certBase
	if baseDir == "" {
		baseDir = filepath.Dir(configPath)
	}

	if err := model.ValidateWAF(root.WAF); err != nil {
		return nil, err
	}

	if err := acme.Validate(root.Acme); err != nil {
		return nil, err
	}
	if err := model.ValidateSecurity(root.Security); err != nil {
		return nil, err
	}
	if err := validateDefaultCertificate(root.TLS, baseDir, opts); err != nil {
		return nil, err
	}
	if err := validateTLSOptions(root.TLS); err != nil {
		return nil, err
	}
	if err := validateProxy(root.Proxy); err != nil {
		return nil, err
	}
	if err := validateLimits(root.HTTP.Limit); err != nil {
		return nil, err
	}

	serverCount := len(root.HTTP.Servers)
	for i := range root.HTTP.Servers {
		if err := validateServerWith(&root.HTTP.Servers[i], baseDir, baseDir,
			fmt.Sprintf("http.server[%d]", i), true, opts); err != nil {
			return nil, err
		}
	}

	includeServers, err := validateIncludes(root.HTTP.Include, baseDir, opts)
	if err != nil {
		return nil, err
	}
	// 站点允许只写在 include 目录里，主配置不出现 http.server；
	// 但整体一个站点都没有就等于没配服务。
	// 停用文件（*.json.disabled）也是「配置过站点」的证据：把最后一个
	// 站点停用时，候选树里只剩 .json.disabled，此时不应报
	// "no server configured" 而让 site disable 事务失败。
	configured := serverCount + len(includeServers)
	if configured == 0 && len(disabledSiteFiles(root.HTTP.Include, opts)) > 0 {
		configured = 1
	}
	if configured == 0 {
		return nil, errors.New("no server configured: add http.server or a server file under http.include")
	}

	// http-01 需要对外暴露 80 端口，但也可能由前置反代转发，因此只告警不阻断。
	// 判断范围必须包含 include 里的站点：站点通常只写在 conf.d，只看 http.server
	// 会对"80 明明在听"的配置误报，反而把真正的配置问题盖掉。
	allServers := make([]schema.Server, 0, serverCount+len(includeServers))
	allServers = append(allServers, root.HTTP.Servers...)
	allServers = append(allServers, includeServers...)
	if w := acme.HTTP01Port80Warning(root.Acme, allServers); w != "" {
		warnings = append(warnings, w)
	}
	unusedZones, err := validateCacheZones(root.Cache, allServers)
	if err != nil {
		return nil, err
	}
	for _, name := range unusedZones {
		warnings = append(warnings, fmt.Sprintf("cache zone %q is defined but not used by any site", name))
	}
	for _, zone := range root.Cache {
		if len(zone.Valid) == 0 {
			warnings = append(warnings, fmt.Sprintf(
				"cache zone %q has no valid rules and will not cache any response", zone.Name))
		}
	}
	return warnings, nil
}

// validateCacheZones 校验主配置的缓存区定义与站点引用，返回未被引用的区名。
// 站点只存缓存区名，目录与容量都属于主配置，所以引用必须能在 cache 段里找到。
func validateCacheZones(zones []schema.CacheZone, servers []schema.Server) ([]string, error) {
	names := make(map[string]bool, len(zones))
	for i, z := range zones {
		name := strings.TrimSpace(z.Name)
		if name == "" {
			return nil, fmt.Errorf("cache[%d].name is required", i)
		}
		if names[name] {
			return nil, fmt.Errorf("cache zone %q is defined more than once", name)
		}
		names[name] = true
		if strings.TrimSpace(z.Path) == "" {
			return nil, fmt.Errorf("cache zone %q: path is required", name)
		}
		for _, item := range z.Valid {
			if err := validateCacheValid(item); err != nil {
				return nil, fmt.Errorf("cache zone %q: %w", name, err)
			}
		}
	}

	used := make(map[string]bool)
	for _, server := range servers {
		for _, loc := range server.Locations {
			ref := strings.TrimSpace(string(loc.ProxyCache))
			if ref == "" {
				continue
			}
			if !names[ref] {
				return nil, fmt.Errorf("location %q references unknown cache zone %q", loc.URL, ref)
			}
			used[ref] = true
		}
	}
	var unused []string
	for name := range names {
		if !used[name] {
			unused = append(unused, name)
		}
	}
	sort.Strings(unused)
	return unused, nil
}

// validateCacheValid 校验一条有效期写法：状态码:时长，状态码为 any 或三位数。
func validateCacheValid(item string) error {
	name, duration, ok := strings.Cut(item, ":")
	if !ok {
		return fmt.Errorf("valid entry %q must look like 200:10m or any:1h", item)
	}
	name = strings.TrimSpace(name)
	if name != "any" {
		code, err := strconv.Atoi(name)
		if err != nil || code < 100 || code > 599 {
			return fmt.Errorf("valid entry %q: status must be any or a three-digit code", item)
		}
	}
	if timeutil.ParseTime(strings.TrimSpace(duration)) <= 0 {
		return fmt.Errorf("valid entry %q: duration must be positive, e.g. 10s or 1m", item)
	}
	return nil
}

// validateIncludes 校验 include 目录/文件，返回解析后的 server 块。
// 返回值给 http-01 端口判断用：只看主配置会漏掉写在 conf.d 里的站点。
func validateIncludes(includes []string, rootBaseDir string, opts validateOpts) ([]schema.Server, error) {
	files, err := source.IncludeFiles(includes, opts.includeBase, opts.treeRoot, opts.includeFallbacks...)
	if err != nil {
		return nil, err
	}
	servers := make([]schema.Server, 0, len(files))
	for _, path := range files {
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read include file failed: %w", err)
		}

		var s schema.Server
		if err := schema.Unmarshal(content, &s); err != nil {
			return nil, fmt.Errorf("parse include json failed (%s): %w", path, err)
		}

		if err := validateServerWith(&s, filepath.Dir(path), rootBaseDir, path, true, opts); err != nil {
			return nil, err
		}
		servers = append(servers, s)
	}
	return servers, nil
}

// disabledSiteFiles 列出 http.include 目录下的停用站点文件（*.json.disabled）。
// 它们不参与运行、不做 server 校验，但能证明「配置树里配置过站点」——
// 把唯一站点停用时，候选树里没有 .json 了，靠它避免 "no server configured"。
func disabledSiteFiles(includes []string, opts validateOpts) []string {
	var out []string
	for _, includePath := range includes {
		if strings.TrimSpace(includePath) == "" {
			continue
		}
		fullPath := paths.PathIn(opts.includeBase, includePath)
		if opts.treeRoot != "" {
			if err := paths.WithinRoot(opts.treeRoot, fullPath); err != nil {
				continue
			}
		}
		info, err := os.Stat(fullPath)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if strings.HasSuffix(strings.ToLower(fullPath), ".json.disabled") {
				out = append(out, fullPath)
			}
			continue
		}
		_ = filepath.Walk(fullPath, func(path string, fi os.FileInfo, walkErr error) error {
			if walkErr != nil || fi.IsDir() {
				return nil
			}
			if opts.treeRoot != "" {
				if err := paths.WithinRoot(opts.treeRoot, path); err != nil {
					return nil
				}
			}
			if strings.HasSuffix(strings.ToLower(path), ".json.disabled") {
				out = append(out, path)
			}
			return nil
		})
	}
	return out
}

func validateTLSOptions(tlsCfg schema.TLS) error {
	for i, raw := range tlsCfg.SSLProtocols {
		if _, ok := model.ParseTLSProtocol(raw); !ok {
			return fmt.Errorf("tls.ssl_protocols[%d]: unsupported or insecure protocol %q (supported: TLSv1.2, TLSv1.3)", i, raw)
		}
	}
	for i, raw := range tlsCfg.SSLCiphers {
		if _, ok := model.ParseTLSCipherSuite(raw); !ok {
			return fmt.Errorf("tls.ssl_ciphers[%d]: unknown or insecure cipher suite %q", i, raw)
		}
	}
	return nil
}

// validateDefaultCertificate 校验 tls.default_certificate：要么不配，要么
// 证书与私钥成对出现且文件存在。它不参与 CertInit 自动生成，所以缺失
// 文件是硬错误，不像站点证书那样可能是首次启动前的占位。
func validateDefaultCertificate(tls schema.TLS, baseDir string, opts validateOpts) error {
	cert := strings.TrimSpace(tls.DefaultCertificate.Certificate)
	key := strings.TrimSpace(tls.DefaultCertificate.Key)
	if cert == "" && key == "" {
		return nil
	}
	if cert == "" || key == "" {
		return errors.New("tls.default_certificate: certificate and key must be set together")
	}
	certResolved, ok := resolveExistingPathWith(cert, baseDir, baseDir, opts)
	if !ok {
		return fmt.Errorf("tls.default_certificate.certificate not found: %s", cert)
	}
	keyResolved, ok := resolveExistingPathWith(key, baseDir, baseDir, opts)
	if !ok {
		return fmt.Errorf("tls.default_certificate.key not found: %s", key)
	}
	if err := validateCertKeyPair(certResolved, keyResolved, "tls.default_certificate", opts); err != nil {
		return err
	}
	return nil
}

// validateCertKeyPair 校验证书与私钥是否合法且配对，并在 Unix 上对过宽的私钥权限发出告警。
func validateCertKeyPair(certPath, keyPath, label string, opts validateOpts) error {
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		return fmt.Errorf("%s: invalid certificate/key pair: %w", label, err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(keyPath); err == nil && fi.Mode().Perm()&0o077 != 0 {
			msg := fmt.Sprintf("%s: private key %s has overly permissive mode %04o (recommended 0600)", label, keyPath, fi.Mode().Perm())
			if opts.warn != nil {
				*opts.warn = append(*opts.warn, msg)
			} else {
				logging.ConsoleLog.Warn().Msg(msg)
			}
		}
	}
	return nil
}

// validateProxy 校验全局代理策略：trusted_proxies 每项必须是 IP 或 CIDR，
// max_hops 不能为负数（0 表示不限制）。
func validateProxy(proxy schema.Proxy) error {
	if proxy.ForwardedFor.MaxHops < 0 {
		return fmt.Errorf("proxy.forwarded_for.max_hops must be >= 0: %d", proxy.ForwardedFor.MaxHops)
	}
	if proxy.UpstreamTimeout < 0 {
		return fmt.Errorf("proxy.upstream_timeout must be >= 0, got %d", proxy.UpstreamTimeout)
	}
	if proxy.TunnelIdleTimeout < 0 {
		return fmt.Errorf("proxy.tunnel_idle_timeout must be >= 0, got %d", proxy.TunnelIdleTimeout)
	}
	for i, raw := range proxy.TrustedProxies {
		item := strings.TrimSpace(raw)
		if item == "" {
			return fmt.Errorf("proxy.trusted_proxies[%d]: must not be empty", i)
		}
		if _, err := netip.ParsePrefix(item); err == nil {
			continue
		}
		if _, err := netip.ParseAddr(item); err != nil {
			return fmt.Errorf("proxy.trusted_proxies[%d]: invalid IP or CIDR: %q", i, item)
		}
	}
	for i, raw := range proxy.SetRealIPFrom {
		item := strings.TrimSpace(raw)
		if item == "" {
			return fmt.Errorf("proxy.set_real_ip_from[%d]: must not be empty", i)
		}
		if _, err := netip.ParsePrefix(item); err == nil {
			continue
		}
		if _, err := netip.ParseAddr(item); err != nil {
			return fmt.Errorf("proxy.set_real_ip_from[%d]: invalid IP or CIDR: %q", i, item)
		}
	}
	if hdr := strings.TrimSpace(proxy.RealIPHeader); hdr != "" {
		if strings.ContainsAny(hdr, " \t\r\n:") {
			return fmt.Errorf("proxy.real_ip_header: invalid header name %q", hdr)
		}
		if len(proxy.SetRealIPFrom) == 0 && len(proxy.TrustedProxies) == 0 {
			return fmt.Errorf("proxy.real_ip_header requires proxy.set_real_ip_from or proxy.trusted_proxies")
		}
	}
	return nil
}

// validateLimits 检查 http.servers_limit 的超时项：0 表示使用默认值，
// 负数既不是「不限」也不是合法秒数，直接报配置错误。
func validateLimits(l model.ServerLimit) error {
	for _, item := range []struct {
		name string
		val  int
	}{
		{"read_timeout", l.ReadTimeout},
		{"write_timeout", l.WriteTimeout},
		{"body_timeout", l.BodyTimeout},
		{"shutdown_timeout", l.ShutdownTimeout},
	} {
		if item.val < 0 {
			return fmt.Errorf("http.servers_limit.%s must be >= 0, got %d", item.name, item.val)
		}
	}
	return nil
}

// validateServer 校验一个 server 块（主配置数组元素或 include 文件）。
func validateServer(s *schema.Server, certBaseDir, rootBaseDir, where string, requireCerts bool) error {
	return validateServerWith(s, certBaseDir, rootBaseDir, where, requireCerts, validateOpts{})
}

func validateServerWith(s *schema.Server, certBaseDir, rootBaseDir, where string, requireCerts bool, opts validateOpts) error {
	if len(s.Listen) == 0 {
		return fmt.Errorf("%s: listen must be non-empty", where)
	}
	// 一个块可以写多个监听，任意一个带 ssl 就要有证书；同一 server 块内不允许重复监听同一端口。
	ssl := false
	seenPorts := make(map[int]bool, len(s.Listen))
	for _, listen := range s.Listen {
		if err := validateListenPort(listen); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		port := schema.ListenPort(listen)
		if seenPorts[port] {
			return fmt.Errorf("%s: duplicate listen port %d in server block", where, port)
		}
		seenPorts[port] = true
		if strings.Contains(listen, "ssl") {
			ssl = true
		}
	}

	if strings.TrimSpace(s.ServerName) == "" {
		return fmt.Errorf("%s: server_name is required", where)
	}

	if ssl {
		// 两个字段要么都写、要么都不写。留空表示交给首次 start 的 CertInit
		// 按站点自动生成——新建 TLS 站点时证书文件本来还不存在，如果强制
		// 要求写路径、又要求文件存在，就永远无法通过校验。
		certEmpty := strings.TrimSpace(s.SSLCertificate) == ""
		keyEmpty := strings.TrimSpace(s.SSLCertificateKey) == ""
		if certEmpty != keyEmpty {
			return fmt.Errorf("%s: ssl_certificate and ssl_certificate_key must be set together", where)
		}
		// 显式写了路径就要求文件存在（requireCerts 控制，落盘新建时关闭）。
		// 报错里补一句怎么办：装完包直接 start 是新用户最常见的卡点。
		//
		// 候选树是例外：它按设计只复制 json、不带证书文件，而且首次 start
		// 才会用本地 CA 生成自签证书。在这里硬拒会让「装完包还没启动过」
		// 和「新增 TLS 站点」永远卡在校验上，所以降级成告警。
		var certResolved, keyResolved string
		var certOK, keyOK bool
		if requireCerts && !certEmpty {
			certResolved, certOK = resolveExistingPathWith(s.SSLCertificate, certBaseDir, rootBaseDir, opts)
			if !certOK {
				msg := fmt.Sprintf("%s: ssl_certificate not found: %s "+
					"(首次 start 会用本地 CA 生成自签证书，先跑一次 fast-https start；或用 acme 申请后指向生成的证书)",
					where, s.SSLCertificate)
				if !warnOnly(opts, msg, s.ServerName, s.SSLCertificate) {
					return fmt.Errorf("%s", msg)
				}
			}
		}
		if requireCerts && !keyEmpty {
			keyResolved, keyOK = resolveExistingPathWith(s.SSLCertificateKey, certBaseDir, rootBaseDir, opts)
			if !keyOK {
				msg := fmt.Sprintf("%s: ssl_certificate_key not found: %s "+
					"(首次 start 会用本地 CA 生成自签证书)", where, s.SSLCertificateKey)
				if !warnOnly(opts, msg, s.ServerName, s.SSLCertificateKey) {
					return fmt.Errorf("%s", msg)
				}
			}
		}
		if requireCerts && certOK && keyOK {
			if err := validateCertKeyPair(certResolved, keyResolved, where, opts); err != nil {
				return err
			}
		}
	}

	if len(s.Locations) == 0 {
		return fmt.Errorf("%s: location must contain at least one rule", where)
	}

	for i := range s.Locations {
		loc := &s.Locations[i]
		if strings.TrimSpace(loc.URL) == "" {
			return fmt.Errorf("%s: location[%d].url is required", where, i)
		}
		// url 在运行期直接编译成 path 正则；非法模式会让 MustCompile panic，
		// 必须在配置校验阶段拦住。
		if _, err := regexp.Compile(loc.URL); err != nil {
			return fmt.Errorf("%s: location[%d].url is not a valid pattern: %v", where, i, err)
		}
		for k, item := range loc.Try {
			if _, err := regexp.Compile(item.Uri); err != nil {
				return fmt.Errorf("%s: location[%d].try[%d].uri is not a valid pattern: %v", where, i, k, err)
			}
		}

		if loc.ZipMinLength < 0 {
			return fmt.Errorf("%s: location[%d].zip_min_length must be >= 0: %d", where, i, loc.ZipMinLength)
		}
		for j, item := range loc.Zip {
			v := strings.ToLower(strings.TrimSpace(item))
			if v != "gzip" && v != "br" {
				hint := ""
				if strings.Contains(v, "/") {
					hint = "; remove MIME types from zip, use zip_skip_types only for types to exclude"
				}
				return fmt.Errorf("%s: location[%d].zip[%d]: unsupported compression %q (supported: gzip, br)%s", where, i, j, item, hint)
			}
		}
		for j, item := range loc.ZipSkipTypes {
			v := strings.TrimSpace(item)
			// 允许精确类型与通配：image/png、image/*、image/p*、*/*。
			if !validMIMEPattern(v) {
				return fmt.Errorf("%s: location[%d].zip_skip_types[%d]: want a MIME type like image/png or image/*, got %q",
					where, i, j, item)
			}
		}

		typeStr := loc.Type
		if typeStr == "" {
			typeStr = "local"
		}

		switch typeStr {
		case "local":
			if strings.TrimSpace(loc.Root) == "" {
				return fmt.Errorf("%s: location[%d].root is required for local type", where, i)
			}
			if err := validateSymlinkPolicy(loc.SymlinkPolicy, loc.Root, fmt.Sprintf("%s: location[%d]", where, i)); err != nil {
				return err
			}
		case "proxy":
			if strings.TrimSpace(loc.SymlinkPolicy) != "" {
				return fmt.Errorf("%s: location[%d].symlink_policy only applies to local type", where, i)
			}
			if len(loc.ProxyPass) == 0 {
				return fmt.Errorf("%s: location[%d].proxy_pass is required for proxy type", where, i)
			}
			var scheme, peerPath string
			for j, pass := range loc.ProxyPass {
				pass = strings.TrimSpace(pass)
				if pass == "" {
					return fmt.Errorf("%s: location[%d].proxy_pass[%d] is empty", where, i, j)
				}
				if !strings.HasPrefix(pass, "http://") && !strings.HasPrefix(pass, "https://") {
					return fmt.Errorf("%s: location[%d].proxy_pass must start with http:// or https://", where, i)
				}
				this := "http"
				if strings.HasPrefix(pass, "https://") {
					this = "https"
				}
				u, err := url.Parse(pass)
				if err != nil || u.Hostname() == "" {
					return fmt.Errorf("%s: location[%d].proxy_pass[%d] invalid upstream", where, i, j)
				}
				if len(loc.ProxyPass) > 1 {
					if j > 0 && u.EscapedPath() != peerPath {
						return fmt.Errorf("%s: location[%d].proxy_pass must use the same URI path for all peers", where, i)
					}
					peerPath = u.EscapedPath()
				}
				if scheme == "" {
					scheme = this
				} else if scheme != this {
					return fmt.Errorf("%s: location[%d].proxy_pass mixes http and https", where, i)
				}
			}
		case "rewrite":
			mode := strings.ToLower(strings.TrimSpace(loc.RewriteMode))
			switch mode {
			case "", "redirect":
				if loc.RewriteStatus != 0 {
					switch loc.RewriteStatus {
					case 301, 302, 307, 308:
					default:
						return fmt.Errorf("%s: location[%d].rewrite_status must be one of 301, 302, 307, 308: got %d", where, i, loc.RewriteStatus)
					}
				}
			case "internal":
				target := strings.TrimSpace(loc.Rewrite)
				if target == "" || !strings.HasPrefix(target, "/") {
					return fmt.Errorf("%s: location[%d].rewrite must start with '/' when rewrite_mode is \"internal\": got %q", where, i, loc.Rewrite)
				}
				if loc.RewriteStatus != 0 {
					return fmt.Errorf("%s: location[%d].rewrite_status cannot be set when rewrite_mode is \"internal\"", where, i)
				}
			default:
				return fmt.Errorf("%s: location[%d].rewrite_mode must be \"redirect\" or \"internal\": got %q", where, i, loc.RewriteMode)
			}
		case "devmod":
			// valid and no extra required fields for minimal validator
		default:
			return fmt.Errorf("%s: location[%d].type is invalid: %s", where, i, typeStr)
		}

		if loc.RewriteStatus != 0 && typeStr != "rewrite" {
			return fmt.Errorf("%s: location[%d].rewrite_status is only valid for type \"rewrite\"", where, i)
		}
		if strings.TrimSpace(loc.RewriteMode) != "" && typeStr != "rewrite" {
			return fmt.Errorf("%s: location[%d].rewrite_mode is only valid for type \"rewrite\"", where, i)
		}

		if err := validateLocationProxySSL(typeStr, loc.ProxyPass.First(), &loc.ProxySSL, certBaseDir, rootBaseDir, opts, where, i); err != nil {
			return err
		}

		if err := validateLocationProxyUpstream(typeStr, len(loc.ProxyPass), &loc.ProxyUpstream, where, i); err != nil {
			return err
		}

		if err := validateLocationHealthCheck(typeStr, loc.ProxyPass.First(), &loc.HealthCheck, where, i); err != nil {
			return err
		}

		if err := validateLocationProxyOptions(typeStr, loc, where, i); err != nil {
			return err
		}

		if err := validateLocationAuth(&loc.Auth, where, i); err != nil {
			return err
		}

		if err := model.ValidateLocationAppFirewall(loc.AppFireWall, where, i); err != nil {
			return err
		}

		for j, method := range loc.AllowMethods {
			if strings.TrimSpace(method) == "" {
				return fmt.Errorf("%s: location[%d].allow_methods[%d] is empty", where, i, j)
			}
			if strings.ContainsAny(method, " \t") {
				return fmt.Errorf("%s: location[%d].allow_methods[%d] must be a single method: %q", where, i, j, method)
			}
		}
	}

	return nil
}

// validateLocationProxySSL 校验反向代理上游 TLS 配置：
// 非 HTTPS 上游配置 proxy_ssl 直接报错，避免误把明文当加密校验；
// 指定自定义 CA 时在配置校验阶段即读取并解析 PEM，坏配置不进入运行期。
func validateLocationProxySSL(typeStr, proxyPass string, pssl *model.ProxySSL, baseDir, rootBaseDir string, opts validateOpts, where string, index int) error {
	if pssl == nil || pssl.IsEmpty() {
		return nil
	}
	if typeStr != "proxy" || !strings.HasPrefix(strings.TrimSpace(proxyPass), "https://") {
		return fmt.Errorf("%s: location[%d].proxy_ssl is only valid for https:// proxy_pass", where, index)
	}
	ca := strings.TrimSpace(pssl.CA)
	if ca == "" {
		return nil
	}
	resolved, ok := resolveExistingPathWith(ca, baseDir, rootBaseDir, opts)
	if !ok {
		return fmt.Errorf("%s: location[%d].proxy_ssl.ca not found: %s", where, index, ca)
	}
	pemBytes, err := os.ReadFile(resolved)
	if err != nil {
		return fmt.Errorf("%s: location[%d].proxy_ssl.ca read failed: %w", where, index, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return fmt.Errorf("%s: location[%d].proxy_ssl.ca contains no valid PEM certificate: %s", where, index, ca)
	}
	return nil
}

func validateLocationProxyUpstream(typeStr string, peerCount int, u *model.ProxyUpstream, where string, index int) error {
	if u == nil || u.IsZero() {
		return nil
	}
	if typeStr != "proxy" {
		return fmt.Errorf("%s: location[%d].proxy_upstream is only valid for type \"proxy\"", where, index)
	}
	policy := strings.ToLower(strings.TrimSpace(u.Policy))
	switch policy {
	case "", "round_robin", "weighted_rr", "least_conn", "ip_hash":
	default:
		return fmt.Errorf("%s: location[%d].proxy_upstream.policy is invalid: %q", where, index, u.Policy)
	}
	if len(u.Weights) > 0 && peerCount > 0 && len(u.Weights) > peerCount {
		return fmt.Errorf("%s: location[%d].proxy_upstream.weights has %d entries, exceeding proxy_pass count %d", where, index, len(u.Weights), peerCount)
	}
	for j, w := range u.Weights {
		if w <= 0 {
			return fmt.Errorf("%s: location[%d].proxy_upstream.weights[%d] must be >= 1, got %d", where, index, j, w)
		}
	}
	if u.MaxFails < 0 {
		return fmt.Errorf("%s: location[%d].proxy_upstream.max_fails must be >= 0, got %d", where, index, u.MaxFails)
	}
	if u.FailTimeout < 0 {
		return fmt.Errorf("%s: location[%d].proxy_upstream.fail_timeout must be >= 0, got %d", where, index, u.FailTimeout)
	}
	return nil
}

// validateLocationHealthCheck 校验反向代理上游的主动健康检查配置：
// 只允许用于 HTTP/HTTPS 反向代理，路径必须为无副作用相对路径且不允许含方案或控制字符。
func validateLocationHealthCheck(typeStr, proxyPass string, hc *model.ProxyHealthCheck, where string, index int) error {
	if hc == nil || hc.IsZero() {
		return nil
	}
	first := strings.TrimSpace(proxyPass)
	if typeStr != "proxy" || (!strings.HasPrefix(first, "http://") && !strings.HasPrefix(first, "https://")) {
		return fmt.Errorf("%s: location[%d].health_check is only valid for http:// or https:// proxy_pass", where, index)
	}
	path := strings.TrimSpace(hc.Path)
	if hc.Enabled && path == "" {
		return fmt.Errorf("%s: location[%d].health_check.path is required when enabled", where, index)
	}
	if path != "" {
		if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
			strings.Contains(path, "://") || strings.ContainsAny(path, " \t\r\n#") || strings.Contains(path, "..") {
			return fmt.Errorf("%s: location[%d].health_check.path must be a safe relative path starting with '/': %q", where, index, path)
		}
	}
	if strings.ContainsAny(hc.Host, " \t\r\n/") {
		return fmt.Errorf("%s: location[%d].health_check.host is invalid: %q", where, index, hc.Host)
	}
	if hc.IntervalSec < 0 || hc.IntervalSec > 300 {
		return fmt.Errorf("%s: location[%d].health_check.interval_seconds must be 1..300", where, index)
	}
	if hc.TimeoutMS < 0 || hc.TimeoutMS > 30000 {
		return fmt.Errorf("%s: location[%d].health_check.timeout_ms must be 100..30000", where, index)
	}
	if hc.TimeoutMS > 0 && hc.TimeoutMS < 100 {
		return fmt.Errorf("%s: location[%d].health_check.timeout_ms must be 100..30000", where, index)
	}
	effIntervalMS := hc.IntervalSec * 1000
	if effIntervalMS == 0 {
		effIntervalMS = 5000
	}
	effTimeoutMS := hc.TimeoutMS
	if effTimeoutMS == 0 {
		effTimeoutMS = 1000
	}
	if effTimeoutMS >= effIntervalMS {
		return fmt.Errorf("%s: location[%d].health_check.timeout_ms (%d) must be less than interval (%d ms)", where, index, effTimeoutMS, effIntervalMS)
	}
	if hc.UnhealthyThreshold < 0 || hc.UnhealthyThreshold > 20 {
		return fmt.Errorf("%s: location[%d].health_check.unhealthy_threshold must be 1..20", where, index)
	}
	if hc.HealthyThreshold < 0 || hc.HealthyThreshold > 20 {
		return fmt.Errorf("%s: location[%d].health_check.healthy_threshold must be 1..20", where, index)
	}
	for _, code := range hc.ExpectStatus {
		if code < 100 || code > 599 {
			return fmt.Errorf("%s: location[%d].health_check.expect_status contains invalid status code: %d", where, index, code)
		}
	}
	return nil
}

// validateLocationProxyOptions 校验 location 级代理超时与缓冲开关（FEAT-002）。
func validateLocationProxyOptions(typeStr string, loc *schema.Path, where string, index int) error {
	if loc == nil {
		return nil
	}
	if loc.ProxyConnectTimeout < 0 {
		return fmt.Errorf("%s: location[%d].proxy_connect_timeout must be >= 0, got %d", where, index, loc.ProxyConnectTimeout)
	}
	if loc.ProxyReadTimeout < 0 {
		return fmt.Errorf("%s: location[%d].proxy_read_timeout must be >= 0, got %d", where, index, loc.ProxyReadTimeout)
	}
	if loc.ProxySendTimeout < 0 {
		return fmt.Errorf("%s: location[%d].proxy_send_timeout must be >= 0, got %d", where, index, loc.ProxySendTimeout)
	}
	if typeStr != "proxy" {
		if loc.ProxyConnectTimeout != 0 {
			return fmt.Errorf("%s: location[%d].proxy_connect_timeout is only valid for type \"proxy\"", where, index)
		}
		if loc.ProxyReadTimeout != 0 {
			return fmt.Errorf("%s: location[%d].proxy_read_timeout is only valid for type \"proxy\"", where, index)
		}
		if loc.ProxySendTimeout != 0 {
			return fmt.Errorf("%s: location[%d].proxy_send_timeout is only valid for type \"proxy\"", where, index)
		}
		if loc.ProxyBuffering != nil {
			return fmt.Errorf("%s: location[%d].proxy_buffering is only valid for type \"proxy\"", where, index)
		}
	}
	return nil
}

// validateLocationAuth 校验 location 的 auth 段：只支持 basic，凭据必须写全。
// 早先只写 type 而漏掉 user/pswd 时，"Basic Og=="（即 ":"）就能通过，
// 等于开了个空口令的门。
func validateLocationAuth(auth *model.PathAuth, where string, index int) error {
	authType := strings.TrimSpace(auth.AuthType)
	if authType == "" {
		return nil
	}
	if !strings.EqualFold(authType, "basic") {
		return fmt.Errorf("%s: location[%d].auth.type must be basic: %q", where, index, auth.AuthType)
	}
	if strings.TrimSpace(auth.User) == "" {
		return fmt.Errorf("%s: location[%d].auth.user is required when auth.type is set", where, index)
	}
	if auth.Pswd == "" {
		return fmt.Errorf("%s: location[%d].auth.pswd is required when auth.type is set", where, index)
	}
	// realm 会原样写进响应头，引号与换行会把头拆坏。
	if strings.ContainsAny(auth.Realm, "\"\r\n") {
		return fmt.Errorf("%s: location[%d].auth.realm must not contain quotes or line breaks", where, index)
	}
	return nil
}

func validateListenPort(listen string) error {
	parts := strings.Fields(strings.TrimSpace(listen))
	if len(parts) == 0 {
		return errors.New("listen must be non-empty")
	}
	port, err := strconv.Atoi(parts[0])
	if err != nil {
		return fmt.Errorf("invalid listen port: %s", parts[0])
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("listen port out of range: %d", port)
	}
	return nil
}

// warnOnly 在「候选树校验」里把证书缺失降级为告警并返回 true；线上校验
// 或自定义证书路径返回 false，调用方照旧报错。
//
// 只放过 <主域名>.pem / <主域名>-key.pem 这种约定名：它们是 CertInit 在首次
// start 时自动生成的位置，候选树按设计又不带证书文件。自定义路径（比如
// "no-such-cert.pem"）缺失几乎一定是写错了，仍然要拦。
func warnOnly(opts validateOpts, msg, serverName, certPath string) bool {
	if opts.treeRoot == "" || opts.warn == nil || !certAutoGenerated(certPath, serverName) {
		return false
	}
	*opts.warn = append(*opts.warn, msg+"（候选树不含证书文件，首次 start 会生成）")
	return true
}

// certAutoGenerated 判断证书路径是不是「首次 start 由 CertInit 生成」的约定位置。
func certAutoGenerated(certPath, serverName string) bool {
	names := strings.Fields(serverName)
	if len(names) == 0 {
		return false
	}
	primary := strings.ToLower(names[0])
	base := strings.ToLower(filepath.Base(strings.TrimSpace(certPath)))
	return base != "" && (base == primary+".pem" || base == primary+"-key.pem")
}

func pathExistsWith(path, baseDir, rootBaseDir string, opts validateOpts) bool {
	_, ok := resolveExistingPathWith(path, baseDir, rootBaseDir, opts)
	return ok
}

func resolveExistingPathWith(path, baseDir, rootBaseDir string, opts validateOpts) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	if opts.treeRoot != "" {
		return resolveCandidateCert(path, baseDir, opts)
	}
	candidates := []string{path, paths.ETCPath(path), paths.DataPath(path)}
	if !filepath.IsAbs(path) {
		candidates = append(candidates,
			filepath.Join(baseDir, path),
			filepath.Join(rootBaseDir, path),
		)
	}
	return firstExistingFile(candidates)
}

func resolveCandidateCert(path, fileDir string, opts validateOpts) (string, bool) {
	var candidates []string
	if filepath.IsAbs(path) {
		candidates = append(candidates, path)
	} else {
		candidates = append(candidates,
			paths.PathIn(opts.treeRoot, path),
			filepath.Join(fileDir, path),
		)
		// 候选树只带 json，证书文件留在线上树：按调用方给的线上配置目录解析。
		// 这样解析结果与进程 CWD 无关（桌面端可能从任意工作目录启动）。
		for _, base := range opts.certBases {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, path),
				paths.PathIn(base, path),
			)
		}
	}
	candidates = append(candidates, paths.PathIn(model.FAST_HTTPS_ETC_DIR, path), paths.PathIn(model.CERT_DIR, path))
	if len(opts.certSources) != 0 {
		// PathIn 只在原文件存在时去掉 config/ 前缀。回滚还要能恢复已删除的文件。
		if rel, ok := strings.CutPrefix(filepath.ToSlash(filepath.Clean(path)), "config/"); ok {
			for _, base := range opts.certBases {
				candidates = append(candidates, filepath.Join(base, filepath.FromSlash(rel)))
			}
		}
		for _, candidate := range candidates {
			target, err := filepath.Abs(candidate)
			if err != nil {
				continue
			}
			if src, ok := opts.certSources[target]; ok {
				return src, true
			}
			if runtime.GOOS == "windows" {
				for dst, src := range opts.certSources {
					if strings.EqualFold(dst, target) {
						return src, true
					}
				}
			}
		}
	}
	return firstExistingFile(candidates)
}

func firstExistingFile(candidates []string) (string, bool) {
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

// validMIMEPattern 校验 zip_skip_types 的一条规则：
// 精确 MIME（image/png）、整类通配（image/*）、部分通配（image/p*）、
// 全局通配（* 或 */*）。规则会交给 path.Match，语法必须合法。
func validMIMEPattern(v string) bool {
	if v == "" || strings.ContainsAny(v, " \t") {
		return false
	}
	if v == "*" {
		return true
	}
	if !strings.Contains(v, "/") {
		return false
	}
	major, sub, ok := strings.Cut(v, "/")
	if !ok || major == "" || sub == "" {
		return false
	}
	_, err := path.Match(v, "")
	return err == nil
}
