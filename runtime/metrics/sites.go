package metrics

import (
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MaxTrackedSites 限制进程内常驻的站点统计条目上限。
// 仅在配置加载/重载时按配置站点登记，严禁由任意请求 Host 或路径动态创建。
const (
	MaxTrackedSites     = 256
	UnattributedSiteKey = "_unattributed"
)

// SiteMeta 描述一个配置站点的稳定身份与关联后端地址。
type SiteMeta struct {
	SiteKey    string
	ServerName string
	Port       string
	Upstreams  []string
}

// SiteSnapshot 是 /runtime 中单个站点的累计指标快照。
type SiteSnapshot struct {
	SiteKey      string            `json:"site_key"`
	ServerName   string            `json:"server_name"`
	Port         string            `json:"port"`
	Upstreams    []string          `json:"upstreams,omitempty"`
	Active       int64             `json:"active_requests"`
	Requests     uint64            `json:"requests_total"`
	Responses2xx uint64            `json:"responses_2xx_total"`
	Responses3xx uint64            `json:"responses_3xx_total"`
	Responses4xx uint64            `json:"responses_4xx_total"`
	Responses5xx uint64            `json:"responses_5xx_total"`
	Rejected     uint64            `json:"rejected_total"`
	CacheHits    uint64            `json:"cache_hits_total,omitempty"`
	CacheLookups uint64            `json:"cache_lookups_total,omitempty"`
	InBytes      uint64            `json:"in_bytes_total,omitempty"`
	OutBytes     uint64            `json:"out_bytes_total,omitempty"`
	Duration     DurationHistogram `json:"request_duration"`
}

// SitesSummary 是 /runtime 的 sites 分段，包含配置代次、截断标志、各站点与未归属统计。
type SitesSummary struct {
	ConfigGeneration uint64         `json:"config_generation"`
	Truncated        bool           `json:"truncated,omitempty"`
	Sites            []SiteSnapshot `json:"sites"`
	Unattributed     SiteSnapshot   `json:"unattributed"`
}

// SiteCounter 持有单个站点的原子计数器；meta 通过原子指针发布，避免热重载并发读写竞态。
type SiteCounter struct {
	meta         atomic.Pointer[SiteMeta]
	active       atomic.Int64
	requests     atomic.Uint64
	responses2xx atomic.Uint64
	responses3xx atomic.Uint64
	responses4xx atomic.Uint64
	responses5xx atomic.Uint64
	rejected     atomic.Uint64
	cacheHits    atomic.Uint64
	cacheLookups atomic.Uint64
	inBytes      atomic.Uint64
	outBytes     atomic.Uint64
	durCount     atomic.Uint64
	durBuckets   [durationInfIndex + 1]atomic.Uint64
}

type siteRegistry struct {
	byKey     map[string]*SiteCounter
	order     []*SiteCounter
	truncated bool
}

func newUnattributedCounter() *SiteCounter {
	c := &SiteCounter{}
	c.meta.Store(&SiteMeta{SiteKey: UnattributedSiteKey, ServerName: UnattributedSiteKey})
	return c
}

var (
	siteRegMu    sync.Mutex
	siteReg      atomic.Pointer[siteRegistry]
	unattributed = newUnattributedCounter()
)

// SyncConfiguredSites 在启动和 reload 时同步已配置的站点清单。
// 保留未移除站点的累计计数以保证单调性；超过 MaxTrackedSites 时截断并置 truncated=true。
func SyncConfiguredSites(metas []SiteMeta) {
	siteRegMu.Lock()
	defer siteRegMu.Unlock()

	prev := siteReg.Load()
	next := &siteRegistry{
		byKey: make(map[string]*SiteCounter, min(len(metas), MaxTrackedSites)),
		order: make([]*SiteCounter, 0, min(len(metas), MaxTrackedSites)),
	}
	seen := make(map[string]bool, len(metas))
	for _, m := range metas {
		key := strings.TrimSpace(m.SiteKey)
		if key == "" || key == UnattributedSiteKey || seen[key] {
			continue
		}
		seen[key] = true
		if len(next.order) >= MaxTrackedSites {
			next.truncated = true
			continue
		}
		var c *SiteCounter
		if prev != nil {
			c = prev.byKey[key]
		}
		if c == nil {
			c = &SiteCounter{}
		}
		metaCopy := &SiteMeta{
			SiteKey:    key,
			ServerName: m.ServerName,
			Port:       m.Port,
			Upstreams:  append([]string(nil), m.Upstreams...),
		}
		c.meta.Store(metaCopy)
		next.byKey[key] = c
		next.order = append(next.order, c)
	}
	sort.Slice(next.order, func(i, j int) bool {
		return next.order[i].loadMeta().SiteKey < next.order[j].loadMeta().SiteKey
	})
	siteReg.Store(next)
}

// SiteBegin 为匹配到具体站点的请求开始计数。未知站点键回退到 unattributed，不动态建项。
func SiteBegin(siteKey string) *SiteCounter {
	var c *SiteCounter
	if reg := siteReg.Load(); reg != nil && siteKey != "" {
		c = reg.byKey[siteKey]
	}
	if c == nil {
		c = unattributed
	}
	c.requests.Add(1)
	c.active.Add(1)
	return c
}

// End 在请求结束时归档状态码、耗时、拒绝、字节和缓存命中统计。
func (c *SiteCounter) End(firstLine string, d time.Duration, rejected bool, inBytes, outBytes uint64, cacheLookup, cacheHit bool) {
	if c == nil {
		return
	}
	c.active.Add(-1)
	c.recordOutcome(firstLine, d, rejected, inBytes, outBytes, cacheLookup, cacheHit)
}

// RecordUnattributed 记录路由匹配前即被拒绝或未命中任何站点的请求。
func RecordUnattributed(firstLine string, d time.Duration, rejected bool) {
	unattributed.requests.Add(1)
	unattributed.recordOutcome(firstLine, d, rejected, 0, 0, false, false)
}

func (c *SiteCounter) recordOutcome(firstLine string, d time.Duration, rejected bool, inBytes, outBytes uint64, cacheLookup, cacheHit bool) {
	if rejected {
		c.rejected.Add(1)
	}
	if inBytes > 0 {
		c.inBytes.Add(inBytes)
	}
	if outBytes > 0 {
		c.outBytes.Add(outBytes)
	}
	if cacheLookup {
		c.cacheLookups.Add(1)
		if cacheHit {
			c.cacheHits.Add(1)
		}
	}
	if d < 0 {
		d = 0
	}
	c.durCount.Add(1)
	c.durBuckets[durationBucketIndex(d)].Add(1)

	code, ok := ParseStatus(firstLine)
	if !ok {
		return
	}
	switch code / 100 {
	case 2:
		c.responses2xx.Add(1)
	case 3:
		c.responses3xx.Add(1)
	case 4:
		c.responses4xx.Add(1)
	case 5:
		c.responses5xx.Add(1)
	}
}

func (c *SiteCounter) loadMeta() SiteMeta {
	if m := c.meta.Load(); m != nil {
		return *m
	}
	return SiteMeta{}
}

func (c *SiteCounter) snapshot() SiteSnapshot {
	h := DurationHistogram{
		Unit:    "ms",
		Buckets: make([]DurationBucket, 0, durationInfIndex+1),
	}
	var cumulative uint64
	for i, bound := range durationBounds {
		cumulative += c.durBuckets[i].Load()
		h.Buckets = append(h.Buckets, DurationBucket{
			Le:    float64(bound.Milliseconds()),
			Count: cumulative,
		})
	}
	cumulative += c.durBuckets[durationInfIndex].Load()
	h.Buckets = append(h.Buckets, DurationBucket{
		Le:    "+Inf",
		Count: cumulative,
	})
	h.Count = cumulative
	meta := c.loadMeta()
	return SiteSnapshot{
		SiteKey:      meta.SiteKey,
		ServerName:   meta.ServerName,
		Port:         meta.Port,
		Upstreams:    append([]string(nil), meta.Upstreams...),
		Active:       c.active.Load(),
		Requests:     c.requests.Load(),
		Responses2xx: c.responses2xx.Load(),
		Responses3xx: c.responses3xx.Load(),
		Responses4xx: c.responses4xx.Load(),
		Responses5xx: c.responses5xx.Load(),
		Rejected:     c.rejected.Load(),
		CacheHits:    c.cacheHits.Load(),
		CacheLookups: c.cacheLookups.Load(),
		InBytes:      c.inBytes.Load(),
		OutBytes:     c.outBytes.Load(),
		Duration:     h,
	}
}

// SitesSnapshot 返回当前进程内已配置站点与未归属请求的统计快照。
func SitesSnapshot() *SitesSummary {
	reg := siteReg.Load()
	un := unattributed.snapshot()
	if (reg == nil || len(reg.order) == 0) && un.Requests == 0 {
		return nil
	}
	out := &SitesSummary{
		ConfigGeneration: Generation(),
		Unattributed:     un,
		Sites:            []SiteSnapshot{},
	}
	if reg != nil {
		out.Truncated = reg.truncated
		out.Sites = make([]SiteSnapshot, 0, len(reg.order))
		for _, c := range reg.order {
			out.Sites = append(out.Sites, c.snapshot())
		}
	}
	return out
}

// ResetSitesForTest 清空站点统计（仅测试使用）。
func ResetSitesForTest() {
	siteRegMu.Lock()
	siteReg.Store(nil)
	siteRegMu.Unlock()
	unattributed = newUnattributedCounter()
}
