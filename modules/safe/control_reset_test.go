package safe

import (
	"testing"

	"fast-https/config"
)

func TestControlRateLimitOwnedSurvivesReloadAndClearsToConfig(t *testing.T) {
	resetOverlay(t)
	prevLimit := config.Current().Limit
	config.Current().Limit.Rate = 25
	config.Current().Limit.Burst = 10
	t.Cleanup(func() {
		config.Current().Limit = prevLimit
		_ = ClearGlobalRateLimit("test_cleanup")
	})
	limitInit()

	before := GetGlobalRateLimitControl()
	if before.OverlayActive || before.Rate != 25 || before.Burst != 10 || before.ConfigRate != 25 || before.ConfigBurst != 10 {
		t.Fatalf("initial control state = %+v, want inherited 25/10 without overlay", before)
	}

	if err := SetGlobalRateLimitOwned(8, 4, "adj:test_1"); err != nil {
		t.Fatal(err)
	}
	afterSet := GetGlobalRateLimitControl()
	if !afterSet.OverlayActive || afterSet.Rate != 8 || afterSet.Burst != 4 || afterSet.Owner != "adj:test_1" {
		t.Fatalf("after owned set = %+v", afterSet)
	}

	// reload 后运行时覆盖和所有者都保留，同时磁盘配置值反映新配置。
	config.Current().Limit.Rate = 40
	config.Current().Limit.Burst = 15
	limitInit()
	afterReload := GetGlobalRateLimitControl()
	if !afterReload.OverlayActive || afterReload.Rate != 8 || afterReload.Burst != 4 || afterReload.Owner != "adj:test_1" || afterReload.ConfigRate != 40 || afterReload.ConfigBurst != 15 {
		t.Fatalf("after reload = %+v", afterReload)
	}

	// 外部（管理员）直接调用 SetGlobalRateLimit 修改参数后，Owner 立即识别为 external。
	if err := SetGlobalRateLimit(12, 6); err != nil {
		t.Fatal(err)
	}
	drifted := GetGlobalRateLimitControl()
	if !drifted.OverlayActive || drifted.Rate != 12 || drifted.Burst != 6 || drifted.Owner != "external" {
		t.Fatalf("after external change = %+v, want owner=external", drifted)
	}

	// ClearGlobalRateLimit 恢复继承磁盘配置 40/15。
	if err := ClearGlobalRateLimit("adj:test_1"); err != nil {
		t.Fatal(err)
	}
	restored := GetGlobalRateLimitControl()
	if restored.OverlayActive || restored.Rate != 40 || restored.Burst != 15 || restored.Owner != "" {
		t.Fatalf("after clear = %+v, want inherited 40/15", restored)
	}

	// 若磁盘配置原本不限流（0/0），ClearGlobalRateLimit 恢复为不限流。
	config.Current().Limit.Rate = 0
	config.Current().Limit.Burst = 0
	if err := SetGlobalRateLimitOwned(5, 2, "adj:test_2"); err != nil {
		t.Fatal(err)
	}
	if err := ClearGlobalRateLimit("adj:test_2"); err != nil {
		t.Fatal(err)
	}
	unlimited := GetGlobalRateLimitControl()
	if unlimited.OverlayActive || unlimited.Rate != 0 || unlimited.Burst != 0 {
		t.Fatalf("after clear to unlimited = %+v", unlimited)
	}
	if !g_ips.allow("198.51.100.1") || !g_ips.allow("198.51.100.1") || !g_ips.allow("198.51.100.1") {
		t.Fatal("unlimited inherited state should allow all requests")
	}
}
