package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fast-https/config"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxActiveProbeConcurrency = 8
	maxActiveProbeTargets     = 256
	maxActiveProbeBodyDiscard = 1024
)

// ActiveProbeResult 是单个上游节点的主动定时检测摘要。
// 与被动真实请求统计（AddrStats）与单次手测结果严格分列，不改变选路或摘除名单。
type ActiveProbeResult struct {
	GroupKey         string `json:"group_key"`
	SiteKey          string `json:"site_key"`
	Location         string `json:"location"`
	Address          string `json:"address"`
	Scheme           string `json:"scheme"`
	Path             string `json:"path"`
	Status           string `json:"status"` // "healthy" | "unhealthy" | "unknown"
	LastHTTPStatus   int    `json:"last_http_status,omitempty"`
	LatencyMS        int64  `json:"latency_ms,omitempty"`
	Phase            string `json:"phase,omitempty"` // "ok" | "dial" | "tls" | "http" | "status" | "timeout"
	Error            string `json:"error,omitempty"`
	ConsecutiveOK    int    `json:"consecutive_ok"`
	ConsecutiveFail  int    `json:"consecutive_fail"`
	LastCheckedAt    string `json:"last_checked_at,omitempty"`
	ConfigGeneration uint64 `json:"config_generation"`
}

// ProbeOnceRequest 描述一次独立的只读手动健康检测。
type ProbeOnceRequest struct {
	Address      string
	Scheme       string // "http" or "https"
	Path         string
	Host         string
	ExpectStatus []int
	Timeout      time.Duration
	ProxySSL     config.ProxySSL
}

// ProbeOnceResult 描述单次手测的耗时、状态码与失败阶段。
// 手测不保存配置、不改动定时检测连续计数、也不触发告警。
type ProbeOnceResult struct {
	Address    string `json:"address"`
	Scheme     string `json:"scheme"`
	Path       string `json:"path"`
	OK         bool   `json:"ok"`
	HTTPStatus int    `json:"http_status,omitempty"`
	LatencyMS  int64  `json:"latency_ms"`
	Phase      string `json:"phase"`
	Error      string `json:"error,omitempty"`
	CheckedAt  string `json:"checked_at"`
}

type activeProbeTarget struct {
	key                string
	groupKey           string
	siteKey            string
	location           string
	address            string
	scheme             string
	host               string
	path               string
	expectStatus       []int
	interval           time.Duration
	timeout            time.Duration
	unhealthyThreshold int
	healthyThreshold   int
	proxySSL           config.ProxySSL
	generation         uint64
}

type activeProbeState struct {
	target activeProbeTarget
	result ActiveProbeResult
	cancel context.CancelFunc
	inUse  atomic.Bool
}

type activeProbeManager struct {
	mu      sync.Mutex
	gen     uint64
	sem     chan struct{}
	targets map[string]*activeProbeState
	doneWg  sync.WaitGroup
}

var probeMgr = &activeProbeManager{
	sem:     make(chan struct{}, maxActiveProbeConcurrency),
	targets: map[string]*activeProbeState{},
}

// SyncActiveProbes 按当前生效配置启动、重载或停止后台主动健康探测任务。
// 每次调用递增配置代次，旧代次在途探测返回的结果会被丢弃，不污染新配置。
func SyncActiveProbes(cfg *config.Fast_Https) {
	// 上游配置重新发布后，旧路由和权重不再占用轮询状态。
	wrrMu.Lock()
	clear(wrrStates)
	wrrMu.Unlock()
	desired := collectActiveProbeTargets(cfg)

	probeMgr.mu.Lock()
	probeMgr.gen++
	gen := probeMgr.gen
	// 停止并移除旧任务（配置变更或关闭检测后立即取消，不再发起新请求）
	for k, st := range probeMgr.targets {
		st.cancel()
		delete(probeMgr.targets, k)
	}
	for i, tgt := range desired {
		tgt.generation = gen
		ctx, cancel := context.WithCancel(context.Background())
		st := &activeProbeState{
			target: tgt,
			result: ActiveProbeResult{
				GroupKey:         tgt.groupKey,
				SiteKey:          tgt.siteKey,
				Location:         tgt.location,
				Address:          tgt.address,
				Scheme:           tgt.scheme,
				Path:             tgt.path,
				Status:           "unknown",
				ConfigGeneration: gen,
			},
			cancel: cancel,
		}
		probeMgr.targets[tgt.key] = st
		// 错峰启动，避免配置重载后瞬间并发打满所有后端
		stagger := time.Duration(i%8) * 50 * time.Millisecond
		probeMgr.doneWg.Add(1)
		go probeMgr.runTarget(ctx, st, stagger)
	}
	probeMgr.mu.Unlock()
}

// StopActiveProbes 停止全部后台主动健康探测任务并等待退出。
func StopActiveProbes() {
	probeMgr.mu.Lock()
	probeMgr.gen++
	for k, st := range probeMgr.targets {
		st.cancel()
		delete(probeMgr.targets, k)
	}
	probeMgr.mu.Unlock()
	probeMgr.doneWg.Wait()
}

// ActiveProbeSnapshot 返回当前所有启用主动检测的上游节点摘要副本（按 key 稳定排序）。
func ActiveProbeSnapshot() []ActiveProbeResult {
	probeMgr.mu.Lock()
	defer probeMgr.mu.Unlock()
	if len(probeMgr.targets) == 0 {
		return nil
	}
	keys := make([]string, 0, len(probeMgr.targets))
	for k := range probeMgr.targets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]ActiveProbeResult, 0, len(keys))
	for _, k := range keys {
		out = append(out, probeMgr.targets[k].result)
	}
	return out
}

func (m *activeProbeManager) runTarget(ctx context.Context, st *activeProbeState, stagger time.Duration) {
	defer m.doneWg.Done()
	if stagger > 0 {
		t := time.NewTimer(stagger)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
	m.probeScheduled(ctx, st)
	ticker := time.NewTicker(st.target.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.probeScheduled(ctx, st)
		}
	}
}

func (m *activeProbeManager) probeScheduled(ctx context.Context, st *activeProbeState) {
	// 同一目标绝不重叠探测
	if !st.inUse.CompareAndSwap(false, true) {
		return
	}
	defer st.inUse.Store(false)

	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		return
	}

	res := ProbeOnce(ctx, ProbeOnceRequest{
		Address:      st.target.address,
		Scheme:       st.target.scheme,
		Path:         st.target.path,
		Host:         st.target.host,
		ExpectStatus: st.target.expectStatus,
		Timeout:      st.target.timeout,
		ProxySSL:     st.target.proxySSL,
	})
	if ctx.Err() != nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	// 丢弃重载前旧代次的迟到结果
	if m.gen != st.target.generation || m.targets[st.target.key] != st {
		return
	}
	r := &st.result
	r.LastHTTPStatus = res.HTTPStatus
	r.LatencyMS = res.LatencyMS
	r.Phase = res.Phase
	r.Error = res.Error
	r.LastCheckedAt = res.CheckedAt
	if res.OK {
		r.ConsecutiveOK++
		r.ConsecutiveFail = 0
		if r.ConsecutiveOK >= st.target.healthyThreshold {
			r.Status = "healthy"
		}
	} else {
		r.ConsecutiveFail++
		r.ConsecutiveOK = 0
		if r.ConsecutiveFail >= st.target.unhealthyThreshold {
			r.Status = "unhealthy"
		}
	}
}

// ProbeOnce 执行一次完全隔离的只读 HTTP(S) 健康探测：
// - 只发无副作用 GET 相对路径；
// - 禁用重定向、禁用环境代理、不转发访客凭据、不保存响应正文；
// - 绝不污染被动健康计数、业务流量统计、缓存或摘除名单。
func ProbeOnce(ctx context.Context, req ProbeOnceRequest) ProbeOnceResult {
	scheme := strings.ToLower(strings.TrimSpace(req.Scheme))
	if scheme != "https" {
		scheme = "http"
	}
	addr := NormalizePeer(req.Address)
	path := strings.TrimSpace(req.Path)
	out := ProbeOnceResult{
		Address:   addr,
		Scheme:    scheme,
		Path:      path,
		CheckedAt: healthNow().UTC().Format(time.RFC3339Nano),
	}
	if addr == "" {
		out.Phase = "config"
		out.Error = "invalid upstream address"
		return out
	}
	if !isSafeProbePath(path) {
		out.Phase = "config"
		out.Error = "probe path must be a safe relative path starting with '/'"
		return out
	}
	expect := req.ExpectStatus
	if len(expect) == 0 {
		expect = []int{http.StatusOK}
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = time.Second
	}

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var tlsCfg *tls.Config
	if scheme == "https" {
		var err error
		tlsCfg, err = buildUpstreamTLSConfig(addr, req.ProxySSL)
		if err != nil {
			out.Phase = "tls"
			out.Error = err.Error()
			return out
		}
	}

	dialer := &net.Dialer{Timeout: timeout}
	tr := &http.Transport{
		Proxy:                 nil, // 显式禁用环境代理，防止绕行外部代理
		DialContext:           dialer.DialContext,
		TLSClientConfig:       tlsCfg,
		DisableKeepAlives:     true,
		ForceAttemptHTTP2:     false,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// 严禁跟随重定向，避免 SSRF 或误将 302 登录页视为健康
			return http.ErrUseLastResponse
		},
	}

	httpReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, scheme+"://"+addr+path, nil)
	if err != nil {
		out.Phase = "config"
		out.Error = err.Error()
		return out
	}
	if host := strings.TrimSpace(req.Host); host != "" {
		httpReq.Host = host
	}
	httpReq.Header.Set("User-Agent", "fast-https-health-probe")

	start := time.Now()
	resp, err := client.Do(httpReq)
	out.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		out.Phase = classifyProbeError(err)
		out.Error = err.Error()
		return out
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, maxActiveProbeBodyDiscard)

	out.HTTPStatus = resp.StatusCode
	if slices.Contains(expect, resp.StatusCode) {
		out.OK = true
		out.Phase = "ok"
		return out
	}
	out.Phase = "status"
	out.Error = fmt.Sprintf("unexpected HTTP status %d", resp.StatusCode)
	return out
}

func isSafeProbePath(path string) bool {
	return strings.HasPrefix(path, "/") &&
		!strings.HasPrefix(path, "//") &&
		!strings.Contains(path, "://") &&
		!strings.ContainsAny(path, " \t\r\n#") &&
		!strings.Contains(path, "..")
}

func classifyProbeError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	var x509Unknown x509.UnknownAuthorityError
	var x509Host x509.HostnameError
	var x509Cert x509.CertificateInvalidError
	var tlsRecord tls.RecordHeaderError
	if errors.As(err, &x509Unknown) || errors.As(err, &x509Host) || errors.As(err, &x509Cert) || errors.As(err, &tlsRecord) ||
		strings.Contains(strings.ToLower(err.Error()), "tls:") || strings.Contains(strings.ToLower(err.Error()), "x509:") {
		return "tls"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return "dial"
	}
	return "http"
}

func collectActiveProbeTargets(cfg *config.Fast_Https) []activeProbeTarget {
	if cfg == nil {
		return nil
	}
	var out []activeProbeTarget
	seen := map[string]struct{}{}
	for _, srv := range cfg.Servers {
		siteKey := primarySiteKey(srv)
		for _, p := range srv.Path {
			if (p.PathType != config.PROXY_HTTP && p.PathType != config.PROXY_HTTPS) || !p.HealthCheck.Enabled {
				continue
			}
			path := strings.TrimSpace(p.HealthCheck.Path)
			if !isSafeProbePath(path) {
				continue
			}
			scheme := "http"
			if p.PathType == config.PROXY_HTTPS {
				scheme = "https"
			}
			interval := time.Duration(p.HealthCheck.IntervalSec) * time.Second
			if interval <= 0 {
				interval = 5 * time.Second
			}
			timeout := time.Duration(p.HealthCheck.TimeoutMS) * time.Millisecond
			if timeout <= 0 {
				timeout = time.Second
			}
			if timeout >= interval {
				timeout = interval / 2
			}
			unhealthy := p.HealthCheck.UnhealthyThreshold
			if unhealthy <= 0 {
				unhealthy = 3
			}
			healthy := p.HealthCheck.HealthyThreshold
			if healthy <= 0 {
				healthy = 2
			}
			expect := p.HealthCheck.ExpectStatus
			if len(expect) == 0 {
				expect = []int{http.StatusOK}
			}
			host := strings.TrimSpace(p.HealthCheck.Host)
			if host == "" {
				for _, h := range p.ProxySetHeader {
					if strings.EqualFold(h.HeaderKey, "Host") && strings.TrimSpace(h.HeaderValue) != "" && !strings.HasPrefix(strings.TrimSpace(h.HeaderValue), "$") {
						host = strings.TrimSpace(h.HeaderValue)
						break
					}
				}
			}
			peers := p.ProxyPeers
			if len(peers) == 0 && p.ProxyData != "" {
				peers = []string{p.ProxyData}
			}
			groupKey := siteKey + " " + p.PathName
			for _, rawPeer := range peers {
				addr := NormalizePeer(rawPeer)
				if addr == "" {
					continue
				}
				targetKey := groupKey + "|" + scheme + "|" + addr
				if _, dup := seen[targetKey]; dup {
					continue
				}
				if len(out) >= maxActiveProbeTargets {
					return out
				}
				seen[targetKey] = struct{}{}
				out = append(out, activeProbeTarget{
					key:                targetKey,
					groupKey:           groupKey,
					siteKey:            siteKey,
					location:           p.PathName,
					address:            addr,
					scheme:             scheme,
					host:               host,
					path:               path,
					expectStatus:       append([]int(nil), expect...),
					interval:           interval,
					timeout:            timeout,
					unhealthyThreshold: unhealthy,
					healthyThreshold:   healthy,
					proxySSL:           p.ProxySSL,
				})
			}
		}
	}
	return out
}

func primarySiteKey(srv config.Server) string {
	name := strings.TrimSpace(srv.ServerName)
	if fields := strings.Fields(name); len(fields) > 0 {
		name = fields[0]
	}
	if name == "" {
		name = "default"
	}
	port := ""
	if fields := strings.Fields(srv.Listen); len(fields) > 0 {
		port = strings.TrimPrefix(fields[0], ":")
	}
	if port == "" {
		return name
	}
	return name + ":" + port
}
