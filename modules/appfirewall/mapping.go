// mapping.go 把配置（location 的 appfirewall 规则名、全局 waf 块）
// 映射为 GuardianWAF 的检测器、灵敏度、阈值与排除策略。
package appfirewall

import (
	"path"
	"sort"
	"strings"

	"fast-https/config"
	"fast-https/infra/logging"

	"github.com/guardianwaf/guardianwaf"
)

// wafConfigured 报告是否有任何 location 或全局块启用了防火墙。
func wafConfigured(cfg *config.Fast_Https) bool {
	if cfg == nil {
		return false
	}
	if cfg.Waf != nil {
		return true
	}
	for i := range cfg.Servers {
		for j := range cfg.Servers[i].Path {
			if len(cfg.Servers[i].Path[j].AppFireWall) > 0 {
				return true
			}
		}
	}
	return false
}

// normalizeDetectorSet 将规则名列表归一化为去重后的检测器集合。
// 无法识别的名称会记一条告警并忽略（配置校验层已前置拦截）。
func normalizeDetectorSet(rules []string) map[string]bool {
	set := make(map[string]bool, len(rules))
	for _, rule := range rules {
		if name, ok := config.NormalizeWAFDetector(rule); ok {
			set[name] = true
		} else if strings.TrimSpace(rule) != "" {
			logging.ConsoleLog.Warn().Msgf("appfirewall: unknown rule %q is ignored", rule)
		}
	}
	return set
}

// detectorSetKey 生成检测器集合的稳定排序键，用于对相同策略的 location 复用同一引擎实例。
func detectorSetKey(set map[string]bool) string {
	if len(set) == 0 {
		return ""
	}
	names := make([]string, 0, len(set))
	for name, on := range set {
		if on {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// resolveGlobalDetectors 解析全局默认启用的检测器集合以及是否对未显式配置的 location 生效。
func resolveGlobalDetectors(cfg *config.Fast_Https) (map[string]bool, bool) {
	if cfg == nil || cfg.Waf == nil {
		return nil, false
	}
	// 显式指定了 waf.detectors 时，全局策略即使用该列表并对所有未单独覆盖的 location 生效。
	if len(cfg.Waf.Detectors) > 0 {
		return normalizeDetectorSet(cfg.Waf.Detectors), true
	}
	// 未指定 waf.detectors：检查是否有 location 配置了 appfirewall。
	// 若没有任何 location 配置，则全局 waf 块等价于启用全部受支持的检测器。
	hasLocationRule := false
	for i := range cfg.Servers {
		for j := range cfg.Servers[i].Path {
			if len(cfg.Servers[i].Path[j].AppFireWall) > 0 {
				hasLocationRule = true
				break
			}
		}
		if hasLocationRule {
			break
		}
	}
	if hasLocationRule {
		return nil, false
	}
	all := make(map[string]bool, len(config.WAFDetectorNames()))
	for _, name := range config.WAFDetectorNames() {
		all[name] = true
	}
	return all, true
}

// policyID uses the same fixed name index as the per-detector counters.
// Keep the canonical key for future detector sets too large for a word.
type policyID struct {
	mask     uint64
	overflow string
}

func locationPolicyID(rules []string) policyID {
	var id policyID
	for _, raw := range rules {
		i, ok := detectorIndex[raw]
		if !ok {
			name, valid := config.NormalizeWAFDetector(raw)
			if !valid {
				continue
			} // config validation rejects unknown names
			i, ok = detectorIndex[name]
		}
		if !ok || i >= 64 {
			return policyID{overflow: detectorSetKey(normalizeDetectorSet(rules))}
		}
		id.mask |= 1 << i
	}
	return id
}

// collectLocationPolicies 收集所有 location 使用到的检测器集合（按规范 key 去重）。
func collectLocationPolicies(cfg *config.Fast_Https) map[policyID]map[string]bool {
	policies := make(map[policyID]map[string]bool)
	if cfg == nil {
		return policies
	}
	for i := range cfg.Servers {
		for j := range cfg.Servers[i].Path {
			rules := cfg.Servers[i].Path[j].AppFireWall
			if len(rules) == 0 {
				continue
			}
			set := normalizeDetectorSet(rules)
			key := locationPolicyID(rules)
			if key != (policyID{}) {
				policies[key] = set
			}
		}
	}
	return policies
}

func resolveThresholds(w *config.WAFConfig) (block, log int) {
	block = config.DefaultWAFBlockThreshold
	log = config.DefaultWAFLogThreshold
	if w == nil {
		return block, log
	}
	if w.BlockThreshold > 0 {
		block = w.BlockThreshold
	}
	if w.LogThreshold > 0 {
		log = w.LogThreshold
	}
	return block, log
}

func resolveMultipliers(w *config.WAFConfig) map[string]float64 {
	out := make(map[string]float64)
	if w == nil {
		return out
	}
	for raw, mult := range w.Multipliers {
		if name, ok := config.NormalizeWAFDetector(raw); ok && mult > 0 {
			out[name] = mult
		}
	}
	return out
}

func resolveExclusions(w *config.WAFConfig) []guardianwaf.ExclusionConfig {
	if w == nil || len(w.Exclusions) == 0 {
		return nil
	}
	out := make([]guardianwaf.ExclusionConfig, 0, len(w.Exclusions))
	for _, exc := range w.Exclusions {
		p := strings.TrimSpace(exc.Path)
		if p == "" {
			continue
		}
		p = path.Clean(p)
		dets := make([]string, 0, len(exc.Detectors))
		for _, raw := range exc.Detectors {
			if name, ok := config.NormalizeWAFDetector(raw); ok {
				dets = append(dets, name)
			}
		}
		if len(dets) == 0 {
			continue
		}
		out = append(out, guardianwaf.ExclusionConfig{
			Path:      p,
			Detectors: dets,
			Reason:    exc.Reason,
		})
	}
	return out
}
