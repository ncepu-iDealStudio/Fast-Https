package metrics

import (
	"fmt"
	"testing"
	"time"
)

func TestSiteMetricsAttributionAndCap(t *testing.T) {
	ResetSitesForTest()
	t.Cleanup(ResetSitesForTest)

	// 1. 三个站点：官网 100 次 200，API 60 次（其中 6 次 502 = 10%），后台 40 次 200 -> 整体 5xx 为 6/200 = 3%
	SyncConfiguredSites([]SiteMeta{
		{SiteKey: "www.example.com:80", ServerName: "www.example.com", Port: "80"},
		{SiteKey: "api.example.com:443", ServerName: "api.example.com", Port: "443", Upstreams: []string{"127.0.0.1:8081", "127.0.0.1:8082"}},
		{SiteKey: "admin.example.com:443", ServerName: "admin.example.com", Port: "443", Upstreams: []string{"127.0.0.1:8082"}},
	})
	for range 100 {
		c := SiteBegin("www.example.com:80")
		c.End("HTTP/1.1 200 OK", 2*time.Millisecond, false, 0, 512, true, true)
	}
	for i := range 60 {
		c := SiteBegin("api.example.com:443")
		line := "HTTP/1.1 200 OK"
		if i < 6 {
			line = "HTTP/1.1 502 Bad Gateway"
		}
		c.End(line, 15*time.Millisecond, false, 64, 256, true, false)
	}
	for range 40 {
		c := SiteBegin("admin.example.com:443")
		c.End("HTTP/1.1 200 OK", 4*time.Millisecond, false, 32, 128, false, false)
	}
	// 未知 Host 绝不动态创建常驻条目，只能落入 unattributed
	for range 5 {
		c := SiteBegin("attacker.invalid:80")
		c.End("HTTP/1.1 421 Misdirected Request", time.Millisecond, true, 0, 0, false, false)
	}

	snap := SitesSnapshot()
	if snap == nil || len(snap.Sites) != 3 || snap.Truncated {
		t.Fatalf("unexpected SitesSnapshot: %+v", snap)
	}
	byKey := map[string]SiteSnapshot{}
	for _, s := range snap.Sites {
		byKey[s.SiteKey] = s
	}
	if api := byKey["api.example.com:443"]; api.Requests != 60 || api.Responses5xx != 6 || api.Responses2xx != 54 || api.CacheLookups != 60 || api.CacheHits != 0 {
		t.Fatalf("api site snapshot mismatch: %+v", api)
	}
	if www := byKey["www.example.com:80"]; www.Requests != 100 || www.CacheHits != 100 || www.OutBytes != 51200 {
		t.Fatalf("www site snapshot mismatch: %+v", www)
	}
	if snap.Unattributed.Requests != 5 || snap.Unattributed.Rejected != 5 {
		t.Fatalf("unattributed snapshot mismatch: %+v", snap.Unattributed)
	}

	// 2. 重载仅重排顺序时，既有站点的累计计数保持单调不丢失
	SyncConfiguredSites([]SiteMeta{
		{SiteKey: "admin.example.com:443", ServerName: "admin.example.com", Port: "443", Upstreams: []string{"127.0.0.1:8082"}},
		{SiteKey: "api.example.com:443", ServerName: "api.example.com", Port: "443", Upstreams: []string{"127.0.0.1:8081"}},
		{SiteKey: "www.example.com:80", ServerName: "www.example.com", Port: "80"},
	})
	snap2 := SitesSnapshot()
	if len(snap2.Sites) != 3 || snap2.Sites[1].SiteKey != "api.example.com:443" || snap2.Sites[1].Requests != 60 {
		t.Fatalf("reload must preserve counters for unchanged sites: %+v", snap2)
	}

	// 3. 超过 MaxTrackedSites 时显式截断
	many := make([]SiteMeta, MaxTrackedSites+10)
	for i := range many {
		key := fmt.Sprintf("site-%03d.example:80", i)
		many[i] = SiteMeta{SiteKey: key, ServerName: key, Port: "80"}
	}
	SyncConfiguredSites(many)
	snap3 := SitesSnapshot()
	if len(snap3.Sites) != MaxTrackedSites || !snap3.Truncated {
		t.Fatalf("expected truncated=%v len=%d, got truncated=%v len=%d", true, MaxTrackedSites, snap3.Truncated, len(snap3.Sites))
	}
}
