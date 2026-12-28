package response

import (
	"net/http"
	"sync/atomic"
	"time"
)

type dateEntry struct {
	sec  int64
	text string
}

// dateCache 按 Unix 秒缓存格式化结果：每个响应都要带 Date 头，
// 单原子指针同时发布秒数与日期串，消除跨秒边界的滞后撕裂。
var dateCache atomic.Pointer[dateEntry]

// CachedDate 返回当前秒的 RFC 7231 日期串
// （IMF-fixdate："Mon, 02 Jan 2006 15:04:05 GMT"）。
// 并发安全；跨秒边界时由先到的请求负责刷新。
func CachedDate() string {
	now := time.Now()
	sec := now.Unix()
	if cur := dateCache.Load(); cur != nil && cur.sec == sec {
		return cur.text
	}
	text := now.UTC().Format(http.TimeFormat)
	dateCache.Store(&dateEntry{sec: sec, text: text})
	return text
}
