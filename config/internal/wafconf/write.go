// Package wafconf 只改写配置文件顶层的 waf 段。
//
// 遵循 tlsconf / proxyconf 的文本级局部替换约定：注释、缩进与其它字段原样保留；
// 写入前回读校验；整段为空（等价于未配置）时删除整个 waf 成员。
package wafconf

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"fast-https/config/internal/model"
	"fast-https/config/internal/schema"
	"fast-https/infra/files"
	"fast-https/infra/jsonc"
)

// Section 是磁盘上 waf 段的写法。
type Section = model.WAFConfig

// IsDefault 报告这份配置是否等价于未配置 waf 段。
func IsDefault(c Section) bool {
	return strings.TrimSpace(c.Mode) == "" &&
		c.BlockThreshold == 0 &&
		c.LogThreshold == 0 &&
		len(c.Detectors) == 0 &&
		len(c.Multipliers) == 0 &&
		len(c.Exclusions) == 0
}

// PreviewWAFSection 返回写入 waf 段之后的完整文件内容，不落盘。
func PreviewWAFSection(path string, c Section) ([]byte, error) {
	if err := model.ValidateWAF(&c); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var patched []byte
	if IsDefault(c) {
		patched, err = deleteWAFMember(raw)
	} else {
		patched, err = jsonc.PatchMember(raw, "waf", func(indent string) ([]byte, error) {
			return json.MarshalIndent(c, indent, "  ")
		}, jsonc.PatchOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := verifyWAFSection(patched, c); err != nil {
		return nil, fmt.Errorf("%s: refused to write, result does not parse back: %w", path, err)
	}
	return patched, nil
}

// ReadWAFSection 读取配置里的 waf 段；没有该段时返回零值。
func ReadWAFSection(path string) (Section, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Section{}, fmt.Errorf("read %s: %w", path, err)
	}
	var probe struct {
		WAF *Section `json:"waf"`
	}
	if err := schema.Unmarshal(raw, &probe); err != nil {
		return Section{}, fmt.Errorf("%s: %w", path, err)
	}
	if probe.WAF == nil {
		return Section{}, nil
	}
	return *probe.WAF, nil
}

// WriteWAFSection 原子写入 waf 段。
func WriteWAFSection(path string, c Section) error {
	patched, err := PreviewWAFSection(path, c)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if stat, err := os.Stat(path); err == nil {
		mode = stat.Mode().Perm()
	}
	return files.WriteAtomic(path, patched, mode)
}

func deleteWAFMember(raw []byte) ([]byte, error) {
	masked := jsonc.StripComments(raw)
	obj, err := jsonc.ScanObject(masked)
	if err != nil {
		return nil, err
	}
	for i, m := range obj.Members {
		if !strings.EqualFold(m.Key, "waf") {
			continue
		}
		start, end := m.KeyStart, m.ValueEnd
		if i > 0 {
			start = obj.Members[i-1].ValueEnd
		} else {
			for start > obj.Open+1 && (masked[start-1] == ' ' || masked[start-1] == '\t') {
				start--
			}
			if p := skipSpace(masked, end); p < len(masked) && masked[p] == ',' {
				end = p + 1
			}
		}
		out := make([]byte, 0, len(raw))
		out = append(out, raw[:start]...)
		out = append(out, raw[end:]...)
		return out, nil
	}
	return raw, nil
}

func verifyWAFSection(patched []byte, want Section) error {
	var probe struct {
		WAF *Section `json:"waf"`
	}
	if err := schema.Unmarshal(patched, &probe); err != nil {
		return err
	}
	if IsDefault(want) {
		if probe.WAF != nil && !IsDefault(*probe.WAF) {
			return fmt.Errorf("waf section is still present after delete")
		}
		return nil
	}
	if probe.WAF == nil {
		return fmt.Errorf("waf section missing after write")
	}
	if probe.WAF.Mode != want.Mode ||
		probe.WAF.BlockThreshold != want.BlockThreshold ||
		probe.WAF.LogThreshold != want.LogThreshold {
		return fmt.Errorf("waf section does not round-trip")
	}
	return nil
}

func skipSpace(b []byte, pos int) int {
	for pos < len(b) {
		switch b[pos] {
		case ' ', '\t', '\r', '\n':
			pos++
		default:
			return pos
		}
	}
	return pos
}
