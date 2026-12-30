package cachecmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fast-https/config"
	"fast-https/management/operation"
	"fast-https/management/state"
)

// writeEnv 写一个带 include 目录的最小主配置（一个内联站点，无缓存区）。
func writeEnv(t *testing.T) (mainPath, sites string) {
	t.Helper()
	dir := t.TempDir()
	sites = filepath.Join(dir, "conf.d")
	if err := os.MkdirAll(sites, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath = filepath.Join(dir, "fast-https.json")
	body := fmt.Sprintf(`{
  "http": {
    "include": [%q],
    "server": [{"listen": 18080, "server_name": "a.local",
      "location": [{"url": "/", "type": "local", "root": "."}]}]
  }
}`, sites)
	if err := os.WriteFile(mainPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return mainPath, sites
}

func runCache(t *testing.T, mainPath string, args ...string) (string, error) {
	t.Helper()
	// 测试进程没有交互终端，写命令必须显式 --yes。
	return runCacheRaw(t, mainPath, append(args, "--yes")...)
}

func runCacheRaw(t *testing.T, mainPath string, args ...string) (string, error) {
	t.Helper()
	cmd := NewCacheCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append(args, "--config", mainPath))
	err := cmd.Execute()
	return out.String(), err
}

func TestCacheAddListDelete(t *testing.T) {
	mainPath, _ := writeEnv(t)

	if _, err := runCacheRaw(t, mainPath, "add", "--name", "edge", "--path", "./cache/edge",
		"--valid", "200:10m"); err == nil {
		t.Fatal("非终端写操作应要求 --yes")
	}
	if _, err := runCache(t, mainPath, "add", "--name", "edge", "--path", "./cache/edge",
		"--valid", "200:10m", "--valid", "any:30s", "--max-size", "1024"); err != nil {
		t.Fatalf("add: %v", err)
	}
	zones, err := config.ReadCacheZones(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(zones) != 1 || zones[0].Name != "edge" || zones[0].MaxSize != 1024 {
		t.Fatalf("zones = %+v", zones)
	}

	// 重名按 CONFLICT 拒绝。
	if _, err := runCache(t, mainPath, "add", "--name", "edge", "--path", "./other"); err == nil {
		t.Fatal("重名应报错")
	}

	if _, err := runCache(t, mainPath, "update", "edge", "--max-size", "2048"); err != nil {
		t.Fatalf("update: %v", err)
	}
	zones, _ = config.ReadCacheZones(mainPath)
	if zones[0].MaxSize != 2048 {
		t.Fatalf("max_size = %d", zones[0].MaxSize)
	}

	if _, err := runCache(t, mainPath, "delete", "edge"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	zones, _ = config.ReadCacheZones(mainPath)
	if len(zones) != 0 {
		t.Fatalf("zones = %+v", zones)
	}
}

// 仍被站点引用的缓存区不能删：CLI 要把引用位置说出来。
func TestCacheDeleteRefusesReferencedZone(t *testing.T) {
	mainPath, sites := writeEnv(t)
	if _, err := runCache(t, mainPath, "add", "--name", "edge", "--path", "./cache", "--valid", "any:10s"); err != nil {
		t.Fatal(err)
	}
	site := `{"listen": 18081, "server_name": "b.local",
  "location": [{"url": "/", "type": "proxy", "proxy_pass": "http://127.0.0.1:8081", "proxy_cache": "edge"}]}`
	if err := os.WriteFile(filepath.Join(sites, "b.json"), []byte(site), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := runCache(t, mainPath, "delete", "edge")
	if err == nil {
		t.Fatal("被引用的缓存区应拒绝删除")
	}
	if !strings.Contains(err.Error(), "still referenced") || !strings.Contains(err.Error(), "b.json") {
		t.Fatalf("err = %v", err)
	}
}

// --purge 才删磁盘目录：默认只删配置，目录与缓存文件保留。
func TestCacheDeletePurgeOnlyWhenAsked(t *testing.T) {
	mainPath, _ := writeEnv(t)
	keepDir := filepath.Join(t.TempDir(), "cache", "keep")
	purgeDir := filepath.Join(t.TempDir(), "cache", "purge")
	for _, dir := range []string{keepDir, purgeDir} {
		if err := os.MkdirAll(filepath.Join(dir, "aa", "bb"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runCache(t, mainPath, "add", "--name", "keep", "--path", keepDir, "--valid", "any:10s"); err != nil {
		t.Fatalf("add keep: %v", err)
	}
	if _, err := runCache(t, mainPath, "add", "--name", "purge", "--path", purgeDir, "--valid", "any:10s"); err != nil {
		t.Fatalf("add purge: %v", err)
	}

	if _, err := runCache(t, mainPath, "delete", "keep"); err != nil {
		t.Fatalf("delete keep: %v", err)
	}
	if _, err := os.Stat(keepDir); err != nil {
		t.Fatalf("不带 --purge 应保留目录: %v", err)
	}

	if _, err := runCache(t, mainPath, "delete", "purge", "--purge"); err != nil {
		t.Fatalf("delete purge: %v", err)
	}
	if _, err := os.Stat(purgeDir); !os.IsNotExist(err) {
		t.Fatalf("带 --purge 应删除目录, stat err = %v", err)
	}
}

// 装完包还没 start 过、自签证书尚未生成时，缓存区的增删仍要可用：
// 校验按候选树语义把证书缺失降级为告警，不能因为证书挡住无关改动。
func TestCacheOpsTolerateMissingAutoCert(t *testing.T) {
	mainPath, sites := writeEnv(t)
	site := `{"listen": [18082, "18443 ssl h2"], "server_name": "localhost",
  "ssl_certificate": "./cert/localhost.pem",
  "ssl_certificate_key": "./cert/localhost-key.pem",
  "location": [{"url": "/", "type": "local", "root": "./httpdoc/root"}]}`
	if err := os.WriteFile(filepath.Join(sites, "default.json"), []byte(site), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := runCache(t, mainPath, "add", "--name", "default_cache",
		"--path", "./cache", "--valid", "200:1h", "--valid", "any:5m"); err != nil {
		t.Fatalf("证书未生成时添加缓存区不应失败: %v", err)
	}
	if _, err := runCache(t, mainPath, "delete", "default_cache"); err != nil {
		t.Fatalf("证书未生成时删除缓存区不应失败: %v", err)
	}
}

// 缓存区写操作要留 operation 记录：桌面端「操作记录」与 operation list 都读它。
func TestCacheOpsAreRecorded(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("FASTHTTPS_STATE_DIR", stateDir)
	mainPath, _ := writeEnv(t)

	if _, err := runCache(t, mainPath, "add", "--name", "default_cache",
		"--path", "./cache", "--valid", "200:1h"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCache(t, mainPath, "delete", "default_cache"); err != nil {
		t.Fatal(err)
	}

	recs, err := operation.Store{Dir: state.Dir{Root: stateDir}}.List(operation.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range recs {
		got[r.Command] = r.Status
	}
	for _, id := range []string{"cache.add", "cache.delete"} {
		if got[id] != operation.StatusSucceeded {
			t.Fatalf("%s 记录缺失或状态不对：%+v", id, got)
		}
	}
}

// 非法 valid 必须在写盘前被完整校验拦下。
func TestCacheAddRejectsInvalidValid(t *testing.T) {
	mainPath, _ := writeEnv(t)
	if _, err := runCache(t, mainPath, "add", "--name", "edge", "--path", "./cache", "--valid", "10s"); err == nil {
		t.Fatal("非法 valid 应报错")
	}
	zones, _ := config.ReadCacheZones(mainPath)
	if len(zones) != 0 {
		t.Fatalf("校验失败不应写入：%+v", zones)
	}
}
