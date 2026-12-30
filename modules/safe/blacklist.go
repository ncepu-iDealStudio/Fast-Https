package safe

import (
	"bytes"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
)

// BlacklistEntry 是黑名单的一条录入。
type BlacklistEntry struct {
	Raw      string         `json:"raw"`                // 原始录入形态（单 IP、"a-b" 段或 CIDR）
	IPs      []string       `json:"ips"`                // 展开后的单 IP 列表（CIDR 不展开）
	Prefixes []netip.Prefix `json:"prefixes,omitempty"` // CIDR 前缀列表（直接按前缀匹配，不展开防 OOM）
	Source   string         `json:"source"`             // config（配置加载）| runtime（控制面添加）
}

// Blacklist 是 IP 黑名单：单 IP 用 map O(1) 匹配，CIDR 网段直接按前缀匹配不展开。
// 所有读写都持锁；录入来源区分 config/runtime，供控制面查询与 overlay 恢复。
type Blacklist struct {
	mu       sync.RWMutex
	entries  []BlacklistEntry
	ipSet    map[string]struct{}
	prefixes []netip.Prefix
}

func NewBlacklist() *Blacklist {
	return &Blacklist{
		ipSet: make(map[string]struct{}),
	}
}

func (b *Blacklist) rebuildIndexLocked() {
	idx := make(map[string]struct{}, len(b.entries))
	var prefixes []netip.Prefix
	for _, e := range b.entries {
		for _, ip := range e.IPs {
			idx[normalizeIP(ip)] = struct{}{}
		}
		prefixes = append(prefixes, e.Prefixes...)
	}
	b.ipSet = idx
	b.prefixes = prefixes
}

// Add 添加一条录入（单 IP、CIDR 网段、"a,b" 列表或 "a-b" 段）。
// source 取 BlacklistSourceConfig 或 BlacklistSourceRuntime；重复录入或超出全局容量上限返回错误。
func (b *Blacklist) Add(source, entry string) error {
	ips, prefixes, err := parseBlacklistEntry(entry)
	if err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.entries {
		if e.Raw == entry {
			return fmt.Errorf("重复的 IP 地址或范围: %s", entry)
		}
	}
	if len(b.ipSet)+len(ips) > maxBlacklistTotalIPs {
		return fmt.Errorf("黑名单展开 IP 总数超过上限（%d），请改用 CIDR 网段", maxBlacklistTotalIPs)
	}
	b.entries = append(b.entries, BlacklistEntry{
		Raw:      entry,
		IPs:      ips,
		Prefixes: prefixes,
		Source:   source,
	})
	if b.ipSet == nil {
		b.ipSet = make(map[string]struct{}, len(ips))
	}
	for _, ip := range ips {
		b.ipSet[normalizeIP(ip)] = struct{}{}
	}
	b.prefixes = append(b.prefixes, prefixes...)
	return nil
}

// Remove 移除一条录入：按原始形态匹配，也接受展开后的单个 IP
// （命中某段的 IP 时整段移除，支持 IPv4-mapped IPv6 归一化比对）。
func (b *Blacklist) Remove(entry string) error {
	_, err := b.removeReturningRaw(entry)
	return err
}

func (b *Blacklist) removeReturningRaw(entry string) (string, error) {
	target := normalizeIP(entry)
	b.mu.Lock()
	defer b.mu.Unlock()

	for i, e := range b.entries {
		if e.Raw == entry {
			b.entries = append(b.entries[:i], b.entries[i+1:]...)
			b.rebuildIndexLocked()
			return e.Raw, nil
		}
		for _, ip := range e.IPs {
			if ip == entry || normalizeIP(ip) == target {
				b.entries = append(b.entries[:i], b.entries[i+1:]...)
				b.rebuildIndexLocked()
				return e.Raw, nil
			}
		}
	}
	return "", fmt.Errorf("IP 或 IP 段 %s 不在黑名单中", entry)
}

// Contains 报告 ip 是否命中黑名单（IPv4/IPv6 及 IPv4-mapped IPv6 归一化后 O(1) 查表，再匹配 CIDR 前缀）。
func (b *Blacklist) Contains(ip string) bool {
	target := normalizeIP(ip)
	b.mu.RLock()
	_, ok := b.ipSet[target]
	if !ok && len(b.prefixes) > 0 {
		if addr, err := netip.ParseAddr(target); err == nil {
			addr = addr.Unmap()
			for _, p := range b.prefixes {
				if p.Contains(addr) {
					ok = true
					break
				}
			}
		}
	}
	b.mu.RUnlock()
	return ok
}

// Entries 返回录入的拷贝（供控制面查询）。
func (b *Blacklist) Entries() []BlacklistEntry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]BlacklistEntry, len(b.entries))
	copy(out, b.entries)
	return out
}

// Size 返回录入条数。
func (b *Blacklist) Size() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.entries)
}

// g_list 是进程唯一的黑名单实例（连接检查与控制面共用）。
var g_list Blacklist

// blacklistInit 以配置为底、叠加控制面 overlay 重建黑名单。
// 持 runtimeOverlay.mu 与控制面变更串行，避免 reload 窗口吞掉刚刚添加/删除的黑名单条目。
func blacklistInit() {
	next := NewBlacklist()
	for _, value := range config.Current().BlackList {
		if err := next.Add(BlacklistSourceConfig, value); err != nil {
			logging.ConsoleLog.Warn().Msgf("blacklist: skip invalid config entry %q: %s", value, err.Error())
		}
	}
	runtimeOverlay.mu.Lock()
	for entry := range runtimeOverlay.removed {
		_ = next.Remove(entry)
	}
	for entry := range runtimeOverlay.added {
		_ = next.Add(BlacklistSourceRuntime, entry)
	}
	g_list.mu.Lock()
	g_list.entries = next.entries
	g_list.ipSet = next.ipSet
	g_list.prefixes = next.prefixes
	g_list.mu.Unlock()
	runtimeOverlay.mu.Unlock()
}

// IsInBlacklist 连接级黑名单检查（cmd 的 RejectConn 钩子调用）。
// 命中时写 403 拒绝响应与安全日志，返回 true。
func IsInBlacklist(ev *core.Event) bool {
	if isPreHTTPTrustedPeer(ev) {
		return false
	}
	host := ClientIP(ev)
	if !g_list.Contains(host) {
		return false
	}
	stats.blacklistRejected.Add(1)

	if ev.RR.Req == nil {
		ev.RR.Req = request.RequestInit(false)
	}
	ev.RR.Res = response.DefaultBlackBan()
	log := dynlog.DynLogger{}
	dynlog.Log(&log, ev)
	logReject(ev, ReasonBlacklist, "http.blaklist")
	ev.WriteResponseClose(nil)
	return true
}

// 解析逗号分隔的 IP 列表
func parseIPList(ipListStr string) ([]string, error) {
	ipList := strings.Split(ipListStr, ",")

	var result []string
	for _, ipStr := range ipList {
		ipStr = strings.TrimSpace(ipStr)
		if ipStr != "" {
			result = append(result, ipStr)
		}
	}
	return result, nil
}

// 解析 "a-b" IP 段并展开为 IP 地址列表（含上限防护）
func parseIPRange(ipRange string) ([]string, error) {
	parts := strings.Split(ipRange, "-")
	if len(parts) != 2 {
		return nil, fmt.Errorf("无效的 IP 段格式")
	}

	startIP := net.ParseIP(strings.TrimSpace(parts[0]))
	endIP := net.ParseIP(strings.TrimSpace(parts[1]))

	if startIP == nil || endIP == nil {
		return nil, fmt.Errorf("无效的 IP 地址")
	}
	if bytes.Compare(startIP.To16(), endIP.To16()) > 0 {
		return nil, fmt.Errorf("IP 段起始地址大于结束地址")
	}

	// 旧实现以字符串相等作为循环终止条件：起止反序时 nextIP 永远追不上
	// 终点，会死循环；这里改为 Equal 判定并用上限兜底任何异常配置。
	var ips []string
	for ip := startIP; ; ip = nextIP(ip) {
		ips = append(ips, ip.String())
		if ip.Equal(endIP) {
			break
		}
		if len(ips) > maxIPRangeSize {
			return nil, fmt.Errorf("IP 段过大（超过 %d 个地址），拒绝展开", maxIPRangeSize)
		}
	}

	return ips, nil
}

// maxIPRangeSize 限制单个 IP 段或单条逗号组合录入展开后的最大地址数；
// maxBlacklistTotalIPs 限制整张黑名单展开表总地址数，超大规模网段应使用 CIDR（不展开）。
const (
	maxIPRangeSize       = 1 << 16
	maxBlacklistTotalIPs = 1 << 18
)

// 计算下一个 IP 地址
func nextIP(ip net.IP) net.IP {
	next := make(net.IP, len(ip))
	copy(next, ip)

	for j := len(next) - 1; j >= 0; j-- {
		next[j]++
		if next[j] > 0 {
			break
		}
	}

	return next
}

// parseBlacklistEntry 把录入解析为单 IP 列表（含上限防护）与 CIDR 前缀列表（不展开）。
func parseBlacklistEntry(entry string) ([]string, []netip.Prefix, error) {
	items, err := parseIPList(entry)
	if err != nil {
		return nil, nil, err
	}
	var out []string
	var prefixes []netip.Prefix
	for _, item := range items {
		if strings.Contains(item, "/") {
			p, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, nil, fmt.Errorf("无效的 CIDR 网段: %s", item)
			}
			// 将 IPv4-mapped IPv6 前缀归一化到标准形态
			prefixes = append(prefixes, p.Masked())
			continue
		}
		if strings.Contains(item, "-") {
			ranged, err := parseIPRange(item)
			if err != nil {
				return nil, nil, err
			}
			if len(out)+len(ranged) > maxIPRangeSize {
				return nil, nil, fmt.Errorf("单条黑名单展开总量超过上限（%d），请改用 CIDR 网段", maxIPRangeSize)
			}
			out = append(out, ranged...)
			continue
		}
		parsed := net.ParseIP(item)
		if parsed == nil {
			return nil, nil, fmt.Errorf("无效的 IP 地址: %s", item)
		}
		if len(out)+1 > maxIPRangeSize {
			return nil, nil, fmt.Errorf("单条黑名单展开总量超过上限（%d）", maxIPRangeSize)
		}
		out = append(out, parsed.String())
	}
	if len(out) == 0 && len(prefixes) == 0 {
		return nil, nil, fmt.Errorf("空的 IP 录入")
	}
	return out, prefixes, nil
}
