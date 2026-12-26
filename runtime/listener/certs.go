package listener

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"slices"
	"sync"

	"fast-https/config"
	"fast-https/infra/logging"
)

// certSet is the certificate list served by an already-open TLS listener.
// Reload replaces the list in place so the listening socket stays up.
type certSet struct {
	mu    sync.RWMutex
	certs []tls.Certificate
<<<<<<< HEAD
	// defaultCert 是 tls.default_certificate 配置的兜底证书：
	// 未知 SNI 时优先用它完成握手。
=======
	// defaultCert 是 tls.default_certificate 指定的兜底证书，未配置为 nil。
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
	defaultCert *tls.Certificate
}

func newCertSet() *certSet {
	return &certSet{}
}

func (c *certSet) get(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c == nil {
		return nil, errors.New("no certificate")
	}
	// TLS-ALPN-01 挑战：客户端在 ALPN 里点名 acme-tls/1，此时必须返回
	// 控制面生成的临时证书，而不是站点证书。未命中就继续正常的选证书逻辑。
	if hello != nil && slices.Contains(hello.SupportedProtos, ACMEALPNProto) {
		if cert, ok := tlsALPNChallengeCert(hello); ok {
			return cert, nil
		}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.certs) == 0 {
		return nil, errors.New("no certificate")
	}
	name := ""
	if hello != nil {
		name = hello.ServerName
	}
<<<<<<< HEAD
	for i := range c.certs {
		if name == "" || !certMatches(c.certs[i], name) {
			continue
=======
	if name != "" {
		// 同一域名可能部署多张证书（典型是 RSA + ECDSA）。全部收集后按
		// 客户端能力挑一张，而不是永远用列表里第一张。
		var matches []*tls.Certificate
		for i := range c.certs {
			if certMatches(c.certs[i], name) {
				matches = append(matches, &c.certs[i])
			}
		}
		if len(matches) > 0 {
			chosen := *chooseCert(hello, matches)
			return &chosen, nil
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
		}
		// R-04：同名多证书（RSA + ECDSA）按客户端能力选择。
		// hello.SupportsCertificate 会校验证书与客户端通告的签名算法/曲线，
		// 不支持就继续找下一张同域名证书。
		// SignatureSchemes 为空说明不是真实握手（测试里手工构造的
		// ClientHelloInfo 没有这项），此时没有可匹配的客户端能力信息，
		// 直接采用第一张同域名证书。
		if hello != nil && len(hello.SignatureSchemes) > 0 {
			if err := hello.SupportsCertificate(&c.certs[i]); err != nil {
				continue
			}
		}
		chosen := c.certs[i]
		return &chosen, nil
	}
	// R-03：未知 SNI 的兜底顺序是「显式默认证书 → 第一张证书」。
	if c.defaultCert != nil {
		chosen := *c.defaultCert
		return &chosen, nil
	}
	if name != "" {
		logUnknownSNI(name)
	}
	// 未知 SNI（含空 SNI）优先用显式兜底证书，保持握手指向运维指定的证书。
	if c.defaultCert != nil {
		chosen := *c.defaultCert
		return &chosen, nil
	}
	logUnknownSNI(name, hello)
	chosen := c.certs[0]
	return &chosen, nil
}

<<<<<<< HEAD
// logUnknownSNI 记一条可检索的回落日志（R-03 / R-10）。
// 未配置 tls.default_certificate 时才会走到这里。
func logUnknownSNI(name string) {
	logging.Safe().Info().
		Str("reject_reason", "unknown_sni").
		Str("reason", "unknown_sni").
		Str("rule", "tls.default_certificate").
		Str("sni", name).
		Msg("no certificate matched SNI, falling back to the first certificate")
=======
// logUnknownSNI 记录一次未知 SNI 回落。控制台保留原有告警（镜像到
// error.log），同时写安全日志，让 --kind safe 也能按 reject_reason 查到。
func logUnknownSNI(sni string, hello *tls.ClientHelloInfo) {
	var conn net.Conn
	if hello != nil {
		conn = hello.Conn
	}
	remoteIP := logging.RemoteIP(conn)
	logging.ConsoleLog.Warn().
		Str(logging.FieldRejectReason, "unknown_sni").
		Str(logging.FieldRule, "tls.sni").
		Str(logging.FieldRemoteIP, remoteIP).
		Str("sni", sni).
		Msg("unknown TLS SNI: falling back to the first certificate " +
			"(set tls.default_certificate to choose an explicit fallback)")
	logging.RejectWarn("unknown_sni", "tls.sni", remoteIP).
		Str("sni", sni).
		Msg("unknown TLS SNI, falling back to the first certificate")
}

// chooseCert 在同一域名命中的多张证书里按客户端能力挑一张。
//
// 典型场景是同一域名同时部署 RSA 与 ECDSA 两张证书文件：客户端只支持
// 其中一种签名算法时返回兼容的那张。没有 ClientHello 或客户端没带
// signature_algorithms 扩展时退回第一张，保持旧行为；全部不兼容时同样
// 退回第一张，让标准库按它自己的错误结束握手，而不是静默换一张。
func chooseCert(hello *tls.ClientHelloInfo, matches []*tls.Certificate) *tls.Certificate {
	if hello != nil && len(hello.SignatureSchemes) > 0 {
		for _, cert := range matches {
			if hello.SupportsCertificate(cert) == nil {
				return cert
			}
		}
	}
	return matches[0]
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
}

func (c *certSet) replace(cfgs []ListenCfg) error {
	loaded, err := loadCerts(cfgs)
	if err != nil {
		return err
	}
	def := loadDefaultCertificate()
	c.mu.Lock()
	c.certs = loaded
	c.defaultCert = def
	c.mu.Unlock()
	return nil
}

<<<<<<< HEAD
// loadDefaultCertificate 读取 tls.default_certificate。
// 校验阶段已保证证书与私钥成对出现；读失败只告警并保持"回落第一张"。
func loadDefaultCertificate() *tls.Certificate {
	cfg := config.Current()
	if cfg == nil || cfg.TLS == nil {
		return nil
	}
	if cfg.TLS.DefaultCertificate == "" || cfg.TLS.DefaultCertificateKey == "" {
		return nil
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLS.DefaultCertificate, cfg.TLS.DefaultCertificateKey)
	if err != nil {
		logging.ConsoleLog.Warn().Msgf("tls.default_certificate ignored: %v", err)
=======
// loadDefaultCertificate 读取 tls.default_certificate。未配置返回 nil；
// 读取失败只告警——握手仍要能回落到第一张证书，不能因为兜底证书坏了
// 就让所有 TLS 端口起不来。配置校验阶段已经检查过文件存在。
func loadDefaultCertificate() *tls.Certificate {
	cfg := config.Current().TLS
	if !cfg.HasDefaultCertificate() {
		return nil
	}
	cert, err := tls.LoadX509KeyPair(cfg.DefaultCertificate.Certificate, cfg.DefaultCertificate.Key)
	if err != nil {
		logging.ConsoleLog.Warn().Err(err).
			Str("certificate", cfg.DefaultCertificate.Certificate).
			Msg("load tls.default_certificate failed, falling back to the first certificate")
>>>>>>> e8c3120f2436b4b732476f473d7bfc62f7c87cf8
		return nil
	}
	return &cert
}

func loadCerts(cfgs []ListenCfg) ([]tls.Certificate, error) {
	var loaded []tls.Certificate
	seen := map[string]struct{}{}
	for _, item := range cfgs {
		pairKey := item.SSL.SslKey + "\x00" + item.SSL.SslValue
		if item.SSL.SslKey == "" && item.SSL.SslValue == "" {
			pairKey = item.ServerName
		}
		if _, ok := seen[pairKey]; !ok {
			seen[pairKey] = struct{}{}
			crt, err := tls.LoadX509KeyPair(item.SSL.SslKey, item.SSL.SslValue)
			if err != nil {
				return nil, err
			}
			loaded = append(loaded, crt)
		}
		// 多域名：加载其余域名的独立证书（如 ACME 按域名分别签发的证书），SNI 按域名匹配。
		// 若别名独立证书文件尚不存在（如首次启动由 CertInit 生成了覆盖所有域名的单张主域名 SAN 证书，
		// 或用户配置了多域名/通配符证书），跳过缺失文件而不报错，避免把已加载的主证书一并丢弃。
		for _, extra := range item.ExtraCerts {
			extraKey := extra.SslKey + "\x00" + extra.SslValue
			if _, ok := seen[extraKey]; ok {
				continue
			}
			ecrt, err := tls.LoadX509KeyPair(extra.SslKey, extra.SslValue)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, err
			}
			seen[extraKey] = struct{}{}
			loaded = append(loaded, ecrt)
		}
	}
	if len(loaded) == 0 {
		return nil, errors.New("ssl listen has no certificate")
	}
	return loaded, nil
}

func certMatches(cert tls.Certificate, serverName string) bool {
	if len(cert.Certificate) == 0 {
		return false
	}
	leaf := cert.Leaf
	if leaf == nil {
		parsed, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return false
		}
		leaf = parsed
	}
	return leaf.VerifyHostname(serverName) == nil
}
