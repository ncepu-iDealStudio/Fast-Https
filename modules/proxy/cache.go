package proxy

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/timeutil"
	"fast-https/modules/cache"
	"fast-https/runtime/response"
	"net/http"
	"net/textproto"
	"sort"
	"strconv"
	"strings"
)

// defaultCacheMethods 是未配置 proxy_cache.methods 时允许读写缓存的方法。
// 只放行幂等方法：其余方法可能改变上游状态，缓存它们的响应会造成数据错乱。
var defaultCacheMethods = []string{"GET", "HEAD"}

// ProxyCache 是某个 location 引用的缓存区策略。
type ProxyCache struct {
	zone    string
	valid   []string
	path    string
	maxSize int
}

// NewProxyCache 用主配置里的缓存区构造 location 的策略。
// 站点不再持有目录、容量与键：这些都属于缓存区。
func NewProxyCache(zone config.CacheZone) *ProxyCache {
	return &ProxyCache{
		zone:    zone.Name,
		valid:   zone.Valid,
		path:    zone.Path,
		maxSize: zone.MaxSize,
	}
}

// methodAllowed 判断该请求方法允许读写缓存。方法固定为 GET 与 HEAD：
// 集群共享的缓存区不应该被 PUT/POST 的响应污染。
func (pc *ProxyCache) methodAllowed(method string) bool {
	for _, allowed := range defaultCacheMethods {
		if strings.EqualFold(strings.TrimSpace(allowed), method) {
			return true
		}
	}
	return false
}

// CacheKey 返回该请求的缓存键；未引用缓存区或区没有目录时返回空串。
// 键里带区名：两个区即使 URI 相同也不会命中彼此的条目。
func (pc *ProxyCache) CacheKey(ev *core.Event) string {
	if pc.zone == "" || pc.path == "" {
		return ""
	}
	return cache.GetMd5(pc.zone + "|" + ev.GetCommandParsedStr("$host$request_uri"))
}

// ExpireFor 返回状态码对应的缓存时长（秒），0 表示该响应不缓存。
//
// 精确匹配优先，"any" 作为兜底；格式错误的配置项直接跳过而不是 panic。
func (pc *ProxyCache) ExpireFor(status int) int {
	code := strconv.Itoa(status)
	exact := -1
	fallback := 0
	for _, item := range pc.valid {
		name, duration, ok := strings.Cut(item, ":")
		if !ok {
			continue
		}
		switch name = strings.TrimSpace(name); name {
		case "any":
			fallback = timeutil.ParseTime(strings.TrimSpace(duration))
		case code:
			exact = timeutil.ParseTime(strings.TrimSpace(duration))
		}
	}
	if exact >= 0 {
		return exact
	}
	return fallback
}

// Serve 命中缓存时把条目还原进 ev.RR.Res，并返回状态码。
// 未命中、客户端要求不走缓存、携带认证凭据/Range、或者键为空都返回 false。
//
// 支持两级 Vary 变体匹配（CACHE-001）与 If-None-Match / If-Modified-Since
// 条件请求 304 响应（CACHE-002）。
func (pc *ProxyCache) Serve(ev *core.Event) (int, bool) {
	if !pc.methodAllowed(ev.RR.Req.Method) {
		return 0, false
	}
	if pc.clientDisablesCache(ev) || ev.RR.Req.HeaderFold("Authorization") != "" || ev.RR.Req.HeaderFold("Range") != "" {
		return 0, false
	}
	baseKey := pc.CacheKey(ev)
	if baseKey == "" {
		return 0, false
	}
	ev.CacheLookup = true
	entry, ok := cache.GCacheContainer.ReadCache(baseKey)
	if !ok {
		return 0, false
	}
	if len(entry.VaryFields) > 0 {
		if !varyMatches(ev, entry.VaryFields, entry.VaryValues) {
			variantKey := pc.varyCacheKey(baseKey, entry.VaryFields, collectVaryValues(ev, entry.VaryFields))
			variantEntry, vok := cache.GCacheContainer.ReadCache(variantKey)
			if !vok || !varyMatches(ev, variantEntry.VaryFields, variantEntry.VaryValues) {
				return 0, false
			}
			entry = variantEntry
		}
	}
	ev.CacheHit = true
	if entry.Status == http.StatusOK && conditionalNotModified(ev, entry) {
		ev.RR.Res = cachedNotModifiedResponse(entry)
		return http.StatusNotModified, true
	}
	ev.RR.Res = cachedResponse(entry)
	return entry.Status, true
}

// Store 把当前响应写入缓存。status 为上游返回的状态码。
// HEAD 响应没有正文（但允许在 Serve 中读命中 GET 缓存），禁止把 HEAD 的空包体写进共享缓存以免把后续 GET 投毒成 0 字节。
func (pc *ProxyCache) Store(ev *core.Event, status int) {
	if !pc.methodAllowed(ev.RR.Req.Method) || strings.EqualFold(strings.TrimSpace(ev.RR.Req.Method), "HEAD") {
		return
	}
	// 1xx、206（分段响应）和 304（无正文）禁止写入共享缓存，避免在 any:<ttl> 下造成共享缓存投毒/DoS。
	if (status >= 100 && status < 200) || status == 206 || status == 304 {
		return
	}
	// 请求 no-cache 要求回源，允许用可缓存的新响应刷新旧条目。
	// no-store、认证凭据或 Range 分段请求不能写入共享缓存。
	if strings.Contains(strings.ToLower(ev.RR.Req.HeaderFold("Cache-Control")), "no-store") ||
		ev.RR.Req.HeaderFold("Authorization") != "" ||
		ev.RR.Req.HeaderFold("Range") != "" {
		return
	}
	baseKey := pc.CacheKey(ev)
	if baseKey == "" || ev.RR.Res == nil {
		return
	}
	if pc.responseDisablesCache(ev.RR.Res) {
		return
	}
	expire := pc.ExpireFor(status)
	if expire <= 0 {
		return
	}
	varyFields, uncacheable := parseVaryHeader(getHeaderCI(ev.RR.Res.Headers, "Vary"))
	if uncacheable {
		return
	}
	varyValues := collectVaryValues(ev, varyFields)
	entry := cache.CacheEntry{
		FirstLine:  ev.RR.Res.FirstLine,
		Status:     status,
		Headers:    cacheableHeaders(ev.RR.Res.Headers),
		Data:       append([]byte(nil), ev.RR.Res.Body...),
		VaryFields: varyFields,
		VaryValues: varyValues,
	}
	if len(varyFields) > 0 {
		variantKey := pc.varyCacheKey(baseKey, varyFields, varyValues)
		cache.GCacheContainer.WriteCache(variantKey, expire, pc.maxSize, pc.path, entry)
	}
	cache.GCacheContainer.WriteCache(baseKey, expire, pc.maxSize, pc.path, entry)
}

// clientDisablesCache 判断请求是否显式要求不使用缓存。
func (pc *ProxyCache) clientDisablesCache(ev *core.Event) bool {
	directive := strings.ToLower(ev.RR.Req.HeaderFold("Cache-Control"))
	return strings.Contains(directive, "no-cache") || strings.Contains(directive, "no-store")
}

// responseDisablesCache 判断上游响应是否声明不可进入共享缓存，
// 或已带上游 Content-Encoding（缓存键未开启编码转码协商，存已压缩体会导致不支持该编码的客户端收到乱码）。
func (pc *ProxyCache) responseDisablesCache(res *response.Response) bool {
	if res == nil {
		return true
	}
	cc := strings.ToLower(getHeaderCI(res.Headers, "Cache-Control"))
	if strings.Contains(cc, "no-store") || strings.Contains(cc, "no-cache") || strings.Contains(cc, "private") {
		return true
	}
	// 含 Set-Cookie 或 Content-Range 的响应可能携带用户会话或局部字节，禁止进入共享缓存。
	if len(res.SetCookies) > 0 || strings.TrimSpace(getHeaderCI(res.Headers, "Set-Cookie")) != "" || strings.TrimSpace(getHeaderCI(res.Headers, "Content-Range")) != "" {
		return true
	}
	if _, uncacheable := parseVaryHeader(getHeaderCI(res.Headers, "Vary")); uncacheable {
		return true
	}
	if strings.TrimSpace(getHeaderCI(res.Headers, "Content-Encoding")) != "" {
		return true
	}
	return false
}

// droppedHeaders 是回放缓存响应时必须剔除的头。
var droppedHeaders = map[string]struct{}{
	// 逐跳头：只对当次连接有效，不能存也不能回放。
	"Connection":          {},
	"Keep-Alive":          {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Te":                  {},
	"Trailer":             {},
	// 逐用户头：回放给其他客户端会造成会话串号。
	"Set-Cookie": {},
	// 回放时按当前时间与缓存体长度重写。
	"Date":           {},
	"Content-Length": {},
}

// cacheableHeaders 复制一份可缓存的头。
// 先按 CanonicalMIMEHeaderKey 规范化再匹配 droppedHeaders，防止非规范大小写的 Set-Cookie 绕过（CACHE-003）。
func cacheableHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for key, value := range headers {
		canonical := textproto.CanonicalMIMEHeaderKey(key)
		if _, skip := droppedHeaders[canonical]; skip {
			continue
		}
		out[key] = value
	}
	return out
}

// getHeaderCI 按大小写无关方式从响应头 map 中读取值。
func getHeaderCI(headers map[string]string, name string) string {
	if v, ok := headers[name]; ok {
		return v
	}
	canonical := textproto.CanonicalMIMEHeaderKey(name)
	if v, ok := headers[canonical]; ok {
		return v
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// uncacheableVaryHeaders 是携带用户私有凭据、禁止写入共享缓存的 Vary 头。
var uncacheableVaryHeaders = map[string]struct{}{
	"Cookie":              {},
	"Set-Cookie":          {},
	"Authorization":       {},
	"Proxy-Authorization": {},
}

// parseVaryHeader 解析 Vary 响应头，返回规范化、排序去重后的头名列表；
// 若包含 "*" 或敏感凭据头则 uncacheable=true，禁止进入共享缓存（RFC 9111 §4.1 & CACHE-001）。
func parseVaryHeader(raw string) (fields []string, uncacheable bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	seen := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		if token == "*" {
			return nil, true
		}
		canonical := textproto.CanonicalMIMEHeaderKey(token)
		if _, bad := uncacheableVaryHeaders[canonical]; bad {
			return nil, true
		}
		if _, exists := seen[canonical]; !exists {
			seen[canonical] = struct{}{}
			fields = append(fields, canonical)
		}
	}
	sort.Strings(fields)
	return fields, false
}

func collectVaryValues(ev *core.Event, fields []string) map[string]string {
	if len(fields) == 0 {
		return nil
	}
	vals := make(map[string]string, len(fields))
	for _, f := range fields {
		vals[f] = strings.TrimSpace(ev.RR.Req.HeaderFold(f))
	}
	return vals
}

func varyMatches(ev *core.Event, fields []string, stored map[string]string) bool {
	for _, f := range fields {
		if strings.TrimSpace(ev.RR.Req.HeaderFold(f)) != stored[f] {
			return false
		}
	}
	return true
}

func (pc *ProxyCache) varyCacheKey(baseKey string, fields []string, vals map[string]string) string {
	var b strings.Builder
	b.WriteString(baseKey)
	b.WriteString("|vary")
	for _, f := range fields {
		b.WriteByte('|')
		b.WriteString(f)
		b.WriteByte('=')
		b.WriteString(vals[f])
	}
	return cache.GetMd5(b.String())
}

// conditionalNotModified 按 RFC 9110 §13.2.2 判定缓存命中的响应是否应返回 304 Not Modified。
// If-None-Match 存在时只以 ETag 为准，忽略 If-Modified-Since。
func conditionalNotModified(ev *core.Event, entry *cache.CacheEntry) bool {
	inm := strings.TrimSpace(ev.RR.Req.HeaderFold("If-None-Match"))
	if inm != "" {
		etag := strings.TrimSpace(getHeaderCI(entry.Headers, "ETag"))
		if etag == "" {
			return false
		}
		return matchIfNoneMatch(inm, etag)
	}

	ims := strings.TrimSpace(ev.RR.Req.HeaderFold("If-Modified-Since"))
	if ims == "" {
		return false
	}
	lastModRaw := strings.TrimSpace(getHeaderCI(entry.Headers, "Last-Modified"))
	if lastModRaw == "" {
		return false
	}
	imsTime, err := http.ParseTime(ims)
	if err != nil {
		return false
	}
	lastModTime, err := http.ParseTime(lastModRaw)
	if err != nil {
		return false
	}
	return !lastModTime.After(imsTime)
}

// matchIfNoneMatch 按 RFC 9110 §13.1.2 弱比较规则匹配 If-None-Match 列表与响应 ETag。
func matchIfNoneMatch(headerVal, etag string) bool {
	if headerVal == "*" {
		return true
	}
	target := stripWeakETag(etag)
	for _, item := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(item)
		if cand == "*" {
			return true
		}
		if stripWeakETag(cand) == target {
			return true
		}
	}
	return false
}

func stripWeakETag(tag string) string {
	tag = strings.TrimSpace(tag)
	if strings.HasPrefix(tag, "W/") || strings.HasPrefix(tag, "w/") {
		return strings.TrimSpace(tag[2:])
	}
	return tag
}

// notModifiedHeaders 是 304 响应按 RFC 9110 §15.4.5 应保留的元数据头。
var notModifiedHeaders = []string{
	"ETag",
	"Cache-Control",
	"Expires",
	"Last-Modified",
	"Vary",
	"Content-Location",
}

func cachedNotModifiedResponse(entry *cache.CacheEntry) *response.Response {
	res := response.ResponseInit()
	res.FirstLine = "HTTP/1.1 304 Not Modified"
	for _, h := range notModifiedHeaders {
		if v := getHeaderCI(entry.Headers, h); v != "" {
			res.SetHeader(h, v)
		}
	}
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", response.CachedDate())
	res.Body = nil
	return res
}

// cachedResponse 把缓存条目还原成响应。
func cachedResponse(entry *cache.CacheEntry) *response.Response {
	res := response.ResponseInit()
	res.FirstLine = entry.FirstLine
	for key, value := range entry.Headers {
		res.Headers[key] = value
	}
	res.SetHeader("Server", "Fast-Https")
	res.SetHeader("Date", response.CachedDate())
	if entry.Status != 204 && entry.Status != 304 {
		res.SetHeader("Content-Length", strconv.Itoa(len(entry.Data)))
	}
	res.Body = append([]byte(nil), entry.Data...)
	return res
}
