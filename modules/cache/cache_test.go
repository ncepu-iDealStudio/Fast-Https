package cache

import (
	"encoding/gob"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteThenReadReturnsReplayableEntry(t *testing.T) {
	key := GetMd5(t.Name())
	dir := t.TempDir()
	defer discard(key)

	GCacheContainer.WriteCache(key, 60, 0, dir, CacheEntry{
		FirstLine: "HTTP/1.1 200 OK",
		Status:    200,
		Headers:   map[string]string{"Content-Type": "text/html"},
		Data:      []byte("hello"),
	})

	entry := waitEntry(t, key)
	if string(entry.Data) != "hello" {
		t.Errorf("Data = %q, want hello", entry.Data)
	}
	if entry.Status != 200 {
		t.Errorf("Status = %d, want 200", entry.Status)
	}
	if entry.FirstLine != "HTTP/1.1 200 OK" {
		t.Errorf("FirstLine = %q", entry.FirstLine)
	}
	if entry.Headers["Content-Type"] != "text/html" {
		t.Errorf("Headers = %v", entry.Headers)
	}
}

// TestReadDoesNotRefreshExpire 回归 S-02a / CACHE-004：
// 缓存按写入时确定的绝对时间过期，命中读取不得顺延 Expire，
// 且过期条目即使清理协程尚未扫描也必须立即按未命中返回。
func TestReadDoesNotRefreshExpire(t *testing.T) {
	key := GetMd5(t.Name())
	dir := t.TempDir()
	defer discard(key)

	GCacheContainer.WriteCache(key, 60, 0, dir, CacheEntry{FirstLine: "HTTP/1.1 200 OK", Status: 200, Data: []byte("x")})
	waitEntry(t, key)

	node, ok := GCacheContainer.Index.Get(key)
	if !ok {
		t.Fatal("index entry missing")
	}
	origExpire := int(time.Now().Unix()) + 10
	node.Expire = origExpire

	if _, ok := GCacheContainer.ReadCache(key); !ok {
		t.Fatal("expected a cache hit before absolute expire")
	}
	after, ok := GCacheContainer.Index.Get(key)
	if !ok {
		t.Fatal("index entry missing after hit")
	}
	if after.Expire != origExpire {
		t.Errorf("Expire changed from %d to %d on read (must stay absolute)", origExpire, after.Expire)
	}

	// 已过期条目在后台清扫前也必须立即不可读。
	node.Expire = int(time.Now().Unix()) - 1
	if _, ok := GCacheContainer.ReadCache(key); ok {
		t.Error("expired entry must return miss immediately without waiting for sweeper")
	}
}

func TestExpireCacheRemovesExpiredEntry(t *testing.T) {
	key := GetMd5(t.Name())
	dir := t.TempDir()
	defer discard(key)

	GCacheContainer.WriteCache(key, 60, 0, dir, CacheEntry{FirstLine: "HTTP/1.1 200 OK", Status: 200, Data: []byte("x")})
	entry := waitEntry(t, key)
	_ = entry

	node, ok := GCacheContainer.Index.Touch(key)
	if !ok {
		t.Fatal("index entry missing")
	}
	realPath := filepath.Join(node.Path, key)
	node.Expire = 0

	GCacheContainer.ExpireCache()

	if _, ok := GCacheContainer.ReadCache(key); ok {
		t.Error("expired entry must not be readable")
	}
	if _, err := os.Stat(realPath); !os.IsNotExist(err) {
		t.Errorf("expired file %s should be removed, got %v", realPath, err)
	}
}

func TestWriteCacheRespectsMaxSize(t *testing.T) {
	key := GetMd5(t.Name())
	dir := t.TempDir()
	defer discard(key)

	GCacheContainer.WriteCache(key, 60, 4, dir, CacheEntry{
		FirstLine: "HTTP/1.1 200 OK",
		Status:    200,
		Data:      []byte("0123456789"),
	})

	if _, ok := GCacheContainer.ReadCache(key); ok {
		t.Error("entry over max_size must not be cached")
	}
	GCacheContainer.mu.Lock()
	size, tracked := GCacheContainer.sizes[key]
	GCacheContainer.mu.Unlock()
	if tracked {
		t.Errorf("rejected write must not be accounted, got %d", size)
	}
}

func TestReadCacheMissesWhenFileIsGone(t *testing.T) {
	key := GetMd5(t.Name())
	dir := t.TempDir()
	defer discard(key)

	GCacheContainer.WriteCache(key, 60, 0, dir, CacheEntry{FirstLine: "HTTP/1.1 200 OK", Status: 200, Data: []byte("x")})
	waitEntry(t, key)

	// 热层会遮住磁盘状态，先摘掉再验证磁盘一致性
	GCacheContainer.hotRemove(key)
	node, _ := GCacheContainer.Index.Touch(key)
	if err := os.Remove(filepath.Join(node.Path, key)); err != nil {
		t.Fatal(err)
	}

	if _, ok := GCacheContainer.ReadCache(key); ok {
		t.Error("missing file must be a miss")
	}
	if _, ok := GCacheContainer.Index.Touch(key); ok {
		t.Error("index entry should be dropped after a miss")
	}
}

func TestReadCacheRejectsLegacyEntry(t *testing.T) {
	key := GetMd5(t.Name())
	dir := t.TempDir()
	defer discard(key)

	GCacheContainer.WriteCache(key, 60, 0, dir, CacheEntry{FirstLine: "HTTP/1.1 200 OK", Status: 200, Data: []byte("x")})
	waitEntry(t, key)

	// 热层会遮住磁盘状态，先摘掉再验证磁盘一致性
	GCacheContainer.hotRemove(key)
	node, _ := GCacheContainer.Index.Touch(key)
	realPath := filepath.Join(node.Path, key)

	// 旧格式条目只有 Head/Size/Data，没有状态行与头部，无法回放。
	legacy := struct {
		Head CacheHead
		Size int
		Data []byte
	}{Head: CacheHead(*node), Size: 3, Data: []byte("old")}
	file, err := os.OpenFile(realPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := gob.NewEncoder(file).Encode(legacy); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()

	if _, ok := GCacheContainer.ReadCache(key); ok {
		t.Error("legacy entry must be treated as a miss")
	}
}

// discard 清理测试写入的索引与容量记账。
func discard(key string) {
	GCacheContainer.Index.Remove(key)
	GCacheContainer.release(key)
}

// waitEntry 轮询等待异步落盘完成。
func waitEntry(t *testing.T, key string) *CacheEntry {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if entry, ok := GCacheContainer.ReadCache(key); ok {
			return entry
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("cache entry %s was never written", key)
	return nil
}
