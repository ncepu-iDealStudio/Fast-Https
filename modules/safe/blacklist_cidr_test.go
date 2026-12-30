package safe

import (
	"strings"
	"testing"
)

func TestBlacklistCIDRNoExpansionAndMatches(t *testing.T) {
	bl := NewBlacklist()

	// 10.0.0.0/8 包含 1677 万个 IPv4 地址，2001:db8::/32 包含 2^96 个 IPv6 地址；
	// 必须直接按前缀保存，不能展开成单个 IP 导致 OOM。
	if err := bl.Add(BlacklistSourceConfig, "10.0.0.0/8"); err != nil {
		t.Fatalf("Add IPv4 /8 CIDR failed: %v", err)
	}
	if err := bl.Add(BlacklistSourceConfig, "2001:db8::/32"); err != nil {
		t.Fatalf("Add IPv6 /32 CIDR failed: %v", err)
	}
	if len(bl.ipSet) != 0 {
		t.Fatalf("CIDR must not expand into ipSet, got len=%d", len(bl.ipSet))
	}

	if !bl.Contains("10.123.45.67") {
		t.Fatal("10.123.45.67 should match 10.0.0.0/8")
	}
	if !bl.Contains("::ffff:10.1.2.3") {
		t.Fatal("IPv4-mapped IPv6 ::ffff:10.1.2.3 should match 10.0.0.0/8")
	}
	if bl.Contains("11.0.0.1") {
		t.Fatal("11.0.0.1 must not match 10.0.0.0/8")
	}
	if !bl.Contains("2001:db8:abcd::1") {
		t.Fatal("2001:db8:abcd::1 should match 2001:db8::/32")
	}
	if bl.Contains("2001:db9::1") {
		t.Fatal("2001:db9::1 must not match 2001:db8::/32")
	}

	// 移除 CIDR 后不再命中。
	if err := bl.Remove("10.0.0.0/8"); err != nil {
		t.Fatalf("Remove CIDR failed: %v", err)
	}
	if bl.Contains("10.123.45.67") {
		t.Fatal("removed CIDR should no longer match")
	}
}

func TestBlacklistRejectsOversizedCombinedRanges(t *testing.T) {
	bl := NewBlacklist()
	// 两段各 40000 个 IP 组合在一条录入中超过 65536 上限，必须拒绝。
	combined := "192.168.0.0-192.168.156.63,192.169.0.0-192.169.156.63"
	err := bl.Add(BlacklistSourceConfig, combined)
	if err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected cap error for oversized combined range, got: %v", err)
	}
}
