package static

import (
	"strconv"
	"strings"
	"time"
)

// buildWeakETag 基于文件纳秒级修改时间与字节大小生成弱 ETag（STA-001）。
// 使用弱实体标签以兼容动态压缩（gzip/br）场景下语义等价但字节流不同的表示。
func buildWeakETag(size int64, modtime time.Time) string {
	return `W/"` + strconv.FormatInt(modtime.UTC().UnixNano(), 16) + `-` + strconv.FormatInt(size, 16) + `"`
}

// matchIfNoneMatch 按 RFC 9110 §13.1.2 弱比较规则匹配 If-None-Match。
func matchIfNoneMatch(headerVal, etag string) bool {
	if headerVal == "*" {
		return true
	}
	target := stripWeakPrefix(etag)
	for _, item := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(item)
		if cand == "*" {
			return true
		}
		if stripWeakPrefix(cand) == target {
			return true
		}
	}
	return false
}

func stripWeakPrefix(tag string) string {
	tag = strings.TrimSpace(tag)
	if strings.HasPrefix(tag, "W/") || strings.HasPrefix(tag, "w/") {
		return strings.TrimSpace(tag[2:])
	}
	return tag
}
