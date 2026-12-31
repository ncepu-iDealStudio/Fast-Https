package proxy

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"hash/fnv"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const defaultFailTimeout = 10 * time.Second

// peerRuntimeState 维护单个上游节点的在途连接数与被动熔断状态（单探测半开恢复）。
type peerRuntimeState struct {
	inflight        atomic.Int64
	consecFails     atomic.Int64
	openUntilUnixNs atomic.Int64
	halfOpenProbing atomic.Bool
}

var (
	peerStateMu sync.RWMutex
	peerStates  = map[string]*peerRuntimeState{}

	wrrMu     sync.Mutex
	wrrStates = map[string]map[string]int{}
)

func getPeerState(addr string) *peerRuntimeState {
	key := metricAddr(addr)
	if key == "" {
		key = addr
	}
	peerStateMu.RLock()
	st, ok := peerStates[key]
	peerStateMu.RUnlock()
	if ok {
		return st
	}
	peerStateMu.Lock()
	defer peerStateMu.Unlock()
	if st, ok = peerStates[key]; ok {
		return st
	}
	st = &peerRuntimeState{}
	peerStates[key] = st
	return st
}

// resetLBStateForTest 供单测清空负载均衡与被动熔断状态。
func resetLBStateForTest() {
	peerStateMu.Lock()
	peerStates = map[string]*peerRuntimeState{}
	peerStateMu.Unlock()
	wrrMu.Lock()
	wrrStates = map[string]map[string]int{}
	wrrMu.Unlock()
}

// acquirePeerHealth 检查节点是否可用于本次转发：
// 健康节点直接可用；熔断冷却期满的节点通过 CAS 仅放行 1 个半开探测请求，
// 防止 100 个并发请求同时打向尚未完全恢复的节点。
func acquirePeerHealth(addr string, maxFails int, now time.Time) (ok bool, isProbe bool) {
	if maxFails <= 0 {
		return true, false
	}
	st := getPeerState(addr)
	openUntil := st.openUntilUnixNs.Load()
	if openUntil == 0 {
		return true, false
	}
	if now.UnixNano() < openUntil {
		return false, false
	}
	if st.halfOpenProbing.CompareAndSwap(false, true) {
		return true, true
	}
	return false, false
}

func recordPeerSuccess(addr string) {
	st := getPeerState(addr)
	st.consecFails.Store(0)
	st.openUntilUnixNs.Store(0)
	st.halfOpenProbing.Store(false)
}

func recordPeerFailure(addr string, u config.ProxyUpstream) {
	st := getPeerState(addr)
	defer st.halfOpenProbing.Store(false)
	if u.MaxFails <= 0 {
		return
	}
	if int(st.consecFails.Add(1)) >= u.MaxFails {
		ft := defaultFailTimeout
		if u.FailTimeout > 0 {
			ft = time.Duration(u.FailTimeout) * time.Second
		}
		st.openUntilUnixNs.Store(healthNow().Add(ft).UnixNano())
	}
}

func trackPeerInflight(addr string) func() {
	st := getPeerState(addr)
	st.inflight.Add(1)
	return func() {
		st.inflight.Add(-1)
	}
}

// orderPeers 结合 activePeers（保留 drain/undrain 语义）、被动熔断与负载均衡策略，
// 返回本次请求应尝试的上游顺序；若被选中的半开探测节点未实际尝试，由调用方通过 releaseUnused 释放探测位。
func orderPeers(cfg *listener.ListenCfg, ev *core.Event, peers []string) (ordered []string, probes map[string]bool) {
	if len(peers) < 2 {
		return peers, nil
	}
	u := cfg.ProxyUpstream
	if u.IsZero() {
		return rotatePeers(peers), nil
	}

	// 1. 过滤被动熔断中的节点（允许冷却期满的节点进入单探测半开）；
	//    若全部节点均处于熔断态，则兜底放行全部活跃节点，避免雪崩黑洞。
	now := healthNow()
	eligible := make([]string, 0, len(peers))
	if u.MaxFails > 0 {
		for _, p := range peers {
			ok, isProbe := acquirePeerHealth(p, u.MaxFails, now)
			if ok {
				eligible = append(eligible, p)
				if isProbe {
					if probes == nil {
						probes = make(map[string]bool)
					}
					probes[p] = true
				}
			}
		}
		if len(eligible) == 0 {
			// 全部冷却时保留原有兜底行为，但不能重复使用半开探测位。
			for _, p := range peers {
				if !getPeerState(p).halfOpenProbing.Load() {
					eligible = append(eligible, p)
				}
			}
		}
	} else {
		eligible = peers
	}

	// 2. 按负载均衡策略决定首选节点，其余节点按序作为故障转移备选。
	policy := strings.ToLower(strings.TrimSpace(u.Policy))
	switch policy {
	case "weighted_rr":
		return orderWeightedRR(cfg, eligible), probes
	case "least_conn":
		return orderLeastConn(eligible), probes
	case "ip_hash":
		return orderIPHash(ev, eligible), probes
	default:
		return rotatePeers(eligible), probes
	}
}

// releaseUnusedProbes 释放本次请求未尝试到的半开探测占位符。
func releaseUnusedProbes(probes map[string]bool, tried map[string]bool) {
	for addr := range probes {
		if !tried[addr] {
			getPeerState(addr).halfOpenProbing.Store(false)
		}
	}
}

func peerWeight(cfg *listener.ListenCfg, addr string) int {
	all := configuredPeers(cfg)
	for i, p := range all {
		if p == addr && i < len(cfg.ProxyUpstream.Weights) && cfg.ProxyUpstream.Weights[i] > 0 {
			return cfg.ProxyUpstream.Weights[i]
		}
	}
	return 1
}

// orderWeightedRR 实现 Nginx 平滑加权轮询（Smooth Weighted Round-Robin）。
func orderWeightedRR(cfg *listener.ListenCfg, peers []string) []string {
	if len(peers) < 2 {
		return peers
	}
	// 两个路由可能共享节点，但权重与轮询进度相互独立。
	var key strings.Builder
	key.WriteString(strconv.Itoa(cfg.ID))
	key.WriteString("\n" + cfg.ServerName + "\n" + cfg.Path)
	weights := make([]int, len(peers))
	for i, p := range peers {
		weights[i] = peerWeight(cfg, p)
		key.WriteString("\n" + p + "\t" + strconv.Itoa(weights[i]))
	}
	groupKey := key.String()
	wrrMu.Lock()
	cwMap, ok := wrrStates[groupKey]
	if !ok {
		cwMap = make(map[string]int, len(peers))
		wrrStates[groupKey] = cwMap
	}
	totalWeight := 0
	bestIdx := 0
	bestCW := 0
	for i, p := range peers {
		w := weights[i]
		totalWeight += w
		cw := cwMap[p] + w
		cwMap[p] = cw
		if i == 0 || cw > bestCW {
			bestCW = cw
			bestIdx = i
		}
	}
	cwMap[peers[bestIdx]] -= totalWeight
	wrrMu.Unlock()

	return rotateFrom(peers, bestIdx)
}

// orderLeastConn 选择当前在途连接数最少的上游作为首选。
func orderLeastConn(peers []string) []string {
	if len(peers) < 2 {
		return peers
	}
	bestIdx := 0
	bestInflight := getPeerState(peers[0]).inflight.Load()
	for i := 1; i < len(peers); i++ {
		inf := getPeerState(peers[i]).inflight.Load()
		if inf < bestInflight {
			bestInflight = inf
			bestIdx = i
		}
	}
	return rotateFrom(peers, bestIdx)
}

// orderIPHash 按客户端 IP 的 FNV-1a 哈希选择固定上游节点，保持会话粘性。
func orderIPHash(ev *core.Event, peers []string) []string {
	if len(peers) < 2 {
		return peers
	}
	clientIP := ""
	if ev != nil && ev.Conn != nil && ev.Conn.RemoteAddr() != nil {
		raw := ev.Conn.RemoteAddr().String()
		if h, _, err := net.SplitHostPort(raw); err == nil {
			clientIP = h
		} else {
			clientIP = raw
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(clientIP))
	start := int(h.Sum32() % uint32(len(peers)))
	return rotateFrom(peers, start)
}

func rotateFrom(peers []string, start int) []string {
	out := make([]string, 0, len(peers))
	out = append(out, peers[start:]...)
	out = append(out, peers[:start]...)
	return out
}
