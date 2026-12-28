package proxy

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/listener"
	"net"
	"testing"
	"time"
)

type stubRemoteConn struct {
	net.Conn
	ip string
}

func (c stubRemoteConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(c.ip), Port: 12345}
}

func TestOrderPeersSmoothWeightedRoundRobin(t *testing.T) {
	resetLBStateForTest()
	t.Cleanup(resetLBStateForTest)

	peers := []string{"10.0.0.1:8080", "10.0.0.2:8080", "10.0.0.3:8080"}
	cfg := &listener.ListenCfg{
		ProxyPeers: peers,
		ProxyUpstream: config.ProxyUpstream{
			Policy:  "weighted_rr",
			Weights: []int{5, 1, 1},
		},
	}

	counts := map[string]int{}
	seq := make([]string, 0, 7)
	for i := 0; i < 7; i++ {
		ordered, _ := orderPeers(cfg, nil, peers)
		counts[ordered[0]]++
		seq = append(seq, ordered[0])
	}
	if counts["10.0.0.1:8080"] != 5 || counts["10.0.0.2:8080"] != 1 || counts["10.0.0.3:8080"] != 1 {
		t.Fatalf("unexpected WRR distribution: %v (seq=%v)", counts, seq)
	}
	// Nginx 平滑 WRR 不会把 5 次全连续打到同一节点（前 5 次内必有穿插）。
	allSame := true
	for i := 0; i < 5; i++ {
		if seq[i] != "10.0.0.1:8080" {
			allSame = false
			break
		}
	}
	if allSame {
		t.Fatalf("WRR was not smooth: %v", seq)
	}
}

func TestOrderPeersLeastConnAndIPHash(t *testing.T) {
	resetLBStateForTest()
	t.Cleanup(resetLBStateForTest)

	peers := []string{"10.0.0.1:8080", "10.0.0.2:8080"}
	cfgLC := &listener.ListenCfg{
		ProxyPeers:    peers,
		ProxyUpstream: config.ProxyUpstream{Policy: "least_conn"},
	}
	done1 := trackPeerInflight("10.0.0.1:8080")
	done2 := trackPeerInflight("10.0.0.1:8080")
	defer done1()
	defer done2()

	ordered, _ := orderPeers(cfgLC, nil, peers)
	if ordered[0] != "10.0.0.2:8080" {
		t.Fatalf("least_conn picked %q, want 10.0.0.2:8080", ordered[0])
	}

	// IP Hash 对同一客户端 IP 必须稳定落到同一节点
	cfgHash := &listener.ListenCfg{
		ProxyPeers:    peers,
		ProxyUpstream: config.ProxyUpstream{Policy: "ip_hash"},
	}
	ev := &core.Event{Conn: stubRemoteConn{ip: "198.51.100.42"}}
	first, _ := orderPeers(cfgHash, ev, peers)
	for i := 0; i < 5; i++ {
		next, _ := orderPeers(cfgHash, ev, peers)
		if next[0] != first[0] {
			t.Fatalf("ip_hash not sticky: got %q, want %q", next[0], first[0])
		}
	}
}

func TestPassiveCircuitBreakerAndSingleProbeHalfOpen(t *testing.T) {
	resetLBStateForTest()
	t.Cleanup(resetLBStateForTest)

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	healthNow = func() time.Time { return now }
	t.Cleanup(func() { healthNow = time.Now })

	peers := []string{"10.0.0.1:8080", "10.0.0.2:8080"}
	u := config.ProxyUpstream{Policy: "round_robin", MaxFails: 2, FailTimeout: 10}
	cfg := &listener.ListenCfg{ProxyPeers: peers, ProxyUpstream: u}

	// 1. 节点 1 连续失败 2 次 -> 触发熔断，后续请求只路由到节点 2
	recordPeerFailure("10.0.0.1:8080", u)
	recordPeerFailure("10.0.0.1:8080", u)
	for i := 0; i < 4; i++ {
		ordered, _ := orderPeers(cfg, nil, peers)
		if len(ordered) != 1 || ordered[0] != "10.0.0.2:8080" {
			t.Fatalf("during circuit open, expected only 10.0.0.2:8080, got %v", ordered)
		}
	}

	// 2. 超过 10s 冷却期 -> 仅放行 1 个半开探测，第 2 个并发请求仍跳过节点 1
	healthNow = func() time.Time { return now.Add(11 * time.Second) }
	orderedProbe, probes := orderPeers(cfg, nil, peers)
	if !probes["10.0.0.1:8080"] || len(orderedProbe) != 2 {
		t.Fatalf("expected 10.0.0.1:8080 to enter single-probe half-open, got ordered=%v probes=%v", orderedProbe, probes)
	}
	orderedConcurrent, _ := orderPeers(cfg, nil, peers)
	if len(orderedConcurrent) != 1 || orderedConcurrent[0] != "10.0.0.2:8080" {
		t.Fatalf("second concurrent request during half-open must skip 10.0.0.1:8080, got %v", orderedConcurrent)
	}

	// 3. 探测成功 -> 节点 1 彻底恢复
	recordPeerSuccess("10.0.0.1:8080")
	orderedRecovered, _ := orderPeers(cfg, nil, peers)
	if len(orderedRecovered) != 2 {
		t.Fatalf("expected both peers healthy after recovery, got %v", orderedRecovered)
	}
}
