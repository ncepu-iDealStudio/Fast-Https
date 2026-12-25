package config

import "fmt"

// TLSConfig 是顶层 tls 段。目前只承载未知 SNI 的兜底证书：
// 不配置时保持"回落到证书列表第一张"的既有行为，只补一条可检索日志。
type TLSConfig struct {
	DefaultCertificate    string `json:"default_certificate"`
	DefaultCertificateKey string `json:"default_certificate_key"`
}

// enabled 报告是否配置了兜底证书。
func (c *TLSConfig) enabled() bool {
	return c != nil && c.DefaultCertificate != "" && c.DefaultCertificateKey != ""
}

func (c *TLSConfig) validate() error {
	if c == nil {
		return nil
	}
	if (c.DefaultCertificate == "") != (c.DefaultCertificateKey == "") {
		return fmt.Errorf("tls.default_certificate and tls.default_certificate_key must be configured together")
	}
	return nil
}
