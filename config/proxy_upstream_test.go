package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateLocationProxyUpstream(t *testing.T) {
	writeCfg := func(locJSON string) string {
		dir := t.TempDir()
		p := filepath.Join(dir, "config.json")
		body := `{
			"http": {
				"server": [{
					"listen": [18080],
					"server_name": "example.test",
					"location": [` + locJSON + `]
				}]
			}
		}`
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 合法配置
	if err := ValidateConfigFile(writeCfg(`{"url":"/api","type":"proxy","proxy_pass":["http://127.0.0.1:9001","http://127.0.0.1:9002"],"proxy_upstream":{"policy":"weighted_rr","weights":[3,1],"max_fails":3,"fail_timeout":10}}`)); err != nil {
		t.Fatalf("expected valid proxy_upstream, got: %v", err)
	}

	// 非法策略名
	if err := ValidateConfigFile(writeCfg(`{"url":"/api","type":"proxy","proxy_pass":["http://127.0.0.1:9001"],"proxy_upstream":{"policy":"random_invalid"}}`)); err == nil || !strings.Contains(err.Error(), "policy") {
		t.Fatalf("expected invalid policy error, got: %v", err)
	}

	// 权重数量超过上游数量
	if err := ValidateConfigFile(writeCfg(`{"url":"/api","type":"proxy","proxy_pass":["http://127.0.0.1:9001"],"proxy_upstream":{"policy":"weighted_rr","weights":[3,1]}}`)); err == nil || !strings.Contains(err.Error(), "weights") {
		t.Fatalf("expected weights count error, got: %v", err)
	}

	// 非 proxy 类型禁止配置 proxy_upstream
	if err := ValidateConfigFile(writeCfg(`{"url":"/","type":"devmod","proxy_upstream":{"policy":"least_conn"}}`)); err == nil || !strings.Contains(err.Error(), "proxy_upstream") {
		t.Fatalf("expected error for proxy_upstream on devmod, got: %v", err)
	}
}
