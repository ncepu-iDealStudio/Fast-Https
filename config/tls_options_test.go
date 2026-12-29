package config

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateAndApplyTLSProtocolsAndCiphers(t *testing.T) {
	writeMain := func(tlsJSON string) string {
		dir := t.TempDir()
		p := filepath.Join(dir, "config.json")
		body := `{
			"tls": ` + tlsJSON + `,
			"http": {
				"server": [{
					"listen": [18080],
					"server_name": "example.test",
					"location": [{"url": "/", "type": "devmod"}]
				}]
			}
		}`
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. 合法：TLSv1.2 + TLSv1.3 与安全套件
	if err := ValidateConfigFile(writeMain(`{"ssl_protocols":["TLSv1.2","TLSv1.3"],"ssl_ciphers":["TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"]}`)); err != nil {
		t.Fatalf("expected valid tls options, got: %v", err)
	}

	// 2. 非法：拒绝不安全的 TLSv1.0 / TLSv1.1
	if err := ValidateConfigFile(writeMain(`{"ssl_protocols":["TLSv1.1"]}`)); err == nil || !strings.Contains(err.Error(), "ssl_protocols") {
		t.Fatalf("expected error for insecure TLSv1.1, got: %v", err)
	}

	// 3. 非法：拒绝未知或不安全套件
	if err := ValidateConfigFile(writeMain(`{"ssl_ciphers":["TLS_RSA_WITH_RC4_128_SHA"]}`)); err == nil || !strings.Contains(err.Error(), "ssl_ciphers") {
		t.Fatalf("expected error for insecure cipher suite, got: %v", err)
	}

	// 4. ApplyToTLSConfig 行为校验：仅配 TLSv1.3 时 MinVersion=MaxVersion=TLS1.3
	cfg := TLSConfig{
		SSLProtocols: []string{"TLSv1.3"},
		SSLCiphers:   []string{"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"},
	}
	tc := &tls.Config{}
	cfg.ApplyToTLSConfig(tc)
	if tc.MinVersion != tls.VersionTLS13 || tc.MaxVersion != tls.VersionTLS13 {
		t.Fatalf("got Min=%x Max=%x, want TLS1.3", tc.MinVersion, tc.MaxVersion)
	}
	if len(tc.CipherSuites) != 1 || tc.CipherSuites[0] != tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 {
		t.Fatalf("unexpected CipherSuites: %v", tc.CipherSuites)
	}

	// 5. 未配置 ssl_protocols 时默认最低 TLS 1.2
	tcDef := &tls.Config{}
	TLSConfig{}.ApplyToTLSConfig(tcDef)
	if tcDef.MinVersion != tls.VersionTLS12 || tcDef.MaxVersion != 0 {
		t.Fatalf("default TLS versions: Min=%x Max=%x, want Min=TLS1.2 Max=0", tcDef.MinVersion, tcDef.MaxVersion)
	}
}
