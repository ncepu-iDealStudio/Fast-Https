package appfirewall

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"fast-https/config"
	"fast-https/runtime/listener"
	"fast-https/infra/logging"
)

func cfgWith(rules []string, waf *config.WAFConfig) *config.Fast_Https {
	return &config.Fast_Https{
		Waf: waf,
		Servers: []config.Server{{
			Listen:     "80",
			ServerName: "a.local",
			Path:       []config.Path{{PathName: "/", AppFireWall: rules}},
		}},
	}
}

func TestWAFZeroCostDefault(t *testing.T) {
	ResetStatsForTest()
	if err := BuildWAF(cfgWith(nil, nil)); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()
	if current.Load() != nil {
		t.Fatal("engine must not be built without firewall config")
	}
	if !Allowed(nil, testEvent("POST", "/login", "user=admin&pswd=' OR '1'='1")) {
		t.Error("nil engine must allow every request")
	}
	snap, _ := Snapshot()
	if snap.Enabled || snap.InspectedTotal != 0 {
		t.Errorf("unexpected snapshot when disabled: %+v", snap)
	}
}

// enforce 模式下 SQL 注入被阻断，正常请求放行，且不修改原始请求体。
func TestWAFEnforceBlocksSQLiAndPreservesBody(t *testing.T) {
	ResetStatsForTest()
	if err := BuildWAF(cfgWith([]string{"sql"}, nil)); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()
	if current.Load() == nil {
		t.Fatal("engine should be built when appfirewall is configured")
	}

	attack := testEvent("POST", "/login", "user=admin&pswd=' OR '1'='1")
	if Allowed(nil, attack) {
		t.Error("sqli payload should be blocked in enforce mode")
	}
	normalBody := "user=admin&pswd=hello-world-2026"
	normal := testEvent("POST", "/login", normalBody)
	if !Allowed(nil, normal) {
		t.Error("normal request should pass")
	}
	if normal.RR.Req.Body.String() != normalBody {
		t.Fatalf("WAF mutated request body: got %q, want %q", normal.RR.Req.Body.String(), normalBody)
	}

	snap, _ := Snapshot()
	if snap.InspectedTotal != 2 || snap.BlockedTotal != 1 || snap.PassedTotal != 1 {
		t.Fatalf("unexpected stats: %+v", snap)
	}
	if snap.ByDetector["sqli"] < 1 {
		t.Fatalf("expected sqli detector hit in stats: %+v", snap.ByDetector)
	}
}

// monitor 模式只记录安全日志不阻断（修复历史断言反写缺陷）。
func TestWAFMonitorDoesNotBlockAndLogs(t *testing.T) {
	ResetStatsForTest()
	dir := t.TempDir()
	t.Cleanup(logging.CloseLogFiles)
	if err := logging.Open(dir); err != nil {
		t.Fatal(err)
	}

	if err := BuildWAF(cfgWith([]string{"sql"}, &config.WAFConfig{Mode: "monitor"})); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()

	ev := testEvent("POST", "/login?token=secret123", "user=admin&pswd=' OR '1'='1")
	if !Allowed(nil, ev) {
		t.Fatal("monitor mode must allow request instead of blocking")
	}

	snap, _ := Snapshot()
	if snap.Mode != "monitor" || snap.BlockedTotal != 0 || snap.MonitoredTotal != 1 {
		t.Fatalf("unexpected monitor stats: %+v", snap)
	}

	raw, err := os.ReadFile(filepath.Join(dir, logging.SafeLogName))
	if err != nil {
		t.Fatal(err)
	}
	out := string(raw)
	if !strings.Contains(out, `"event_type":"waf_monitor"`) || !strings.Contains(out, `"blocked":false`) {
		t.Fatalf("monitor event not logged properly: %s", out)
	}
	if strings.Contains(out, "secret123") {
		t.Fatalf("sensitive query leaked into safe log: %s", out)
	}
}

// disabled 等价于不启用
func TestWAFDisabledBuildsNothing(t *testing.T) {
	if err := BuildWAF(cfgWith([]string{"sql"}, &config.WAFConfig{Mode: "disabled"})); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()
	if current.Load() != nil {
		t.Error("disabled mode should not keep an engine")
	}
}

// xss 规则映射到 xss 检测器
func TestWAFBlocksXSS(t *testing.T) {
	if err := BuildWAF(cfgWith([]string{"xss"}, nil)); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()
	if Allowed(nil, testEvent("POST", "/comment", `{"name":"<script>alert(1)</script>"}`)) {
		t.Error("xss payload should be blocked")
	}
	if !Allowed(nil, testEvent("POST", "/comment", `{"name":"你好世界，欢迎访问 Fast-Https 2026"}`)) {
		t.Error("normal Chinese JSON should pass without false positive")
	}
}

// 多 location 策略严格隔离：仅配置 sqli 的 location 不会被 xss/lfi 评分污染。
func TestWAFPerLocationRuleIsolation(t *testing.T) {
	cfg := &config.Fast_Https{
		Servers: []config.Server{{
			Listen:     "80",
			ServerName: "a.local",
			Path: []config.Path{
				{PathName: "/public"},
				{PathName: "/login", AppFireWall: []string{"sqli"}},
				{PathName: "/comment", AppFireWall: []string{"xss"}},
			},
		}},
	}
	if err := BuildWAF(cfg); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()

	noWafLoc := &listener.ListenCfg{Path: "/public"}
	if !Allowed(noWafLoc, testEvent("POST", "/public", "user=admin&pswd=' OR '1'='1")) {
		t.Error("location without appfirewall must not be blocked")
	}

	sqlLoc := &listener.ListenCfg{Path: "/login", AppFireWall: []string{"sqli"}}
	if Allowed(sqlLoc, testEvent("POST", "/login", "user=admin&pswd=' OR '1'='1")) {
		t.Error("location with sqli rule must block sqli")
	}
	// /login 仅启用 sqli，发送纯 XSS 不应被 /comment 的 xss 策略误伤
	if !Allowed(sqlLoc, testEvent("POST", "/login", `{"html":"<script>alert(1)</script>"}`)) {
		t.Error("sqli-only location must not be blocked by sibling location's xss detector")
	}

	xssLoc := &listener.ListenCfg{Path: "/comment", AppFireWall: []string{"xss"}}
	if Allowed(xssLoc, testEvent("POST", "/comment", `{"html":"<script>alert(1)</script>"}`)) {
		t.Error("xss location must block xss")
	}
}

// 阈值、灵敏度与路径排除规则生效。
func TestWAFThresholdMultiplierAndExclusions(t *testing.T) {
	cfg := &config.Fast_Https{
		Waf: &config.WAFConfig{
			Mode:           "enforce",
			BlockThreshold: 50,
			LogThreshold:   25,
			Detectors:      []string{"sqli", "xss", "lfi"},
			Multipliers:    map[string]float64{"sqli": 1.5},
			Exclusions: []config.WAFExclusion{
				{Path: "/api/webhook", Detectors: []string{"sqli"}, Reason: "signed payload"},
			},
		},
	}
	if err := BuildWAF(cfg); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()

	// 排除路径跳过 sqli，但仍检测 xss
	if !Allowed(nil, testEvent("POST", "/api/webhook/github", "q=' OR '1'='1")) {
		t.Error("excluded path should skip sqli detector")
	}
	if Allowed(nil, testEvent("POST", "/api/webhook/github", `<script>alert(1)</script>`)) {
		t.Error("excluded path for sqli must still enforce xss")
	}
	// 非排除路径正常阻断 sqli
	if Allowed(nil, testEvent("POST", "/api/users", "q=' OR '1'='1")) {
		t.Error("non-excluded path must block sqli")
	}
}

// 非法配置在 reload 时保留旧引擎不中断防护。
func TestWAFInvalidReloadKeepsPreviousEngine(t *testing.T) {
	if err := BuildWAF(cfgWith([]string{"sqli"}, nil)); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()

	bad := &config.Fast_Https{
		Waf: &config.WAFConfig{Mode: "invalid-mode"},
	}
	if err := BuildWAF(bad); err == nil {
		t.Fatal("expected error for invalid mode")
	}
	if Allowed(nil, testEvent("POST", "/login", "user=admin&pswd=' OR '1'='1")) {
		t.Error("previous engine must remain active after failed reload")
	}
}

// HTTP/1.1 与 HTTP/2 同类请求判定一致。
func TestWAFH1AndH2Consistency(t *testing.T) {
	if err := BuildWAF(cfgWith([]string{"sqli", "xss", "lfi"}, nil)); err != nil {
		t.Fatal(err)
	}
	defer ShutdownWAF()

	h1Attack := testEvent("GET", "/search?q=' UNION SELECT 1,2,3--", "")
	h2Attack := testEvent("GET", "/search?q=' UNION SELECT 1,2,3--", "")
	h2Attack.RR.Req.H2 = true
	h2Attack.RR.Req.Protocol = "HTTP/2"

	if Allowed(nil, h1Attack) || Allowed(nil, h2Attack) {
		t.Error("both H1 and H2 sqli attacks must be blocked consistently")
	}

	h1Normal := testEvent("GET", "/search?q=golang+web+server", "")
	h2Normal := testEvent("GET", "/search?q=golang+web+server", "")
	h2Normal.RR.Req.H2 = true
	h2Normal.RR.Req.Protocol = "HTTP/2"

	if !Allowed(nil, h1Normal) || !Allowed(nil, h2Normal) {
		t.Error("both H1 and H2 normal requests must pass consistently")
	}
}

// 并发 reload 与高并发检测 + 多次幂等 Shutdown（-race 验无竞态）。
func TestWAFBuildRaceAndIdempotentShutdown(t *testing.T) {
	var wg sync.WaitGroup
	stop := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_ = BuildWAF(cfgWith([]string{"sqli", "xss"}, nil))
		}
		close(stop)
	}()

	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					Allowed(nil, testEvent("GET", "/index.html", ""))
				}
			}
		}()
	}
	wg.Wait()

	// 多次 ShutdownWAF 必须幂等不 panic
	ShutdownWAF()
	ShutdownWAF()
}

// 基准测试：WAF 关闭（零开销）vs 开启（正常请求）。
func BenchmarkWAFDisabled(b *testing.B) {
	_ = BuildWAF(cfgWith(nil, nil))
	defer ShutdownWAF()
	ev := testEvent("GET", "/api/items?page=1&limit=20", "")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Allowed(nil, ev)
	}
}

func BenchmarkWAFEnabledNormalRequest(b *testing.B) {
	_ = BuildWAF(cfgWith([]string{"sqli", "xss", "lfi", "cmdi", "xxe", "ssrf"}, nil))
	defer ShutdownWAF()
	ev := testEvent("GET", "/api/items?page=1&limit=20", "")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Allowed(nil, ev)
	}
}
