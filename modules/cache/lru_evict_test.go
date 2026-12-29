package cache

import (
	"testing"
)

func TestCacheZoneLRUEvictionAndMetrics(t *testing.T) {
	cc := NewCacheContainer()
	zone := t.TempDir()

	// maxSize = 20 字节：依次写入 keyA(10B)、keyB(10B) 刚好占满。
	okA, _, _, evA := cc.admitWithPrevZone("key_aaaa", zone, 10, 20)
	cc.evictDiskEntries(evA)
	okB, _, _, evB := cc.admitWithPrevZone("key_bbbb", zone, 10, 20)
	cc.evictDiskEntries(evB)
	if !okA || !okB {
		t.Fatalf("expected keyA and keyB admitted, got okA=%v okB=%v", okA, okB)
	}
	cc.Index.Set(&CacheNode{Md5: "key_aaaa", Path: zone, Expire: 1<<31 - 1})
	cc.Index.Set(&CacheNode{Md5: "key_bbbb", Path: zone, Expire: 1<<31 - 1})

	// 访问 keyA，使 keyB 成为最久未用（LRU 尾部）。
	cc.touchLRU("key_aaaa")

	// 写入 keyC(10B)：必须主动淘汰 keyB，保留 keyA 并允许 keyC 进入。
	okC, _, _, evC := cc.admitWithPrevZone("key_cccc", zone, 10, 20)
	cc.evictDiskEntries(evC)
	if !okC {
		t.Fatal("expected keyC to be admitted via LRU eviction")
	}
	if len(evC) != 1 || evC[0] != "key_bbbb" {
		t.Fatalf("expected key_bbbb evicted, got %v", evC)
	}
	if _, exists := cc.Index.Get("key_bbbb"); exists {
		t.Fatal("evicted key_bbbb must be removed from index")
	}
	if _, exists := cc.Index.Get("key_aaaa"); !exists {
		t.Fatal("recently used key_aaaa must remain in index")
	}

	// 单条超过 maxSize（25B > 20B）直接拒绝，不清空缓存区。
	okHuge, _, _, evHuge := cc.admitWithPrevZone("key_huge", zone, 25, 20)
	if okHuge || len(evHuge) != 0 {
		t.Fatalf("entry larger than maxSize must be rejected without evicting, ok=%v ev=%v", okHuge, evHuge)
	}

	// 验证 CACHE-012 指标快照
	_, _ = cc.ReadCache("nonexistent_key") // miss + 1
	st := cc.Snapshot()
	if st.Entries != 2 || st.TotalBytes != 20 {
		t.Fatalf("unexpected capacity snapshot: %+v", st)
	}
	if st.Evictions != 1 || st.Misses != 1 {
		t.Fatalf("expected evictions=1 misses=1, got %+v", st)
	}
}
