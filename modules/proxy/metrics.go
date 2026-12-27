package proxy

import (
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fast-https/config"
)

const maxUpstreamAddrs = 64

// healthWindow 是判断“当前”健康所用的最近一段时间。窗口外的失败只留在累计计数里。
const healthWindow = time.Minute

// healthNow 让测试把失败和恢复放进或移出窗口。
var healthNow = time.Now

var (
	dialFailTotal    atomic.Uint64
	sendTimeoutTotal atomic.Uint64
	readTimeoutTotal atomic.Uint64

	addrMu sync.Mutex
	byAddr = map[string]*addrCounters{}
)

type addrCounters struct {
	lastHTTP atomic.Int64
	dial     atomic.Uint64
	send     atomic.Uint64
	read     atomic.Uint64
	samples  atomic.Uint64
	consec   atomic.Uint64
	lastOK   atomic.Int64
	lastFail atomic.Int64
}

func noteDialFail(addr string) {
	dialFailTotal.Add(1)
	noteAddr(metricAddr(addr), func(c *addrCounters) {
		c.dial.Add(1)
		noteFailure(c)
	})
}

func noteSendTimeout(addr string) {
	sendTimeoutTotal.Add(1)
	noteAddr(metricAddr(addr), func(c *addrCounters) {
		c.send.Add(1)
		noteFailure(c)
	})
}

func noteReadTimeout(addr string) {
	readTimeoutTotal.Add(1)
	noteAddr(metricAddr(addr), func(c *addrCounters) {
		c.read.Add(1)
		noteFailure(c)
	})
}

// noteUpstreamOK 记录一次已经拿到上游响应的请求。拨号或超时失败不走这里。
// 状态码不参与判断：能读完响应就是网络成功。
func noteUpstreamOK(addr string) { noteHTTPResponse(addr, 200) }
func noteHTTPResponse(addr string, status int) {
	noteAddr(metricAddr(addr), func(c *addrCounters) {
		c.samples.Add(1)
		c.lastHTTP.Store(int64(status))
		c.consec.Store(0)
		c.lastOK.Store(healthNow().UnixNano())
	})
}

func noteFailure(c *addrCounters) {
	c.samples.Add(1)
	c.consec.Add(1)
	c.lastFail.Store(healthNow().UnixNano())
}

func noteAddr(host string, add func(*addrCounters)) {
	if host == "" {
		return
	}
	addrMu.Lock()
	c, ok := byAddr[host]
	if !ok {
		if len(byAddr) >= maxUpstreamAddrs {
			addrMu.Unlock()
			return
		}
		c = &addrCounters{}
		byAddr[host] = c
	}
	addrMu.Unlock()
	add(c)
}

// metricAddr 取出 host:port。去掉协议、路径和用户信息，快照里不出现口令。
func metricAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	raw := addr
	if !strings.Contains(addr, "://") {
		raw = "//" + addr
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// AddrStats 是一个上游地址上的失败计数。
type AddrStats struct {
	LastHTTPStatus   int    `json:"last_http_status,omitempty"`
	Address          string `json:"address"`
	DialFailTotal    uint64 `json:"dial_fail_total"`
	SendTimeoutTotal uint64 `json:"send_timeout_total"`
	ReadTimeoutTotal uint64 `json:"read_timeout_total"`
	Healthy          bool   `json:"healthy"`
	// Health 是最近一分钟的网络健康：拨号、发送和读取是否成功。
	// 收到 HTTP 响应就算成功，包括 4xx 和 5xx。它不是业务健康，也不能单凭 5xx 比例摘除地址。
	// Healthy 只在 Health 为 healthy 时为 true。累计失败次数不单独决定它。
	Health  string `json:"health"`
	Drained bool   `json:"drained"`
	// LocationIDs identify proxy locations within this snapshot only.
	LocationIDs []int `json:"location_ids,omitempty"`
}

// Stats 是 /runtime 的 upstream 分段。没有代理流量时各字段为 0，那是真实的零。
// 四个总和等于已列出地址之和，再加上超出上限后只进总数的部分。
type Stats struct {
	DialFailTotal    uint64              `json:"dial_fail_total"`
	SendTimeoutTotal uint64              `json:"send_timeout_total"`
	ReadTimeoutTotal uint64              `json:"read_timeout_total"`
	IdleConns        int64               `json:"idle_conns"`
	Upstreams        []AddrStats         `json:"upstreams,omitempty"`
	ActiveProbes     []ActiveProbeResult `json:"active_probes,omitempty"`
}

// Snapshot 供组合根挂进 /runtime。始终 ok=true。
func Snapshot() (Stats, bool) {
	addrMu.Lock()
	counters := make(map[string]*addrCounters, len(byAddr))
	for host, c := range byAddr {
		counters[host] = c
	}
	addrMu.Unlock()

	drained, err := loadDrained()
	if err != nil {
		return Stats{}, false
	}
	seen := map[string]struct{}{}
	var hosts []string
	addHost := func(host string) {
		if host == "" {
			return
		}
		if _, ok := seen[host]; ok {
			return
		}
		if len(seen) >= maxUpstreamAddrs {
			return
		}
		seen[host] = struct{}{}
		hosts = append(hosts, host)
	}
	locations := map[string][]int{}
	visitConfiguredPeers(func(host string, id int) {
		addHost(host)
		if _, listed := seen[host]; listed {
			ids := locations[host]
			if len(ids) == 0 || ids[len(ids)-1] != id {
				locations[host] = append(ids, id)
			}
		}
	})
	for host := range counters {
		addHost(host)
	}
	sort.Strings(hosts)

	now := healthNow()
	var rows []AddrStats
	if len(hosts) > 0 {
		rows = make([]AddrStats, 0, len(hosts))
		for _, host := range hosts {
			c := counters[host]
			state := healthState(c, now)
			_, isDrained := drained[host]
			row := AddrStats{Address: host, Health: state, Healthy: state == "healthy", Drained: isDrained, LocationIDs: locations[host]}
			if c != nil {
				row.LastHTTPStatus = int(c.lastHTTP.Load())
				row.DialFailTotal = c.dial.Load()
				row.SendTimeoutTotal = c.send.Load()
				row.ReadTimeoutTotal = c.read.Load()
			}
			rows = append(rows, row)
		}
	}
	return Stats{
		DialFailTotal:    dialFailTotal.Load(),
		SendTimeoutTotal: sendTimeoutTotal.Load(),
		ReadTimeoutTotal: readTimeoutTotal.Load(),
		IdleConns:        upstreamPool().idleCount.Load(),
		Upstreams:        rows,
		ActiveProbes:     ActiveProbeSnapshot(),
	}, true
}

func healthState(c *addrCounters, now time.Time) string {
	if c == nil || c.samples.Load() == 0 {
		return "unknown"
	}
	okAt := c.lastOK.Load()
	failAt := c.lastFail.Load()
	okRecent := okAt > 0 && now.Sub(time.Unix(0, okAt)) <= healthWindow
	failRecent := failAt > 0 && now.Sub(time.Unix(0, failAt)) <= healthWindow
	if okRecent && (!failRecent || okAt >= failAt) {
		return "healthy"
	}
	if failRecent && c.consec.Load() > 0 && (!okRecent || failAt > okAt) {
		return "unhealthy"
	}
	return "unknown"
}

func visitConfiguredPeers(visit func(string, int)) {
	cfg := config.Current()
	if cfg == nil {
		return
	}
	id := 0
	for _, server := range cfg.Servers {
		for _, path := range server.Path {
			if path.PathType != config.PROXY_HTTP && path.PathType != config.PROXY_HTTPS {
				continue
			}
			id++
			peers := path.ProxyPeers
			if len(peers) == 0 {
				peers = []string{path.ProxyData}
			}
			for _, peer := range peers {
				visit(metricAddr(peer), id)
			}
		}
	}
}

// ResetMetricsForTest 清空上游失败计数。空闲连接数是池的当前值，不清。
func ResetMetricsForTest() {
	dialFailTotal.Store(0)
	sendTimeoutTotal.Store(0)
	readTimeoutTotal.Store(0)
	addrMu.Lock()
	byAddr = map[string]*addrCounters{}
	addrMu.Unlock()
}
