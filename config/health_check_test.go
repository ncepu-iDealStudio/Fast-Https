package config_test

import (
	"fast-https/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateLocationHealthCheck(t *testing.T) {
	writeCfg := func(loc string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "fast-https.json")
		body := `{"http":{"server":[{"listen":"18080","server_name":"api.example.com","location":[` + loc + `]}]}}`
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. 合法 HTTP 反向代理主动健康检查
	okPath := writeCfg(`{"url":"/api","type":"proxy","proxy_pass":"http://127.0.0.1:9001","health_check":{"enabled":true,"path":"/health","expect_status":[200,204],"interval_seconds":5,"timeout_ms":1000,"unhealthy_threshold":3,"healthy_threshold":2}}`)
	if err := config.ValidateConfigFile(okPath); err != nil {
		t.Fatalf("valid health_check failed: %v", err)
	}

	// 2. 启用但缺少 path
	if err := config.ValidateConfigFile(writeCfg(`{"url":"/api","type":"proxy","proxy_pass":"http://127.0.0.1:9001","health_check":{"enabled":true}}`)); err == nil || !strings.Contains(err.Error(), "health_check.path") {
		t.Fatalf("expected missing path error, got %v", err)
	}

	// 3. 含完整 URL 的 path 必须拒绝
	if err := config.ValidateConfigFile(writeCfg(`{"url":"/api","type":"proxy","proxy_pass":"http://127.0.0.1:9001","health_check":{"enabled":true,"path":"http://evil/health"}}`)); err == nil {
		t.Fatal("expected unsafe path error")
	}

	// 4. 超时 >= 间隔必须拒绝
	if err := config.ValidateConfigFile(writeCfg(`{"url":"/api","type":"proxy","proxy_pass":"http://127.0.0.1:9001","health_check":{"enabled":true,"path":"/health","interval_seconds":2,"timeout_ms":2000}}`)); err == nil || !strings.Contains(err.Error(), "timeout_ms") {
		t.Fatalf("expected timeout >= interval error, got %v", err)
	}

	// 5. 静态站点禁止配置 health_check
	if err := config.ValidateConfigFile(writeCfg(`{"url":"/","type":"local","root":".","health_check":{"enabled":true,"path":"/health"}}`)); err == nil {
		t.Fatal("expected local location health_check rejection")
	}
}
