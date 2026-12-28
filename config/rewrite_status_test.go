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
}
