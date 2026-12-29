package model

import (
	"fmt"
	"math"
	"path"
	"strings"
)

// WAF 默认评分阈值（与 GuardianWAF 默认值对齐）。
const (
	DefaultWAFBlockThreshold = 50
	DefaultWAFLogThreshold   = 25
	MaxWAFThreshold          = 1000
	MaxWAFMultiplier         = 5.0
)

// wafDetectorNames 是 GuardianWAF v0.7.0 支持的全部 13 类检测器名称。
var wafDetectorNames = []string{
	"sqli",
	"xss",
	"lfi",
	"cmdi",
	"xxe",
	"ssrf",
	"ssti",
	"nosqli",
	"smuggling",
	"openredirect",
	"graphql",
	"crlf",
	"ldapi",
}

// legacyWAFDetectorAliases 兼容旧版 appfirewall 规则名。
var legacyWAFDetectorAliases = map[string]string{
	"sql": "sqli",
}

// WAFDetectorNames 返回全部受支持的检测器名称副本。
func WAFDetectorNames() []string {
	out := make([]string, len(wafDetectorNames))
	copy(out, wafDetectorNames)
	return out
}

// NormalizeWAFDetector 将配置中的检测器或旧规则名归一化为规范名。
// 无法识别时返回空串与 false。
func NormalizeWAFDetector(raw string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return "", false
	}
	if mapped, ok := legacyWAFDetectorAliases[name]; ok {
		return mapped, true
	}
	for _, d := range wafDetectorNames {
		if d == name {
			return d, true
		}
	}
	return "", false
}

// ValidateWAF 校验顶层 waf 配置块。
func ValidateWAF(w *WAFConfig) error {
	if w == nil {
		return nil
	}
	switch strings.TrimSpace(w.Mode) {
	case "", "enforce", "monitor", "disabled":
	default:
		return fmt.Errorf("waf.mode is invalid: %s (want enforce, monitor or disabled)", w.Mode)
	}

	if w.BlockThreshold < 0 || w.BlockThreshold > MaxWAFThreshold {
		return fmt.Errorf("waf.block_threshold must be between 0 and %d, got %d", MaxWAFThreshold, w.BlockThreshold)
	}
	if w.LogThreshold < 0 || w.LogThreshold > MaxWAFThreshold {
		return fmt.Errorf("waf.log_threshold must be between 0 and %d, got %d", MaxWAFThreshold, w.LogThreshold)
	}
	effBlock := w.BlockThreshold
	if effBlock == 0 {
		effBlock = DefaultWAFBlockThreshold
	}
	effLog := w.LogThreshold
	if effLog == 0 {
		effLog = DefaultWAFLogThreshold
	}
	if effLog >= effBlock {
		return fmt.Errorf("waf.log_threshold (%d) must be less than waf.block_threshold (%d)", effLog, effBlock)
	}

	for i, d := range w.Detectors {
		if _, ok := NormalizeWAFDetector(d); !ok {
			return fmt.Errorf("waf.detectors[%d]: unknown detector %q", i, d)
		}
	}

	for name, mult := range w.Multipliers {
		if _, ok := NormalizeWAFDetector(name); !ok {
			return fmt.Errorf("waf.multipliers: unknown detector %q", name)
		}
		if math.IsNaN(mult) || math.IsInf(mult, 0) || mult <= 0 || mult > MaxWAFMultiplier {
			return fmt.Errorf("waf.multipliers[%q] must be in (0, %.1f], got %v", name, MaxWAFMultiplier, mult)
		}
	}

	rootExcluded := make(map[string]bool)
	for i, exc := range w.Exclusions {
		p, err := normalizeWAFExclusionPath(exc.Path)
		if err != nil {
			return fmt.Errorf("waf.exclusions[%d].path %w", i, err)
		}
		if len(exc.Detectors) == 0 {
			return fmt.Errorf("waf.exclusions[%d].detectors must be non-empty", i)
		}
		seen := make(map[string]bool, len(exc.Detectors))
		for j, d := range exc.Detectors {
			norm, ok := NormalizeWAFDetector(d)
			if !ok {
				return fmt.Errorf("waf.exclusions[%d].detectors[%d]: unknown detector %q", i, j, d)
			}
			seen[norm] = true
			if p == "/" {
				rootExcluded[norm] = true
			}
		}
		// 禁止根路径 "/"（含 //、/. 等规范化后等价于 "/" 的路径）一次性或跨规则累计排除全部检测器。
		if p == "/" && (len(seen) >= len(wafDetectorNames) || len(rootExcluded) >= len(wafDetectorNames)) {
			return fmt.Errorf("waf.exclusions[%d]: excluding all detectors on '/' is forbidden; use waf.mode=disabled instead", i)
		}
	}

	return nil
}

// normalizeWAFExclusionPath 规范化并校验单条排除路径前缀：
// 必须以 "/" 开头，禁止包含查询串、片段、反斜杠、控制字符或 "." / ".." 穿越段，
// 并返回 path.Clean 后的规范前缀以防止 "//" 等变体绕过根路径全免检拦截。
func normalizeWAFExclusionPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("must start with '/': %q", raw)
	}
	for i := 0; i < len(p); i++ {
		ch := p[i]
		if ch < 0x20 || ch == 0x7f {
			return "", fmt.Errorf("must not contain control characters: %q", raw)
		}
		if ch == '?' || ch == '#' || ch == '\\' {
			return "", fmt.Errorf("must not contain %q: %q", ch, raw)
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("must not contain dot segments: %q", raw)
		}
	}
	return path.Clean(p), nil
}

// ValidateLocationAppFirewall 校验 location.appfirewall 规则名列表。
func ValidateLocationAppFirewall(rules []string, where string, index int) error {
	for j, raw := range rules {
		if _, ok := NormalizeWAFDetector(raw); !ok {
			return fmt.Errorf("%s: location[%d].appfirewall[%d]: unknown detector %q", where, index, j, raw)
		}
	}
	return nil
}
