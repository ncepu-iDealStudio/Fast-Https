package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateProxyRealIPConfig(t *testing.T) {
	writeMain := func(proxyJSON string) string {
		dir := t.TempDir()
		p := filepath.Join(dir, "config.json")
		body := `{
			"proxy": ` + proxyJSON + `,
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

	// 1. 合法：set_real_ip_from + real_ip_header
	if err := ValidateConfigFile(writeMain(`{"real_ip_header":"X-Forwarded-For","set_real_ip_from":["10.0.0.0/8","192.168.1.1"]}`)); err != nil {
		t.Fatalf("expected valid real_ip config, got: %v", err)
	}

	// 2. 合法：real_ip_header 复用 trusted_proxies
	if err := ValidateConfigFile(writeMain(`{"real_ip_header":"X-Real-IP","trusted_proxies":["10.0.0.0/8"]}`)); err != nil {
		t.Fatalf("expected valid real_ip with trusted_proxies, got: %v", err)
	}

	// 3. 非法：配置了 real_ip_header 但既没有 set_real_ip_from 也没有 trusted_proxies（禁止盲信请求头）
	if err := ValidateConfigFile(writeMain(`{"real_ip_header":"X-Forwarded-For"}`)); err == nil || !strings.Contains(err.Error(), "real_ip_header") {
		t.Fatalf("expected error when real_ip_header has no trusted proxies, got: %v", err)
	}

	// 4. 非法：set_real_ip_from 包含非法网段
	if err := ValidateConfigFile(writeMain(`{"set_real_ip_from":["not-an-ip"]}`)); err == nil || !strings.Contains(err.Error(), "set_real_ip_from") {
		t.Fatalf("expected error for invalid CIDR in set_real_ip_from, got: %v", err)
	}
}
