package cache

import (
	"sync"
	"time"
)

// CacheIndex 是缓存条目的内存索引：缓存键 -> 元数据。
//
// 索引只需要按键增删查和全量过期扫描，map 的 O(1) 增删查完全够用，
// 有序结构反而每次写都要维护树形。过期清理协程每秒扫描一次，
// 与请求协程的读写并发，因此全部访问都持锁。
type CacheIndex struct {
	mu    sync.RWMutex
	items map[string]*CacheNode
}

// NewCacheIndex 创建一个空的缓存索引。
func NewCacheIndex() *CacheIndex {
	return &CacheIndex{items: make(map[string]*CacheNode)}
}

// Set 写入或覆盖一个索引节点。
func (idx *CacheIndex) Set(data *CacheNode) {
	idx.mu.Lock()
	idx.items[data.Md5] = data
	idx.mu.Unlock()
}

// Remove 原子摘除并返回节点，包括已过期但尚未清理磁盘文件的条目。
func (idx *CacheIndex) Remove(key string) *CacheNode {
	idx.mu.Lock()
	node := idx.items[key]
	delete(idx.items, key)
	idx.mu.Unlock()
	return node
}

// Get 按写入时确定的绝对过期时间查找索引节点，读不续期（S-02a / CACHE-004）。
// 纯只读操作使用共享读锁，消除高并发缓存读取的互斥写锁竞争；
// 若条目已过期（后台清理协程尚未扫到），直接按未命中返回。
func (idx *CacheIndex) Get(key string) (*CacheNode, bool) {
	idx.mu.RLock()
	node, found := idx.items[key]
	if !found {
		idx.mu.RUnlock()
		return nil, false
	}
	expired := int(time.Now().Unix()) >= node.Expire
	idx.mu.RUnlock()
	if expired {
		return nil, false
	}
	return node, true
}

// Touch 保留兼容签名，语义与 Get 一致：按绝对过期只读查询，不再顺延 Expire。
func (idx *CacheIndex) Touch(key string) (*CacheNode, bool) {
	return idx.Get(key)
}

// TakeExpired 取出并摘除全部已过期节点，供清理协程删除磁盘文件。
func (idx *CacheIndex) TakeExpired(now int) []*CacheNode {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	var expired []*CacheNode
	for key, node := range idx.items {
		if now >= node.Expire {
			expired = append(expired, node)
			delete(idx.items, key)
		}
	}
	return expired
}

// Len 返回当前索引条目数。
func (idx *CacheIndex) Len() int {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return len(idx.items)
}
