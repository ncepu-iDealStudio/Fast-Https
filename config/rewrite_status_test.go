package config

import (
	"strings"
	"testing"
)

func TestValidateRewriteStatus(t *testing.T) {
	makeSite := func(locJSON string) string {
		return `{
			"listen": [18080],
			"server_name": "example.test",
			"location": [` + locJSON + `]
		}`
	}

	for _, code := range []string{"301", "302", "307", "308"} {
		cfgPath := writeMinimalMainConfig(t, t.TempDir(), makeSite(`{"url":"/old","type":"rewrite","rewrite":"https://example.com/new","rewrite_status":`+code+`}`))
		if err := ValidateConfigFile(cfgPath); err != nil {
			t.Fatalf("expected rewrite_status=%s to be valid, got error: %v", code, err)
		}
	}

	cfgInvalid := writeMinimalMainConfig(t, t.TempDir(), makeSite(`{"url":"/old","type":"rewrite","rewrite":"https://example.com/new","rewrite_status":200}`))
	if err := ValidateConfigFile(cfgInvalid); err == nil || !strings.Contains(err.Error(), "rewrite_status") {
		t.Fatalf("expected rewrite_status validation error for 200, got: %v", err)
	}

	cfgWrongType := writeMinimalMainConfig(t, t.TempDir(), makeSite(`{"url":"/","type":"devmod","rewrite_status":302}`))
	if err := ValidateConfigFile(cfgWrongType); err == nil || !strings.Contains(err.Error(), "rewrite_status") {
		t.Fatalf("expected rewrite_status validation error for non-rewrite type, got: %v", err)
	}

	// 内部 Rewrite 校验：合法以 / 开头，拒绝外链与 rewrite_status 混用
	cfgInternalOK := writeMinimalMainConfig(t, t.TempDir(), makeSite(`{"url":"/old","type":"rewrite","rewrite":"/new","rewrite_mode":"internal"}`))
	if err := ValidateConfigFile(cfgInternalOK); err != nil {
		t.Fatalf("expected internal rewrite to be valid, got: %v", err)
	}
	cfgInternalExt := writeMinimalMainConfig(t, t.TempDir(), makeSite(`{"url":"/old","type":"rewrite","rewrite":"https://other.com/new","rewrite_mode":"internal"}`))
	if err := ValidateConfigFile(cfgInternalExt); err == nil || !strings.Contains(err.Error(), "internal") {
		t.Fatalf("expected error for external URL in internal rewrite, got: %v", err)
	}
	cfgInternalStatus := writeMinimalMainConfig(t, t.TempDir(), makeSite(`{"url":"/old","type":"rewrite","rewrite":"/new","rewrite_mode":"internal","rewrite_status":302}`))
	if err := ValidateConfigFile(cfgInternalStatus); err == nil || !strings.Contains(err.Error(), "rewrite_status") {
		t.Fatalf("expected error for rewrite_status with internal rewrite, got: %v", err)
	}
}
