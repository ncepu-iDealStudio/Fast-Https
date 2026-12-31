// Package cache 实现反向代理响应缓存：以请求 MD5 为键落盘，内存用 map 索引过期时间。
//
// 一条缓存由两部分组成：内存里的 CacheNode 只记录过期时间与落盘位置，
// 磁盘上的 CacheEntry 保存可直接回放的响应（状态行、头部、响应体）。
package cache

import (
	"container/list"
	"crypto/md5"
	"encoding/gob"
	"encoding/hex"
	"fast-https/config"
	"fast-https/infra/logging"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// cacheQueueSize 是异步落盘队列长度。队列满时丢弃本次写入，而不是阻塞请求协程。
const cacheQueueSize = 1000

// CacheNode 是内存索引里的一条缓存元数据。
type CacheNode struct {
	Expire int    // 过期时刻，Unix 秒
	Valid  int    // 有效时长，秒；从写入时计算
	Path   string // 落盘目录
	Md5    string // 缓存键
}

// CacheHead 是 CacheNode 在磁盘条目里的副本。
type CacheHead CacheNode

// CacheEntry 是一条缓存的完整内容，可直接还原成响应。
type CacheEntry struct {
	// 仅供异步写入使用，未导出字段不会进入 gob 文件。
	zone       string
	maxSize    int
	Head       CacheHead
	FirstLine  string            // 例如 HTTP/1.1 200 OK
	Status     int               // 状态码，用于访问日志
	Headers    map[string]string // 已剔除逐跳头
	Data       []byte
	Size       int
	VaryFields []string          // 规范化、排序去重后的 Vary 请求头名列表
	VaryValues map[string]string // 写入时对应 Vary 请求头的值快照
}

// 热条目内存副本的容量上限：条数与字节双限制，超限按 LRU 淘汰。
// 磁盘条目保持完整，热层只是命中的加速层。
const (
	hotMaxEntries = 4096
	hotMaxBytes   = 64 << 20
)

// CacheContainer 持有缓存索引、容量记账与热条目副本。
type CacheContainer struct {
	Index *CacheIndex
	// 串行提交落盘、淘汰和过期清理，热层命中不持有此锁。
	commitMu sync.Mutex

	mu         sync.Mutex
	sizes      map[string]int
	zones      map[string]string
	zoneTotals map[string]int
	zoneLRU    map[string]*list.List
	lruElem    map[string]*list.Element
	totalSize  int
	warned     bool

	hits      atomic.Uint64
	misses    atomic.Uint64
	evictions atomic.Uint64

	// hot 是磁盘条目的内存副本：命中不再开文件 + gob 解码。
	// hotOrder 前端是最近使用的，超限从尾部淘汰。
	hotMu      sync.Mutex
	hot        map[string]*hotEntry
	hotOrder   *list.List
	hotEntries int
	hotBytes   int
	hotCap     int
	hotCapByte int
}

// hotEntry 是热层里的一条缓存：磁盘 CacheEntry 的共享只读副本。
type hotEntry struct {
	key     string
	entry   *CacheEntry
	element *list.Element
}

// hotSize 记一条热条目占用的字节数。
func hotSize(he *hotEntry) int {
	return len(he.entry.Data) + len(he.key) + 128
}

var (
	// CacheChan 是异步落盘队列。
	CacheChan chan CacheEntry
	// GCacheContainer 是进程内唯一的缓存容器。
	GCacheContainer *CacheContainer
)

func init() {
	CacheChan = make(chan CacheEntry, cacheQueueSize)
	GCacheContainer = NewCacheContainer()
	go GCacheContainer.WriteToDisk()
}

// NewCacheContainer 创建一个空的缓存容器。
func NewCacheContainer() *CacheContainer {
	return newCacheContainerWithCaps(hotMaxEntries, hotMaxBytes)
}

func newCacheContainerWithCaps(hotEntries, hotBytes int) *CacheContainer {
	return &CacheContainer{
		Index:      NewCacheIndex(),
		sizes:      make(map[string]int),
		zones:      make(map[string]string),
		zoneTotals: make(map[string]int),
		zoneLRU:    make(map[string]*list.List),
		lruElem:    make(map[string]*list.Element),
		hot:        make(map[string]*hotEntry),
		hotOrder:   list.New(),
		hotCap:     hotEntries,
		hotCapByte: hotBytes,
	}
}

// GetMd5 计算缓存键。缓存键由 proxy_cache.key 规则串生成。
func GetMd5(str string) string {
	sum := md5.Sum([]byte(str))
	return hex.EncodeToString(sum[:])
}

// WriteToDisk 持续消费落盘队列。
//
// 索引在文件写成功之后才建立：否则未完成的写入会被读路径当成损坏条目。
// 写成功的条目同时进入热层，首个请求即命中内存。
func (CC *CacheContainer) WriteToDisk() {
	for entry := range CacheChan {
		CC.commitEntry(entry)
	}
}

// commitEntry 只为已写成功的条目占用容量。按队列顺序提交，避免提前淘汰
// 尚未落盘的条目，或在队列满、写盘失败时误删原有缓存。
func (CC *CacheContainer) commitEntry(entry CacheEntry) {
	CC.commitMu.Lock()
	defer CC.commitMu.Unlock()
	if entry.Head.Expire <= int(time.Now().Unix()) {
		return
	}
	if err := writeEntryToDisk(entry); err != nil {
		logging.PrintErr("proxy cache write failed: ", err)
		return
	}
	node := CacheNode(entry.Head)
	admitted, _, _, evicted := CC.admitWithPrevZone(node.Md5, entry.zone, len(entry.Data), entry.maxSize)
	CC.evictDiskEntries(evicted)
	if !admitted {
		RemoveFromDisk(node)
		return
	}
	CC.hotPut(node.Md5, &entry)
	CC.Index.Set(&node)
}

// writeEntryToDisk 把一条缓存写进 entry.Head.Path 目录。
// 先写唯一临时文件再原子 Rename，防止原地 O_TRUNC 与并发冷读 ReadCache 产生半截 gob 竞态。
func writeEntryToDisk(entry CacheEntry) error {
	savePath := entry.Head.Path
	if err := os.MkdirAll(savePath, 0o755); err != nil {
		return err
	}
	realPath := filepath.Join(savePath, entry.Head.Md5)
	tmpFile, err := os.CreateTemp(savePath, entry.Head.Md5+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	encErr := gob.NewEncoder(tmpFile).Encode(entry)
	closeErr := tmpFile.Close()
	if encErr != nil {
		_ = os.Remove(tmpPath)
		return encErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	if err := os.Rename(tmpPath, realPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// readEntry 从磁盘读取一条完整缓存。
func readEntry(realPath string) (*CacheEntry, error) {
	file, err := os.Open(realPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var entry CacheEntry
	if err := gob.NewDecoder(file).Decode(&entry); err != nil {
		return nil, err
	}
	return &entry, nil
}

// readEntryHead 只读取索引头，避免启动加载时把响应体全部分配出来。
func readEntryHead(realPath string) (CacheHead, string, int, error) {
	file, err := os.Open(realPath)
	if err != nil {
		return CacheHead{}, "", 0, err
	}
	defer file.Close()
	var head struct {
		Head      CacheHead
		FirstLine string
		Size      int
	}
	if err := gob.NewDecoder(file).Decode(&head); err != nil {
		return CacheHead{}, "", 0, err
	}
	return head.Head, head.FirstLine, head.Size, nil
}

// EnsureDirs 确保配置里每个缓存区目录已经在磁盘上存在。
// 缓存条目本身是懒写入的，但目录属于缓存区定义的一部分：配置生效后就该能在
// 磁盘上看到，而不是等第一条响应被缓存后才出现。创建失败只告警，不阻断加载。
func (CC *CacheContainer) EnsureDirs() {
	for _, zone := range config.Current().Cache {
		if zone.Path == "" {
			continue
		}
		if err := os.MkdirAll(zone.Path, 0o755); err != nil {
			logging.PrintWarn("proxy cache create directory failed: ", err)
		}
	}
}

// LoadCache 在启动时扫描主配置里的缓存区目录，重建内存索引。
func (CC *CacheContainer) LoadCache() {
	CC.commitMu.Lock()
	defer CC.commitMu.Unlock()
	now := int(time.Now().Unix())
	for _, zone := range config.Current().Cache {
		if zone.Path == "" {
			continue
		}
		files, err := GetDirFiles(zone.Path)
		if err != nil {
			logging.PrintWarn("proxy cache scan failed: ", err)
			continue
		}
		for _, file := range files {
			head, firstLine, size, err := readEntryHead(file)
			if err != nil {
				logging.PrintWarn("proxy cache skip unreadable file: ", err)
				continue
			}
			// 旧格式条目没有可回放的响应行，丢弃而不进索引。
			if firstLine == "" || head.Md5 == "" {
				continue
			}
			// 启动时清理已过期的磁盘条目。
			if head.Expire <= now {
				RemoveFromDisk(CacheNode(head))
				continue
			}
			node := CacheNode(head)
			CC.Index.Set(&node)
			CC.admitWithPrevZone(node.Md5, zone.Path, size, 0)
		}
	}
}

// WriteCache 写入一条缓存。
//
// key 为请求 MD5，expire 为有效秒数，maxSize 为 0 表示不限制容量。
// 单条超过容量时跳过写入；累计超过容量时在落盘阶段按区淘汰。
func (CC *CacheContainer) WriteCache(key string, expire, maxSize int, path string, entry CacheEntry) {
	if key == "" || expire <= 0 || path == "" {
		return
	}
	if len(key) < 3 {
		return
	}

	if maxSize > 0 && len(entry.Data) > maxSize {
		return
	}
	entry.zone, entry.maxSize = path, maxSize
	now := int(time.Now().Unix())
	node := CacheNode{
		Expire: now + expire,
		Valid:  expire,
		Md5:    key,
		// 按 md5 尾部两位做目录分片，避免单目录文件过多。
		Path: filepath.Join(path, key[len(key)-1:], key[len(key)-3:len(key)-1]),
	}
	entry.Head = CacheHead(node)
	entry.Size = len(entry.Data)

	select {
	case CacheChan <- entry:
	default:
		logging.PrintWarn("proxy cache queue full, dropped entry ", key)
	}
}

// ReadCache 读取单键并记录一次请求结果。
func (CC *CacheContainer) ReadCache(key string) (*CacheEntry, bool) {
	entry := CC.lookup(key)
	CC.recordLookup(entry != nil)
	return entry, entry != nil
}

// ReadVariant 只统计最终结果。匹配函数返回空串表示当前版本匹配，否则返回应查的变体键。
func (CC *CacheContainer) ReadVariant(key string, variant func(*CacheEntry) string) (*CacheEntry, bool) {
	entry := CC.lookup(key)
	if entry != nil {
		if other := variant(entry); other != "" {
			entry = CC.lookup(other)
			if entry != nil && variant(entry) != "" {
				entry = nil
			}
		}
	}
	CC.recordLookup(entry != nil)
	return entry, entry != nil
}

func (CC *CacheContainer) recordLookup(hit bool) {
	if hit {
		CC.hits.Add(1)
	} else {
		CC.misses.Add(1)
	}
}

func (CC *CacheContainer) lookup(key string) *CacheEntry {
	node, ok := CC.Index.Get(key)
	if !ok {
		return nil
	}
	if entry := CC.hotGet(key); entry != nil {
		CC.touchLRU(key)
		return entry
	}

	entry, err := readEntry(filepath.Join(node.Path, key))
	// 冷读期间可能已经淘汰或覆盖，只允许原版本回填或清理索引。
	CC.commitMu.Lock()
	defer CC.commitMu.Unlock()
	if current, valid := CC.Index.Get(key); !valid || current != node {
		return nil
	}
	if err != nil || entry.FirstLine == "" {
		if err != nil {
			logging.PrintWarn("proxy cache read failed: ", err)
		}
		CC.unindex(key)
		return nil
	}
	CC.touchLRU(key)
	CC.hotPut(key, entry)
	return entry
}

// ExpireCache 清理已过期条目：先在索引里摘除，再删除磁盘文件并释放
// 容量记账与热层副本。
func (CC *CacheContainer) ExpireCache() {
	CC.commitMu.Lock()
	defer CC.commitMu.Unlock()
	now := int(time.Now().Unix())
	for _, node := range CC.Index.TakeExpired(now) {
		RemoveFromDisk(*node)
		CC.release(node.Md5)
		CC.hotRemove(node.Md5)
	}
}

// RemoveFromDisk 删除一条缓存的磁盘文件。
func RemoveFromDisk(node CacheNode) {
	_ = os.Remove(filepath.Join(node.Path, node.Md5))
}

// unindex 只摘除索引、容量记账与热层副本，不动磁盘文件。
// 文件可能正在被覆盖写入，删文件会与写协程竞争。
func (CC *CacheContainer) unindex(key string) {
	CC.Index.Remove(key)
	CC.release(key)
	CC.hotRemove(key)
}

// ---------- 热条目内存副本（LRU） ----------

// hotGet 返回热副本并把条目移到最近使用端。
func (CC *CacheContainer) hotGet(key string) *CacheEntry {
	CC.hotMu.Lock()
	defer CC.hotMu.Unlock()
	he, ok := CC.hot[key]
	if !ok {
		return nil
	}
	CC.hotOrder.MoveToFront(he.element)
	return he.entry
}

// hotPut 放入或刷新热副本，超限从最近最少使用端淘汰。
func (CC *CacheContainer) hotPut(key string, entry *CacheEntry) {
	CC.hotMu.Lock()
	defer CC.hotMu.Unlock()

	if he, ok := CC.hot[key]; ok {
		CC.hotBytes -= hotSize(he)
		he.entry = entry
		CC.hotBytes += hotSize(he)
		CC.hotOrder.MoveToFront(he.element)
	} else {
		he := &hotEntry{key: key, entry: entry}
		he.element = CC.hotOrder.PushFront(he)
		CC.hot[key] = he
		CC.hotEntries++
		CC.hotBytes += hotSize(he)
	}

	for (CC.hotEntries > CC.hotCap || CC.hotBytes > CC.hotCapByte) && CC.hotOrder.Len() > 0 {
		oldest := CC.hotOrder.Back()
		if oldest == nil {
			break
		}
		victim := oldest.Value.(*hotEntry)
		CC.hotOrder.Remove(oldest)
		delete(CC.hot, victim.key)
		CC.hotEntries--
		CC.hotBytes -= hotSize(victim)
	}
}

// hotRemove 从热层摘除一个键。
func (CC *CacheContainer) hotRemove(key string) {
	CC.hotMu.Lock()
	defer CC.hotMu.Unlock()
	he, ok := CC.hot[key]
	if !ok {
		return
	}
	CC.hotOrder.Remove(he.element)
	delete(CC.hot, he.key)
	CC.hotEntries--
	CC.hotBytes -= hotSize(he)
}

// CacheStats 是暴露给 /runtime 快照的缓存运行期指标（CACHE-012）。
type CacheStats struct {
	Entries    int            `json:"entries"`
	TotalBytes int            `json:"total_bytes"`
	Hits       uint64         `json:"hits"`
	Misses     uint64         `json:"misses"`
	HitRate    float64        `json:"hit_rate"`
	Evictions  uint64         `json:"evictions"`
	ZoneBytes  map[string]int `json:"zone_bytes,omitempty"`
}

// Snapshot 返回当前缓存命中率、容量占用与淘汰次数快照。
func (CC *CacheContainer) Snapshot() CacheStats {
	CC.mu.Lock()
	totalBytes := CC.totalSize
	entries := len(CC.sizes)
	zones := make(map[string]int, len(CC.zoneTotals))
	for z, b := range CC.zoneTotals {
		zones[z] = b
	}
	CC.mu.Unlock()

	hits := CC.hits.Load()
	misses := CC.misses.Load()
	var hitRate float64
	if total := hits + misses; total > 0 {
		hitRate = float64(hits) / float64(total)
	}
	return CacheStats{
		Entries:    entries,
		TotalBytes: totalBytes,
		Hits:       hits,
		Misses:     misses,
		HitRate:    hitRate,
		Evictions:  CC.evictions.Load(),
		ZoneBytes:  zones,
	}
}

func (CC *CacheContainer) touchLRU(key string) {
	CC.mu.Lock()
	defer CC.mu.Unlock()
	if elem, ok := CC.lruElem[key]; ok {
		if l := CC.zoneLRU[CC.zones[key]]; l != nil {
			l.MoveToFront(elem)
		}
	}
}

func (CC *CacheContainer) removeLRULocked(key string) {
	if elem, ok := CC.lruElem[key]; ok {
		if l := CC.zoneLRU[CC.zones[key]]; l != nil {
			l.Remove(elem)
		}
		delete(CC.lruElem, key)
	}
}

// evictDiskEntries 在锁外删除被 LRU 淘汰条目的磁盘文件、索引与热层副本。
func (CC *CacheContainer) evictDiskEntries(keys []string) {
	for _, k := range keys {
		if node := CC.Index.Remove(k); node != nil {
			RemoveFromDisk(*node)
		}
		CC.hotRemove(k)
	}
}

// admitWithPrevZone 按缓存区独立做容量记账；超过 maxSize 时从该区 LRU 尾部主动淘汰旧条目（CACHE-005）。
// 锁内只做纯内存摘除与记账，返回的 evicted 键由调用方在锁外执行磁盘删除。
func (CC *CacheContainer) admitWithPrevZone(key, zone string, size, maxSize int) (bool, int, bool, []string) {
	CC.mu.Lock()
	defer CC.mu.Unlock()

	if CC.zones == nil {
		CC.zones = make(map[string]string)
	}
	if CC.zoneTotals == nil {
		CC.zoneTotals = make(map[string]int)
	}
	if CC.zoneLRU == nil {
		CC.zoneLRU = make(map[string]*list.List)
	}
	if CC.lruElem == nil {
		CC.lruElem = make(map[string]*list.Element)
	}
	if maxSize > 0 && size > maxSize {
		if !CC.warned {
			CC.warned = true
			logging.PrintWarn("proxy cache entry larger than max_size, skipped")
		}
		return false, 0, false, nil
	}

	previous, hadPrev := CC.sizes[key]
	prevZone := CC.zones[key]
	effectivePrev := previous
	if zone != "" && prevZone != zone {
		effectivePrev = 0
	}

	var evicted []string
	if maxSize > 0 {
		l := CC.zoneLRU[zone]
		for {
			curTotal := CC.totalSize
			if zone != "" {
				curTotal = CC.zoneTotals[zone]
			}
			if curTotal-effectivePrev+size <= maxSize {
				break
			}
			if l == nil || l.Len() == 0 {
				break
			}
			oldest := l.Back()
			if oldest == nil {
				break
			}
			victimKey := oldest.Value.(string)
			if victimKey == key {
				// 唯一在队尾的是当前正在覆盖的键：尝试取它前面一个节点。
				oldest = oldest.Prev()
				if oldest == nil {
					break
				}
				victimKey = oldest.Value.(string)
			}
			l.Remove(oldest)
			delete(CC.lruElem, victimKey)
			if vsz, ok := CC.sizes[victimKey]; ok {
				CC.totalSize -= vsz
				if vz := CC.zones[victimKey]; vz != "" {
					CC.zoneTotals[vz] -= vsz
				}
				delete(CC.sizes, victimKey)
				delete(CC.zones, victimKey)
			}
			CC.evictions.Add(1)
			evicted = append(evicted, victimKey)
		}

		curTotal := CC.totalSize
		if zone != "" {
			curTotal = CC.zoneTotals[zone]
		}
		if curTotal-effectivePrev+size > maxSize {
			if !CC.warned {
				CC.warned = true
				logging.PrintWarn("proxy cache reached max_size, new entries are not cached until space is reclaimed")
			}
			return false, 0, false, evicted
		}
	}

	CC.warned = false
	if hadPrev {
		CC.removeLRULocked(key)
		if prevZone != "" {
			CC.zoneTotals[prevZone] -= previous
		}
	}
	CC.sizes[key] = size
	CC.zones[key] = zone
	if zone != "" {
		CC.zoneTotals[zone] += size
	}
	CC.totalSize += size - previous

	l := CC.zoneLRU[zone]
	if l == nil {
		l = list.New()
		CC.zoneLRU[zone] = l
	}
	CC.lruElem[key] = l.PushFront(key)
	return true, previous, hadPrev, evicted
}

// release 归还某个键占用的容量。
func (CC *CacheContainer) release(key string) {
	CC.mu.Lock()
	defer CC.mu.Unlock()
	if size, ok := CC.sizes[key]; ok {
		CC.removeLRULocked(key)
		CC.totalSize -= size
		if z := CC.zones[key]; z != "" {
			CC.zoneTotals[z] -= size
		}
		delete(CC.sizes, key)
		delete(CC.zones, key)
	}
}

// GetDirFiles 列出目录下所有文件。
func GetDirFiles(path string) ([]string, error) {
	var names []string
	err := filepath.Walk(path, func(filePath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && filepath.Ext(filePath) != ".tmp" {
			names = append(names, filePath)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}
