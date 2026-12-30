package sitefile

import (
	"encoding/json"
	"fmt"
	"strings"

	"fast-https/config/internal/schema"
	"fast-https/infra/jsonc"
)

// PatchSiteFile 把一个站点文件从 old 改成 want，返回新的文件内容。
//
// 关键点：不是把 want 整份序列化回去，而是先算出两者之间"真正变了"的字段，
// 再用 infra/jsonc 按路径就地替换。于是文件里那些 site 这一层根本没有建模的
// 字段——auth、proxy_cache、appfirewall、limit、zip、try、error_page——以及
// 注释、缩进、字段顺序都原样留着。
func PatchSiteFile(raw []byte, old, want SiteInput) ([]byte, error) {
	if len(want.Locations) < len(old.Locations) {
		return nil, fmt.Errorf("不支持通过 site 命令删除 location（现有 %d 个，目标 %d 个）",
			len(old.Locations), len(want.Locations))
	}

	for _, loc := range want.Locations {
		if _, err := siteProxyValue(loc.ProxyPass); err != nil {
			return nil, err
		}
	}
	edits := siteDiffEdits(old, want)
	if len(edits) == 0 {
		return raw, nil
	}

	// location 在文件里可能根本不存在，追加元素前先补一个空数组。
	if needsLocationArray(raw, edits) {
		edits = append([]jsonc.Edit{{
			Path:  []jsonc.Step{jsonc.Key("location")},
			Value: []byte("[]"),
		}}, edits...)
	}

	return jsonc.PatchPath(raw, edits)
}

// siteDiffEdits 逐字段比对，只产出确实变化的路径。
func siteDiffEdits(old, want SiteInput) []jsonc.Edit {
	var edits []jsonc.Edit

	if !sameStrings(old.Listens, want.Listens) {
		edits = append(edits, setEditAt(nil, "listen", listenEditValue(want.Listens)))
	}
	if !sameText(old.ServerName, want.ServerName) {
		edits = append(edits, setEditAt(nil, "server_name", mustJSON(want.ServerName)))
	}
	edits = append(edits, stringFieldEditsAt(nil, "ssl_certificate", old.SSLCertificate, want.SSLCertificate)...)
	edits = append(edits, stringFieldEditsAt(nil, "ssl_certificate_key", old.SSLCertificateKey, want.SSLCertificateKey)...)

	for i := range old.Locations {
		if i >= len(want.Locations) {
			break
		}
		before, after := old.Locations[i], want.Locations[i]
		base := []jsonc.Step{jsonc.Key("location"), jsonc.At(i)}

		if !sameText(before.URL, after.URL) && strings.TrimSpace(after.URL) != "" {
			edits = append(edits, setEditAt(base, "url", mustJSON(after.URL)))
		}
		if !sameText(before.Type, after.Type) && strings.TrimSpace(after.Type) != "" {
			edits = append(edits, setEditAt(base, "type", mustJSON(after.Type)))
		}
		edits = append(edits, stringFieldEditsAt(base, "root", before.Root, after.Root)...)
		if !sameText(before.ProxyPass, after.ProxyPass) {
			if value, _ := siteProxyValue(after.ProxyPass); len(value) != 0 {
				edits = append(edits, setEditAt(base, "proxy_pass", value))
			} else {
				edits = append(edits, delEditAt(base, "proxy_pass"))
			}
		}
		if !sameStrings(before.Index, after.Index) {
			if len(after.Index) == 0 {
				edits = append(edits, delEditAt(base, "index"))
			} else {
				edits = append(edits, setEditAt(base, "index", mustJSON(after.Index)))
			}
		}
		edits = append(edits, locationAdvancedEdits(base, before, after)...)
	}

	// 新增的 location 追加到数组末尾。用两空格缩进生成，插入后与文件其余部分对齐。
	for i := len(old.Locations); i < len(want.Locations); i++ {
		value, err := json.MarshalIndent(want.Locations[i], "", "  ")
		if err != nil {
			continue
		}
		edits = append(edits, jsonc.Edit{
			Path:  []jsonc.Step{jsonc.Key("location"), jsonc.Append()},
			Value: value,
		})
	}
	return edits
}

// locationAdvancedEdits 处理 location 上的高级配置：zip、limit、auth、proxy_cache。
//
// 四个字段都以指针表达三态：
//   - nil        完全不参与比对，文件原值保留（site update 没点这个字段）
//   - 指向空值   用户点「清除」，删掉文件里的键
//   - 指向有值   写入新值
//
// 删除用 delEditAt：留一个 `"limit": {}` 会被校验当成"配了限流但全 0"，
// 删掉键才是回到未配置。
func locationAdvancedEdits(base []jsonc.Step, before, after SiteLocation) []jsonc.Edit {
	var edits []jsonc.Edit

	// symlink_policy 是普通字符串：未改动时不动文件，改成空串表示删键回到默认。
	if !sameText(before.SymlinkPolicy, after.SymlinkPolicy) {
		edits = append(edits, stringFieldEditsAt(base, "symlink_policy", before.SymlinkPolicy, after.SymlinkPolicy)...)
	}

	if after.Zip != nil {
		zip := normalizeZip(*after.Zip)
		if len(zip) == 0 {
			edits = append(edits, delEditAt(base, "zip"))
		} else if before.Zip == nil || !sameStrings(normalizeZip(*before.Zip), zip) {
			edits = append(edits, setEditAt(base, "zip", mustJSON(zip)))
		}
	}

	if after.ZipMinLength != nil {
		// 0 与「未配置」等价（不限制），写 0 没有意义，直接删键。
		if *after.ZipMinLength <= 0 {
			if before.ZipMinLength != nil {
				edits = append(edits, delEditAt(base, "zip_min_length"))
			}
		} else if before.ZipMinLength == nil || *before.ZipMinLength != *after.ZipMinLength {
			edits = append(edits, setEditAt(base, "zip_min_length", mustJSON(*after.ZipMinLength)))
		}
	}

	if after.ZipSkipTypes != nil {
		types := normalizeMIMETypes(*after.ZipSkipTypes)
		if len(types) == 0 {
			if before.ZipSkipTypes != nil && len(normalizeMIMETypes(*before.ZipSkipTypes)) > 0 {
				edits = append(edits, delEditAt(base, "zip_skip_types"))
			}
		} else if before.ZipSkipTypes == nil || !sameStrings(normalizeMIMETypes(*before.ZipSkipTypes), types) {
			edits = append(edits, setEditAt(base, "zip_skip_types", mustJSON(types)))
		}
	}

	if after.Limit != nil {
		if after.Limit.IsZero() {
			edits = append(edits, delEditAt(base, "limit"))
		} else if before.Limit == nil || *before.Limit != *after.Limit {
			edits = append(edits, setEditAt(base, "limit", mustJSON(after.Limit)))
		}
	}

	if after.Auth != nil {
		if after.Auth.IsZero() {
			edits = append(edits, delEditAt(base, "auth"))
		} else if before.Auth == nil || *before.Auth != *after.Auth {
			edits = append(edits, setEditAt(base, "auth", mustJSON(after.Auth)))
		}
	}

	// proxy_cache 只存缓存区名：清空即删键，改名即写入新名字。
	edits = append(edits, stringFieldEditsAt(base, "proxy_cache", before.ProxyCache, after.ProxyCache)...)

	edits = append(edits, positiveIntFieldEditsAt(base, "proxy_connect_timeout", before.ProxyConnectTimeout, after.ProxyConnectTimeout)...)
	edits = append(edits, positiveIntFieldEditsAt(base, "proxy_read_timeout", before.ProxyReadTimeout, after.ProxyReadTimeout)...)
	edits = append(edits, positiveIntFieldEditsAt(base, "proxy_send_timeout", before.ProxySendTimeout, after.ProxySendTimeout)...)
	edits = append(edits, boolDefaultTrueEditsAt(base, "proxy_buffering", before.ProxyBuffering, after.ProxyBuffering, after.Type)...)

	return edits
}

func positiveIntFieldEditsAt(base []jsonc.Step, key string, before, after *int) []jsonc.Edit {
	if after == nil {
		return nil
	}
	if *after <= 0 {
		if before != nil {
			return []jsonc.Edit{delEditAt(base, key)}
		}
		return nil
	}
	if before == nil || *before != *after {
		return []jsonc.Edit{setEditAt(base, key, mustJSON(*after))}
	}
	return nil
}

func boolDefaultTrueEditsAt(base []jsonc.Step, key string, before, after *bool, afterType string) []jsonc.Edit {
	if after == nil {
		return nil
	}
	if *after {
		if before != nil && (!*before || strings.TrimSpace(afterType) != "proxy") {
			return []jsonc.Edit{delEditAt(base, key)}
		}
		return nil
	}
	if before == nil || *before {
		return []jsonc.Edit{setEditAt(base, key, []byte("false"))}
	}
	return nil
}

// normalizeZip 去空项、去重、小写化，保持原有顺序。
//
// 这里刻意不按合法编码过滤：调用方用「规范化后是否为空」判断用户是不是要
// 清空 zip，若把不认识的值直接丢掉，一份手写的 "zip": ["text/html"] 会在
// 任何无关改动（例如只改 root）时被当成空列表静默删除。合法性由
// management/siteops.applyAdvanced 在写入前校验，差异比对只负责如实反映。
func normalizeZip(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// normalizeMIMETypes 与 loader 的规则一致：去空白、小写、按首次出现去重。
// 差异比对用它，避免 "Image/PNG" 与 "image/png" 被当成两次不同的修改。
func normalizeMIMETypes(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// stringFieldEditsAt 处理值可能被清空的字段：新值为空且旧值非空时删掉这个键，
// 而不是留一个空字符串——空串会参与校验，删掉才是"回到未配置"。
func stringFieldEditsAt(base []jsonc.Step, key, before, after string) []jsonc.Edit {
	if sameText(before, after) {
		return nil
	}
	if strings.TrimSpace(after) == "" {
		return []jsonc.Edit{delEditAt(base, key)}
	}
	return []jsonc.Edit{setEditAt(base, key, mustJSON(after))}
}

func setEditAt(base []jsonc.Step, key string, value []byte) jsonc.Edit {
	return jsonc.Edit{Path: pathWith(base, key), Value: value}
}

func delEditAt(base []jsonc.Step, key string) jsonc.Edit {
	return jsonc.Edit{Path: pathWith(base, key)}
}

func pathWith(base []jsonc.Step, key string) []jsonc.Step {
	out := make([]jsonc.Step, 0, len(base)+1)
	out = append(out, base...)
	return append(out, jsonc.Key(key))
}

// needsLocationArray 判断这次修改是否需要先补出 location 键。
func needsLocationArray(raw []byte, edits []jsonc.Edit) bool {
	touchesLocation := false
	for _, e := range edits {
		if len(e.Path) > 0 && !e.Path[0].IsIndex && e.Path[0].Key == "location" {
			touchesLocation = true
			break
		}
	}
	if !touchesLocation {
		return false
	}

	masked := jsonc.StripComments(raw)
	obj, err := jsonc.ScanObject(masked)
	if err != nil {
		return false
	}
	for _, m := range obj.Members {
		if m.Key == "location" {
			return false
		}
	}
	return true
}

// listenEditValue 与 MarshalJSONFile 用同一套编码：单条写成标量，多条写成数组。
func listenEditValue(listens []string) []byte {
	normalized := normalizeListens(listens)
	if len(normalized) == 0 {
		normalized = []string{"80"}
	}
	return mustJSON(schema.FlexList(normalized))
}

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return data
}

func sameText(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimSpace(a[i]) != strings.TrimSpace(b[i]) {
			return false
		}
	}
	return true
}
