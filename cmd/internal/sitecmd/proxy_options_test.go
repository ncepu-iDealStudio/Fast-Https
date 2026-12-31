package sitecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSiteAndLocationProxyTimeoutAndBufferingCLI(t *testing.T) {
	mainPath, includeDir := newSiteEnv(t)

	// 1. site add 带代理超时与关闭缓冲。
	if _, err := runSiteSubcmd(t, mainPath, "add",
		"--domain", "sse.example",
		"--listen", "18091",
		"--proxy-pass", "http://127.0.0.1:9000",
		"--proxy-connect-timeout", "5",
		"--proxy-read-timeout", "180",
		"--proxy-send-timeout", "30",
		"--proxy-buffering=false",
		"--yes"); err != nil {
		t.Fatalf("site add proxy: %v", err)
	}

	sitePath := filepath.Join(includeDir, "sse.example.json")
	locs := readLocations(t, sitePath)
	if len(locs) != 1 {
		t.Fatalf("locations = %+v", locs)
	}
	if locs[0].ProxyConnectTimeout == nil || *locs[0].ProxyConnectTimeout != 5 ||
		locs[0].ProxyReadTimeout == nil || *locs[0].ProxyReadTimeout != 180 ||
		locs[0].ProxySendTimeout == nil || *locs[0].ProxySendTimeout != 30 ||
		locs[0].ProxyBuffering == nil || *locs[0].ProxyBuffering != false {
		t.Fatalf("unexpected proxy options after add: %+v", locs[0])
	}

	// 2. site update 清除超时（传 0）并恢复默认缓冲（true），JSON 中对应键应被移除。
	if _, err := runSiteSubcmd(t, mainPath, "update", "sse.example",
		"--proxy-connect-timeout", "0",
		"--proxy-read-timeout", "0",
		"--proxy-send-timeout", "0",
		"--proxy-buffering=true",
		"--yes"); err != nil {
		t.Fatalf("site update clear proxy options: %v", err)
	}
	raw, err := os.ReadFile(sitePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"proxy_connect_timeout", "proxy_read_timeout", "proxy_send_timeout", "proxy_buffering"} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("expected %s to be deleted after reset:\n%s", key, raw)
		}
	}

	// 3. 额外 location add / update 支持代理超时与缓冲配置，切换为 local 时自动清理代理专属键。
	if _, err := runSiteSubcmd(t, mainPath, "location", "add", "sse.example",
		"--url", "/v1/stream",
		"--type", "proxy",
		"--proxy-pass", "http://127.0.0.1:9001",
		"--proxy-read-timeout", "300",
		"--proxy-buffering=false",
		"--yes"); err != nil {
		t.Fatalf("location add stream: %v", err)
	}
	locs = readLocations(t, sitePath)
	if len(locs) != 2 || locs[1].ProxyReadTimeout == nil || *locs[1].ProxyReadTimeout != 300 ||
		locs[1].ProxyBuffering == nil || *locs[1].ProxyBuffering != false {
		t.Fatalf("extra location options = %+v", locs)
	}

	if _, err := runSiteSubcmd(t, mainPath, "location", "update", "sse.example",
		"--url", "/v1/stream",
		"--type", "local",
		"--root", t.TempDir(),
		"--yes"); err != nil {
		t.Fatalf("location switch proxy -> local: %v", err)
	}
	raw, err = os.ReadFile(sitePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "proxy_read_timeout") || strings.Contains(string(raw), "proxy_buffering") {
		t.Fatalf("switching extra location to local must clear proxy options:\n%s", raw)
	}

	// 4. local 站点传 --proxy-read-timeout 应被拒绝。
	if _, err := runSiteSubcmd(t, mainPath, "add",
		"--domain", "static.example",
		"--listen", "18092",
		"--root", t.TempDir(),
		"--proxy-read-timeout", "60",
		"--yes"); err == nil {
		t.Fatal("expected local site with --proxy-read-timeout to fail")
	}
}
