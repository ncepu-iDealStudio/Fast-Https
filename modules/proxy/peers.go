package proxy

import (
	"encoding/json"
	"errors"
	"fast-https/infra/files"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"fast-https/config"
	"fast-https/runtime/listener"
)

var peerCursor struct {
	mu sync.Mutex
	n  map[string]uint64
}

func init() {
	peerCursor.n = map[string]uint64{}
}

func configuredPeers(cfg *listener.ListenCfg) []string {
	if cfg == nil {
		return nil
	}
	if len(cfg.ProxyPeers) > 0 {
		return append([]string(nil), cfg.ProxyPeers...)
	}
	if cfg.ProxyAddr != "" {
		return []string{cfg.ProxyAddr}
	}
	return nil
}

func activePeers(cfg *listener.ListenCfg) []string {
	drained, err := loadDrained()
	if err != nil {
		return nil
	}
	var out []string
	for _, peer := range configuredPeers(cfg) {
		if _, skip := drained[metricAddr(peer)]; skip {
			continue
		}
		out = append(out, peer)
	}
	return out
}

func rotatePeers(peers []string) []string {
	if len(peers) < 2 {
		return peers
	}
	key := strings.Join(peers, "\n")
	peerCursor.mu.Lock()
	i := peerCursor.n[key]
	peerCursor.n[key] = i + 1
	peerCursor.mu.Unlock()
	start := int(i % uint64(len(peers)))
	out := make([]string, 0, len(peers))
	out = append(out, peers[start:]...)
	out = append(out, peers[:start]...)
	return out
}

func NormalizePeer(addr string) string { return metricAddr(addr) }

func drainPath() string {
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_UPSTREAM_DRAIN_FILE")); v != "" {
		return v
	}
	return filepath.Join(config.FAST_HTTPS_STATE_DIR, "upstream-drained.json")
}

// 缓存只读快照。原子替换后按文件身份刷新，读取失败时禁止回退到全部节点。
var drainCache struct {
	sync.Mutex
	path      string
	info      os.FileInfo
	addresses map[string]struct{}
}

func loadDrained() (map[string]struct{}, error) {
	path := drainPath()
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	drainCache.Lock()
	defer drainCache.Unlock()
	prev := drainCache.info
	if prev != nil && drainCache.path == path && os.SameFile(prev, info) && prev.Size() == info.Size() && prev.ModTime() == info.ModTime() {
		return drainCache.addresses, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		Addresses []string `json:"addresses"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	if file.Addresses == nil {
		return nil, errors.New("invalid upstream drain list: missing addresses")
	}
	out := map[string]struct{}{}
	for _, addr := range file.Addresses {
		host := metricAddr(addr)
		if host == "" || host != addr {
			return nil, errors.New("invalid upstream drain list address")
		}
		out[host] = struct{}{}
	}
	drainCache.info, drainCache.path, drainCache.addresses = info, path, out
	return out, nil
}

// LockDrain 在重新读取配置和名单之前调用。所有写入口共用同一路径，进程退出时由系统解锁。
func LockDrain() (func(), error) {
	path := drainPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = tryDrainLock(f); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// SaveDrained 原子替换摘除名单。名单不改 proxy_pass。
func SaveDrained(addrs []string) error {
	path := drainPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	clean := make([]string, 0, len(addrs))
	seen := map[string]struct{}{}
	for _, addr := range addrs {
		host := metricAddr(addr)
		if host == "" {
			continue
		}
		if _, ok := seen[host]; ok {
			continue
		}
		seen[host] = struct{}{}
		clean = append(clean, host)
	}
	raw, err := json.Marshal(map[string]any{"addresses": clean})
	if err != nil {
		return err
	}
	return files.WriteAtomic(path, raw, 0644)
}

func ReadDrained() ([]string, error) {
	set, err := loadDrained()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(set))
	for addr := range set {
		out = append(out, addr)
	}
	sort.Strings(out)
	return out, nil
}

func DrainedList() []string {
	list, _ := ReadDrained()
	return list
}
