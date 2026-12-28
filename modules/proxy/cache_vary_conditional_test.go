package proxy

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/response"
	"net/http"
	"testing"
)

func newCacheTestEvent(t *testing.T, uri string, headers map[string]string) *core.Event {
	t.Helper()
	ev := newCacheKeyEvent(t, "example.com", uri)
	for k, v := range headers {
		ev.RR.Req.Headers[k] = v
	}
	ev.RR.Res = response.ResponseInit()
	return ev
}

func TestProxyCacheVarySeparatesVariantsAndRejectsWildcard(t *testing.T) {
	dir := t.TempDir()
	pc := NewProxyCache(config.CacheZone{
		Name:    "vary_zone_" + t.Name(),
		Path:    dir,
		Valid:   []string{"200:60s"},
		MaxSize: 10 << 20,
	})

	// 1. 中文请求写入带 Vary: Accept-Language 的响应
	evZH := newCacheTestEvent(t, "/page", map[string]string{"Accept-Language": "zh-CN"})
	evZH.RR.Res.FirstLine = "HTTP/1.1 200 OK"
	evZH.RR.Res.Headers["Vary"] = "Accept-Language"
	evZH.RR.Res.Body = []byte("你好")
	pc.Store(evZH, 200)
	baseKey := pc.CacheKey(evZH)
	zhVariantKey := pc.varyCacheKey(baseKey, []string{"Accept-Language"}, map[string]string{"Accept-Language": "zh-CN"})
	enVariantKey := pc.varyCacheKey(baseKey, []string{"Accept-Language"}, map[string]string{"Accept-Language": "en-US"})
	waitCached(t, baseKey)
	waitCached(t, zhVariantKey)
	t.Cleanup(func() {
		untrack(baseKey)
		untrack(zhVariantKey)
		untrack(enVariantKey)
	})

	// 2. 英文请求不应命中中文缓存
	evENCheck := newCacheTestEvent(t, "/page", map[string]string{"Accept-Language": "en-US"})
	if _, ok := pc.Serve(evENCheck); ok {
		t.Fatal("en-US request unexpectedly hit zh-CN cached response")
	}

	// 3. 英文请求回源后写入自己的变体
	evENStore := newCacheTestEvent(t, "/page", map[string]string{"Accept-Language": "en-US"})
	evENStore.RR.Res.FirstLine = "HTTP/1.1 200 OK"
	evENStore.RR.Res.Headers["Vary"] = "Accept-Language"
	evENStore.RR.Res.Body = []byte("Hello")
	pc.Store(evENStore, 200)
	waitCached(t, enVariantKey)

	// 4. 两个变体应共存，互不串号且互不驱逐
	evZHRead := newCacheTestEvent(t, "/page", map[string]string{"Accept-Language": "zh-CN"})
	status, ok := pc.Serve(evZHRead)
	if !ok || status != 200 || string(evZHRead.RR.Res.Body) != "你好" {
		t.Fatalf("zh-CN hit failed: ok=%v status=%d body=%q", ok, status, string(evZHRead.RR.Res.Body))
	}

	evENRead := newCacheTestEvent(t, "/page", map[string]string{"Accept-Language": "en-US"})
	status, ok = pc.Serve(evENRead)
	if !ok || status != 200 || string(evENRead.RR.Res.Body) != "Hello" {
		t.Fatalf("en-US hit failed: ok=%v status=%d body=%q", ok, status, string(evENRead.RR.Res.Body))
	}

	// 5. Vary 包含 *（即使是逗号列表形式）禁止缓存
	evWild := newCacheTestEvent(t, "/wildcard", nil)
	evWild.RR.Res.FirstLine = "HTTP/1.1 200 OK"
	evWild.RR.Res.Headers["Vary"] = "Accept-Language, *"
	evWild.RR.Res.Body = []byte("secret")
	pc.Store(evWild, 200)

	evWildRead := newCacheTestEvent(t, "/wildcard", nil)
	if _, ok := pc.Serve(evWildRead); ok {
		t.Fatal("response with Vary containing * must not be cached")
	}
}

func TestProxyCacheConditionalNotModifiedAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	pc := NewProxyCache(config.CacheZone{
		Name:    "cond_zone_" + t.Name(),
		Path:    dir,
		Valid:   []string{"200:60s"},
		MaxSize: 10 << 20,
	})

	lastMod := "Wed, 21 Oct 2025 07:28:00 GMT"
	evStore := newCacheTestEvent(t, "/asset.js", nil)
	evStore.RR.Res.FirstLine = "HTTP/1.1 200 OK"
	evStore.RR.Res.Headers["ETag"] = `"v1"`
	evStore.RR.Res.Headers["Last-Modified"] = lastMod
	evStore.RR.Res.Headers["Cache-Control"] = "public, max-age=60"
	evStore.RR.Res.Headers["keep-alive"] = "timeout=5" // CACHE-003: 非规范大小写逐跳头必须被剔除
	evStore.RR.Res.Body = []byte("console.log(1)")
	pc.Store(evStore, 200)
	assetKey := pc.CacheKey(evStore)
	waitCached(t, assetKey)
	t.Cleanup(func() { untrack(assetKey) })

	// 验证 CACHE-003：非规范大小写 set-cookie 同样触发共享缓存拒存，无法绕过大小写敏感检查
	evCookie := newCacheTestEvent(t, "/private.js", nil)
	evCookie.RR.Res.FirstLine = "HTTP/1.1 200 OK"
	evCookie.RR.Res.Headers["set-cookie"] = "sid=leak"
	evCookie.RR.Res.Body = []byte("secret")
	pc.Store(evCookie, 200)
	if _, ok := pc.Serve(newCacheTestEvent(t, "/private.js", nil)); ok {
		t.Fatal("lowercase set-cookie response must not enter shared cache")
	}

	// 1. If-None-Match 弱比较匹配 -> 304 且无正文
	evINM := newCacheTestEvent(t, "/asset.js", map[string]string{"If-None-Match": `W/"v1"`})
	status, ok := pc.Serve(evINM)
	if !ok || status != http.StatusNotModified {
		t.Fatalf("expected 304 for matching If-None-Match, got ok=%v status=%d", ok, status)
	}
	if len(evINM.RR.Res.Body) != 0 {
		t.Fatalf("expected empty body for 304, got %q", string(evINM.RR.Res.Body))
	}
	if evINM.RR.Res.Headers["ETag"] != `"v1"` {
		t.Fatalf("expected ETag preserved on 304, got %q", evINM.RR.Res.Headers["ETag"])
	}

	// 2. 同时携带 If-None-Match（不匹配）与 If-Modified-Since（匹配）-> 按 RFC 9110 §13.2.2 必须回 200
	evBoth := newCacheTestEvent(t, "/asset.js", map[string]string{
		"If-None-Match":     `"v2"`,
		"If-Modified-Since": lastMod,
	})
	status, ok = pc.Serve(evBoth)
	if !ok || status != http.StatusOK || string(evBoth.RR.Res.Body) != "console.log(1)" {
		t.Fatalf("expected 200 when If-None-Match mismatches even if IMS matches, got ok=%v status=%d", ok, status)
	}
	// 验证 CACHE-003：小写逐跳头 keep-alive 未进入缓存
	if getHeaderCI(evBoth.RR.Res.Headers, "Keep-Alive") != "" {
		t.Fatalf("lowercase keep-alive leaked into cached response: %v", evBoth.RR.Res.Headers)
	}

	// 3. 仅携带 If-Modified-Since（等于或晚于 Last-Modified）-> 304
	evIMS := newCacheTestEvent(t, "/asset.js", map[string]string{"If-Modified-Since": lastMod})
	status, ok = pc.Serve(evIMS)
	if !ok || status != http.StatusNotModified || len(evIMS.RR.Res.Body) != 0 {
		t.Fatalf("expected 304 for matching If-Modified-Since, got ok=%v status=%d", ok, status)
	}

	// 4. 仅携带更早的 If-Modified-Since -> 200
	evIMSOld := newCacheTestEvent(t, "/asset.js", map[string]string{"If-Modified-Since": "Tue, 20 Oct 2025 07:28:00 GMT"})
	status, ok = pc.Serve(evIMSOld)
	if !ok || status != http.StatusOK {
		t.Fatalf("expected 200 for older If-Modified-Since, got ok=%v status=%d", ok, status)
	}
}
