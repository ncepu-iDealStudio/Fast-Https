package safe

import (
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"fast-https/core"
)

// S-12a：Location 计数限流容量耗尽后必须 fail-closed 拒绝新 IP，不能静默放行。
func TestCountLimitCapacityExhaustionFailClosed(t *testing.T) {
	before := Snapshot().LocationCapacityRejected
	cl := NewCountLimit(0, 10, 2)

	if !cl.Insert("10.0.0.1") {
		t.Fatal("first IP should be allowed")
	}
	if !cl.Insert("10.0.0.2") {
		t.Fatal("second IP should be allowed")
	}
	// 容量已满（size=2），新 IP 必须被拒绝
	if cl.Insert("10.0.0.3") {
		t.Fatal("new IP must be rejected when CountLimit capacity is exhausted (S-12a)")
	}
	// 已存在的 IP 仍在配额内，应继续按正常配额计数
	if !cl.Insert("10.0.0.1") {
		t.Fatal("existing IP within rate should still be allowed")
	}
	if after := Snapshot().LocationCapacityRejected; after <= before {
		t.Fatalf("LocationCapacityRejected did not increment: before=%d after=%d", before, after)
	}
}

// IPv4、IPv6 及 IPv4-mapped IPv6 识别一致性。
func TestIPv4AndIPv6NormalizationConsistency(t *testing.T) {
	bl := NewBlacklist()
	if err := bl.Add(BlacklistSourceConfig, "192.0.2.10"); err != nil {
		t.Fatal(err)
	}
	if !bl.Contains("192.0.2.10") {
		t.Fatal("exact IPv4 should match")
	}
	if !bl.Contains("::ffff:192.0.2.10") {
		t.Fatal("IPv4-mapped IPv6 must match IPv4 blacklist entry")
	}
	if !bl.Contains("[::ffff:192.0.2.10]:44321") {
		t.Fatal("bracketed IPv4-mapped IPv6 with port must match")
	}

	if err := bl.Add(BlacklistSourceConfig, "2001:0db8:0000:0000::0001"); err != nil {
		t.Fatal(err)
	}
	if !bl.Contains("2001:db8::1") {
		t.Fatal("compressed IPv6 must match expanded IPv6 blacklist entry")
	}

	ev := &core.Event{Conn: &fakeAddrConn{addr: &net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.10"), Port: 12345}}}
	if got := RemoteIP(ev); got != "192.0.2.10" {
		t.Fatalf("RemoteIP = %q, want 192.0.2.10", got)
	}
}

// 并发安全与高基数 IP 桶不无限膨胀测试。
func TestIPLimitersConcurrentAndSweep(t *testing.T) {
	il := &ipLimiters{
		limiters: make(map[string]*ipLimiter),
		rate:     everyFromRate(100),
		burst:    10,
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				il.allow(fmt.Sprintf("10.0.%d.%d", id, i%20))
			}
		}(g)
	}
	wg.Wait()

	// 模拟过期回收
	il.mu.Lock()
	for _, l := range il.limiters {
		l.lastSeen = time.Now().Add(-limiterIdleTTL - time.Second)
	}
	il.sweepLocked(time.Now())
	remaining := len(il.limiters)
	il.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 buckets after sweep, got %d", remaining)
	}
}

type fakeAddrConn struct {
	net.Conn
	addr net.Addr
}

func (f *fakeAddrConn) RemoteAddr() net.Addr { return f.addr }
