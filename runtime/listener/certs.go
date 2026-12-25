package listener

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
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
	// defaultCert 是 tls.default_certificate 配置的兜底证书：
	// 未知 SNI 时优先用它完成握手。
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
	for i := range c.certs {
		if name == "" || !certMatches(c.certs[i], name) {
			continue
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
	chosen := c.certs[0]
	return &chosen, nil
}

// logUnknownSNI 记一条可检索的回落日志（R-03 / R-10）。
// 未配置 tls.default_certificate 时才会走到这里。
func logUnknownSNI(name string) {
	logging.Safe().Info().
		Str("reject_reason", "unknown_sni").
		Str("reason", "unknown_sni").
		Str("rule", "tls.default_certificate").
		Str("sni", name).
		Msg("no certificate matched SNI, falling back to the first certificate")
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
		return nil
	}
	return &cert
}

func loadCerts(cfgs []ListenCfg) ([]tls.Certificate, error) {
	var loaded []tls.Certificate
	seen := map[string]struct{}{}
	for _, item := range cfgs {
		if _, ok := seen[item.ServerName]; ok {
			continue
		}
		seen[item.ServerName] = struct{}{}
		crt, err := tls.LoadX509KeyPair(item.SSL.SslKey, item.SSL.SslValue)
		if err != nil {
			return nil, err
		}
		loaded = append(loaded, crt)
		// 多域名：加载其余域名的证书，SNI 按域名匹配。
		for _, extra := range item.ExtraCerts {
			ecrt, err := tls.LoadX509KeyPair(extra.SslKey, extra.SslValue)
			if err != nil {
				return nil, err
			}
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
