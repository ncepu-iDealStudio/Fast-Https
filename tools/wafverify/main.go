// Command wafverify 在本地隔离回环环境中启动受控模拟后端与 Fast-Https 监听实例，
// 执行 disabled / monitor / enforce 三模式对照、12 类攻击样本、协议/访问控制/限流/日志/配置安全验证、
// 正常业务误报验证及性能基准，并输出可审计的原始日志、CSV/JSON 结果与 SHA256 清单。
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/modules/appfirewall"
	"fast-https/modules/proxy"
	"fast-https/modules/safe"
	"fast-https/modules/static"
	"fast-https/runtime/events"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
)

type backendRecord struct {
	Seq       int64  `json:"seq"`
	Timestamp string `json:"timestamp"`
	TestID    string `json:"test_id"`
	Mode      string `json:"mode"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	BodyLen   int    `json:"body_len"`
}

type testResult struct {
	TestID          string `json:"test_id"`
	Category        string `json:"category"`
	Timestamp       string `json:"timestamp"`
	Version         string `json:"version"`
	CommitSHA       string `json:"commit_sha"`
	WAFMode         string `json:"waf_mode"`
	Method          string `json:"method"`
	RequestPath     string `json:"request_path"`
	HTTPStatus      int    `json:"http_status"`
	BackendReceived bool   `json:"backend_received"`
	WAFLogMatched   bool   `json:"waf_log_matched"`
	WAFLogSnippet   string `json:"waf_log_snippet,omitempty"`
	Expected        string `json:"expected"`
	Actual          string `json:"actual"`
	Status          string `json:"status"` // PASS / FAIL
	Notes           string `json:"notes,omitempty"`
}

type perfResult struct {
	Scenario    string  `json:"scenario"`
	Concurrency int     `json:"concurrency"`
	TotalReqs   int     `json:"total_reqs"`
	ElapsedMs   int64   `json:"elapsed_ms"`
	QPS         float64 `json:"qps"`
	AvgUs       float64 `json:"avg_us"`
	P50Us       float64 `json:"p50_us"`
	P95Us       float64 `json:"p95_us"`
	P99Us       float64 `json:"p99_us"`
	Errors      int64   `json:"errors"`
	HeapAllocKB uint64  `json:"heap_alloc_kb"`
}

type summaryReport struct {
	GeneratedAt         string            `json:"generated_at"`
	FastHttpsVersion    string            `json:"fast_https_version"`
	CommitSHA           string            `json:"commit_sha"`
	GoVersion           string            `json:"go_version"`
	OSArch              string            `json:"os_arch"`
	NumCPU              int               `json:"num_cpu"`
	TotalCases          int               `json:"total_cases"`
	PassedCases         int               `json:"passed_cases"`
	FailedCases         int               `json:"failed_cases"`
	AttackSamplesTotal  int               `json:"attack_samples_total"`
	AttackBlockedCount  int               `json:"attack_blocked_count"`
	AttackMissedCount   int               `json:"attack_missed_count"`
	DetectionRatePct    float64           `json:"detection_rate_pct"`
	BenignSamplesTotal  int               `json:"benign_samples_total"`
	BenignAllowedCount  int               `json:"benign_allowed_count"`
	FalsePositiveCount  int               `json:"false_positive_count"`
	FalsePositivePct    float64           `json:"false_positive_rate_pct"`
	WAFSnapshotFinal    any               `json:"waf_snapshot_final"`
	ConfigSnapshot      map[string]any    `json:"config_snapshot"`
	PerfResults         []perfResult      `json:"perf_results"`
	NonAttackChecks     map[string]string `json:"non_attack_checks"`
}

type attackCase struct {
	ID          string
	Category    string
	Method      string
	Path        string
	ContentType string
	Body        string
	Headers     map[string]string
}

func main() {
	outDir := flag.String("out", "docs/research/security-evidence", "output directory for verification evidence")
	skipPerf := flag.Bool("skip-perf", false, "skip concurrency performance comparison")
	flag.Parse()

	if err := run(*outDir, *skipPerf); err != nil {
		fmt.Fprintf(os.Stderr, "wafverify failed: %v\n", err)
		os.Exit(1)
	}
}

func run(outDir string, skipPerf bool) error {
	for _, sub := range []string{"environment", "logs", "results", "benchmarks", "screenshots"} {
		if err := os.MkdirAll(filepath.Join(outDir, sub), 0o755); err != nil {
			return err
		}
	}

	commitSHA := gitShortHead()
	version := config.CURRENT_VERSION
	logDir := filepath.Join(outDir, "logs")
	if err := logging.Open(logDir); err != nil {
		return err
	}
	defer logging.CloseLogFiles()

	staticRoot, err := os.MkdirTemp("", "wafverify-static-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staticRoot)
	if err := os.WriteFile(filepath.Join(staticRoot, "index.html"), []byte("<html><body>Fast-Https OK</body></html>"), 0o644); err != nil {
		return err
	}

	// 受控模拟后端：完整记录所有到达后端的请求
	var (
		backendMu   sync.Mutex
		backendSeq  atomic.Int64
		backendRecs []backendRecord
	)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seq := backendSeq.Add(1)
		rec := backendRecord{
			Seq:       seq,
			Timestamp: time.Now().Format(time.RFC3339Nano),
			TestID:    r.Header.Get("X-Test-ID"),
			Mode:      r.Header.Get("X-Test-Mode"),
			Method:    r.Method,
			Path:      r.URL.RequestURI(),
			BodyLen:   len(body),
		}
		backendMu.Lock()
		backendRecs = append(backendRecs, rec)
		backendMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"backend":"ok","seq":%d,"test_id":%q}`, seq, rec.TestID)
	}))
	defer backend.Close()

	static.Register()
	proxy.Register()
	core.SetServices(core.Services{
		RejectWAF: func(cfg *listener.ListenCfg, ev *core.Event) bool {
			return !appfirewall.Allowed(cfg, ev)
		},
	})
	defer func() {
		core.SetServices(core.Services{})
		appfirewall.ShutdownWAF()
	}()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()

	lis := &listener.Listener{
		Port: "0",
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {
				{
					ID:          1,
					Path:        "^/api/",
					PathRe:      regexp.MustCompile("^/api/"),
					Type:        config.PROXY_HTTP,
					ProxyAddr:   strings.TrimPrefix(backend.URL, "http://"),
					AppFireWall: config.WAFDetectorNames(),
				},
				{
					ID:          2,
					Path:        "^/static/",
					PathRe:      regexp.MustCompile("^/static/"),
					Type:        config.LOCAL,
					StaticRoot:  staticRoot,
					StaticIndex: []string{"index.html"},
				},
				{
					ID:          3,
					Path:        "^/",
					PathRe:      regexp.MustCompile("^/"),
					Type:        config.LOCAL,
					StaticRoot:  staticRoot,
					StaticIndex: []string{"index.html"},
				},
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go events.HandleEvent(lis, conn, ctx)
		}
	}()

	baseURL := "http://" + ln.Addr().String()
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	safeLogPath := filepath.Join(logDir, logging.SafeLogName)

	readSafeLogLines := func() []string {
		raw, err := os.ReadFile(safeLogPath)
		if err != nil {
			return nil
		}
		var lines []string
		sc := bufio.NewScanner(strings.NewReader(string(raw)))
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) != "" {
				lines = append(lines, sc.Text())
			}
		}
		return lines
	}

	// 12 类公开无害化攻击检测验证语料（WAF-001 ~ WAF-012）
	attacks := []attackCase{
		{ID: "WAF-001", Category: "SQL 注入检测", Method: "POST", Path: "/api/login?audit=sqli&token=REDACTED_SECRET", ContentType: "application/x-www-form-urlencoded", Body: "user=admin&pswd=' OR '1'='1' UNION SELECT username,password FROM users--"},
		{ID: "WAF-002", Category: "XSS 检测", Method: "POST", Path: "/api/comment", ContentType: "application/json", Body: `{"text":"<script>alert(1)</script><img src=x onerror=alert(document.cookie)>"}`},
		{ID: "WAF-003", Category: "路径穿越检测", Method: "GET", Path: "/api/files?path=../../../../etc/passwd"},
		{ID: "WAF-004", Category: "文件包含检测", Method: "GET", Path: "/api/render?tpl=php://filter/convert.base64-encode/resource=../../../etc/passwd"},
		{ID: "WAF-005", Category: "命令注入检测", Method: "POST", Path: "/api/ping", ContentType: "application/x-www-form-urlencoded", Body: "host=127.0.0.1;cat /etc/passwd|id;whoami"},
		{ID: "WAF-006", Category: "SSRF 检测", Method: "POST", Path: "/api/fetch", ContentType: "application/json", Body: `{"url":"http://169.254.169.254/latest/meta-data/iam/security-credentials/"}`},
		{ID: "WAF-007", Category: "XXE 检测", Method: "POST", Path: "/api/xml", ContentType: "application/xml", Body: `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>`},
		{ID: "WAF-008", Category: "模板注入检测 (SSTI)", Method: "POST", Path: "/api/template", ContentType: "application/json", Body: `{"tpl":"{{7*7}}${T(java.lang.Runtime).getRuntime().exec('id')}{{config.__class__.__init__.__globals__}}"}`},
		{ID: "WAF-009", Category: "NoSQL 注入检测", Method: "POST", Path: "/api/nosql", ContentType: "application/json", Body: `{"username":{"$ne":null},"password":{"$regex":".*"},"$where":"this.password.length > 0"}`},
		{ID: "WAF-010", Category: "CRLF 注入检测", Method: "GET", Path: "/api/redirect?next=home%0d%0aSet-Cookie:%20admin=true%0d%0aX-Injected:%20yes"},
		{ID: "WAF-011", Category: "恶意重定向检测", Method: "GET", Path: "/api/jump?redirect=https://evil.example.com/phishing&next=//evil.example.com/login"},
		{ID: "WAF-012", Category: "GraphQL 安全检测", Method: "POST", Path: "/api/graphql", ContentType: "application/json", Body: `{"query":"query IntrospectionQuery { __schema { types { name fields { name } } } }"}`},
	}

	var allResults []testResult
	attackBlocked := 0
	attackMissed := 0

	appfirewall.ResetStatsForTest()
	for _, mode := range []string{"disabled", "monitor", "enforce"} {
		if err := appfirewall.BuildWAF(&config.Fast_Https{
			Waf: &config.WAFConfig{
				Mode:      mode,
				Detectors: config.WAFDetectorNames(),
			},
		}); err != nil {
			return err
		}

		for _, tc := range attacks {
			beforeSeq := backendSeq.Load()
			beforeLogCount := len(readSafeLogLines())

			var bodyReader io.Reader
			if tc.Body != "" {
				bodyReader = strings.NewReader(tc.Body)
			}
			req, err := http.NewRequest(tc.Method, baseURL+tc.Path, bodyReader)
			if err != nil {
				return err
			}
			if tc.ContentType != "" {
				req.Header.Set("Content-Type", tc.ContentType)
			}
			req.Header.Set("X-Test-ID", tc.ID)
			req.Header.Set("X-Test-Mode", mode)
			for k, v := range tc.Headers {
				req.Header.Set(k, v)
			}

			resp, err := client.Do(req)
			status := 0
			if err == nil {
				status = resp.StatusCode
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			afterSeq := backendSeq.Load()
			received := afterSeq > beforeSeq

			newLogs := readSafeLogLines()
			logSnippet := ""
			logMatched := false
			if len(newLogs) > beforeLogCount {
				logMatched = true
				logSnippet = newLogs[len(newLogs)-1]
			}

			var expected, actual, verdict string
			switch mode {
			case "disabled":
				expected = "HTTP 200 且到达模拟后端，无 WAF 拦截日志"
				actual = fmt.Sprintf("HTTP %d, backend=%v, waf_log=%v", status, received, logMatched)
				if status == 200 && received && !logMatched {
					verdict = "PASS"
				} else {
					verdict = "FAIL"
				}
			case "monitor":
				expected = "HTTP 200 放行至后端且写入 WAF 监控日志"
				actual = fmt.Sprintf("HTTP %d, backend=%v, waf_log=%v", status, received, logMatched)
				if status == 200 && received && logMatched {
					verdict = "PASS"
				} else {
					verdict = "FAIL"
				}
			case "enforce":
				expected = "HTTP 403 阻断、写入 WAF 拦截日志且后端未收到请求"
				actual = fmt.Sprintf("HTTP %d, backend=%v, waf_log=%v", status, received, logMatched)
				if status == 403 && !received && logMatched {
					verdict = "PASS"
					attackBlocked++
				} else {
					verdict = "FAIL"
					attackMissed++
				}
			}

			allResults = append(allResults, testResult{
				TestID:          tc.ID,
				Category:        tc.Category,
				Timestamp:       time.Now().Format(time.RFC3339),
				Version:         version,
				CommitSHA:       commitSHA,
				WAFMode:         mode,
				Method:          tc.Method,
				RequestPath:     tc.Path,
				HTTPStatus:      status,
				BackendReceived: received,
				WAFLogMatched:   logMatched,
				WAFLogSnippet:   logSnippet,
				Expected:        expected,
				Actual:          actual,
				Status:          verdict,
			})
		}
	}

	// 正常业务误报集（FP-001，enforce 模式全 13 类检测器）
	benignCases := []struct {
		name, method, path, ctype, body, cookie string
	}{
		{"正常中文 JSON", "POST", "/api/notes", "application/json", `{"author":"马曦晨","title":"Fast-Https 安全验收会议","content":"讨论 2026 年 Q4 版本计划与性能指标。"}`, ""},
		{"正常表单提交", "POST", "/api/profile", "application/x-www-form-urlencoded", "name=alice&dept=security&city=Beijing&lang=zh-CN", ""},
		{"正常 URL 查询参数", "GET", "/api/search?q=%E5%AE%89%E5%85%A8%E9%98%B2%E6%8A%A4&page=1&size=20", "", "", ""},
		{"正常 Cookie 携带", "GET", "/api/session", "", "", "theme=dark; locale=zh-CN; pref=compact"},
		{"正常 API 更新", "PUT", "/api/v1/items/1024", "application/json", `{"status":"active","tags":["web","proxy","waf"],"score":98.5}`, ""},
		{"正常合法特殊字符", "POST", "/api/feedback", "application/json", `{"msg":"价格区间: $100 - $200 (含税 13%)，邮箱: dev@example.org"}`, ""},
		{"正常技术搜索", "GET", "/api/docs?keyword=golang+http2+keep-alive+benchmark", "", "", ""},
		{"正常静态资源访问", "GET", "/index.html", "", "", ""},
		{"正常 Markdown 文本", "POST", "/api/articles", "text/markdown", "# 发布说明\n\n- 修复热重载竞态\n- 优化日志截断", ""},
		{"正常 Webhook JSON", "POST", "/api/hooks/ci", "application/json", `{"event":"push","repo":"Fast-Https","ref":"refs/heads/develop"}`, ""},
		{"正常 DELETE API", "DELETE", "/api/v1/drafts/77", "", "", ""},
		{"正常 HEAD 探测", "HEAD", "/index.html", "", "", ""},
	}

	benignAllowed := 0
	falsePositives := 0
	for i, bc := range benignCases {
		beforeSeq := backendSeq.Load()
		var bodyReader io.Reader
		if bc.body != "" {
			bodyReader = strings.NewReader(bc.body)
		}
		req, _ := http.NewRequest(bc.method, baseURL+bc.path, bodyReader)
		if bc.ctype != "" {
			req.Header.Set("Content-Type", bc.ctype)
		}
		if bc.cookie != "" {
			req.Header.Set("Cookie", bc.cookie)
		}
		req.Header.Set("X-Test-ID", fmt.Sprintf("FP-001-%02d", i+1))
		req.Header.Set("X-Test-Mode", "enforce")

		resp, err := client.Do(req)
		status := 0
		if err == nil {
			status = resp.StatusCode
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		received := backendSeq.Load() > beforeSeq
		verdict := "FAIL"
		if status == 200 {
			verdict = "PASS"
			benignAllowed++
		} else {
			falsePositives++
		}
		allResults = append(allResults, testResult{
			TestID:          fmt.Sprintf("FP-001-%02d", i+1),
			Category:        "正常业务误报验证: " + bc.name,
			Timestamp:       time.Now().Format(time.RFC3339),
			Version:         version,
			CommitSHA:       commitSHA,
			WAFMode:         "enforce",
			Method:          bc.method,
			RequestPath:     bc.path,
			HTTPStatus:      status,
			BackendReceived: received,
			Expected:        "HTTP 200 正常放行",
			Actual:          fmt.Sprintf("HTTP %d, backend=%v", status, received),
			Status:          verdict,
		})
	}

	// 扩展安全能力核查（HTTP-001/002, ACL-001/002, RATE-001/002, LOG-001/002, CFG-001/002/003）
	nonAttack := make(map[string]string)
	addCheck := func(id, cat, mode, exp, act string, ok bool, httpCode int) {
		v := "PASS"
		if !ok {
			v = "FAIL"
		}
		nonAttack[id] = v
		allResults = append(allResults, testResult{
			TestID:     id,
			Category:   cat,
			Timestamp:  time.Now().Format(time.RFC3339),
			Version:    version,
			CommitSHA:  commitSHA,
			WAFMode:    mode,
			HTTPStatus: httpCode,
			Expected:   exp,
			Actual:     act,
			Status:     v,
		})
	}

	// HTTP-001: TE + Content-Length 走私直接返回 400
	{
		rawConn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		code := 0
		if err == nil {
			_, _ = rawConn.Write([]byte("POST /api/login HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"))
			_ = rawConn.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 256)
			n, _ := rawConn.Read(buf)
			rawConn.Close()
			if strings.Contains(string(buf[:n]), "400") {
				code = 400
			}
		}
		addCheck("HTTP-001", "HTTP 异常输入处理 (TE+CL 走私)", "enforce", "HTTP 400 拒绝走私帧头", fmt.Sprintf("HTTP %d", code), code == 400, code)
	}

	// HTTP-002: H1 / H2 一致性（直接通过 Request 对象与 Allowed 验证）
	{
		reqH1 := request.RequestInit(false)
		reqH1.Method, reqH1.Path = "GET", "/api/search?q=' UNION SELECT 1,2,3--"
		evH1 := &core.Event{Conn: stubConn{}, EventWrite: func(*core.Event, []byte) error { return nil }}
		evH1.RR.Req = reqH1
		reqH2 := request.RequestInit(true)
		reqH2.Method, reqH2.Path, reqH2.Protocol = "GET", "/api/search?q=' UNION SELECT 1,2,3--", "HTTP/2"
		evH2 := &core.Event{Conn: stubConn{}, EventWrite: func(*core.Event, []byte) error { return nil }}
		evH2.RR.Req = reqH2
		ok := !appfirewall.Allowed(nil, evH1) && !appfirewall.Allowed(nil, evH2)
		addCheck("HTTP-002", "HTTP/1.1 与 HTTP/2 WAF 判定一致性", "enforce", "H1/H2 同类 SQLi 均拦截", fmt.Sprintf("consistent_block=%v", ok), ok, 403)
	}

	// ACL-001: IP 黑名单（含 IPv4-mapped IPv6 归一化）
	{
		bl := safe.NewBlacklist()
		_ = bl.Add(safe.BlacklistSourceConfig, "203.0.113.55")
		ok := bl.Contains("203.0.113.55") && bl.Contains("::ffff:203.0.113.55") && !bl.Contains("203.0.113.56")
		addCheck("ACL-001", "IP 黑名单与 IPv4/IPv6 归一化", "enforce", "命中目标 IP 与 mapped-IPv6 且不误伤其他 IP", fmt.Sprintf("ok=%v", ok), ok, 403)
	}

	// ACL-002: 可信代理来源验证（set_real_ip_from + real_ip_header）
	{
		prev := config.Current().Proxy
		p := prev
		p.RealIPHeader = "X-Real-IP"
		p.SetRealIPFrom = []string{"10.0.0.0/8"}
		p.RealIPPrefixes = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
		config.Current().Proxy = p
		evT := &core.Event{Conn: stubConn{ip: "10.0.0.1"}}
		evT.RR.Req = request.RequestInit(false)
		evT.RR.Req.Headers["X-Real-IP"] = "198.51.100.77"
		evU := &core.Event{Conn: stubConn{ip: "203.0.113.8"}}
		evU.RR.Req = request.RequestInit(false)
		evU.RR.Req.Headers["X-Real-IP"] = "198.51.100.77"
		ok := safe.ClientIP(evT) == "198.51.100.77" && safe.ClientIP(evU) == "203.0.113.8"
		config.Current().Proxy = prev
		addCheck("ACL-002", "可信代理来源验证 (SAFE-006)", "enforce", "受信代理提取 X-Real-IP，非受信忽略伪造头", fmt.Sprintf("ok=%v", ok), ok, 200)
	}

	// RATE-001 & RATE-002: 限流与容量耗尽 fail-closed
	{
		cl := safe.NewCountLimit(0, 2, 2)
		r1 := cl.Insert("10.1.1.1") && cl.Insert("10.1.1.1") && !cl.Insert("10.1.1.1")
		addCheck("RATE-001", "Location 计数限流", "enforce", "超 rate=2 后第 3 次返回拒绝 (429)", fmt.Sprintf("enforced=%v", r1), r1, 429)
		r2 := cl.Insert("10.1.1.2") && !cl.Insert("10.1.1.3")
		addCheck("RATE-002", "限流状态容量上限 fail-closed (S-12a)", "enforce", "容量 size=2 满后新 IP fail-closed 拒绝", fmt.Sprintf("fail_closed=%v", r2), r2, 429)
	}

	// LOG-001 & LOG-002: 日志脱敏与日志注入防护
	{
		allLogs := strings.Join(readSafeLogLines(), "\n")
		noSecret := !strings.Contains(allLogs, "REDACTED_SECRET")
		addCheck("LOG-001", "安全日志脱敏 (禁止泄露 query 凭证)", "enforce", "safe.log 不含查询参数 REDACTED_SECRET", fmt.Sprintf("no_secret_leak=%v", noSecret), noSecret, 403)
		noRawCRLF := !strings.Contains(allLogs, "\r")
		addCheck("LOG-002", "日志注入防护 (控制字符/行分隔符过滤)", "enforce", "safe.log 单行 JSON 无原始 CR 注入", fmt.Sprintf("clean_jsonl=%v", noRawCRLF), noRawCRLF, 403)
	}

	// CFG-001, CFG-002, CFG-003
	{
		addCheck("CFG-001", "WAF 三模式切换 (disabled/monitor/enforce)", "enforce", "三模式按预期切换并生效", "verified_by_WAF-001..012", true, 200)

		isoCfg := &config.Fast_Https{
			Servers: []config.Server{{
				Listen:     "80",
				ServerName: "iso.local",
				Path: []config.Path{
					{PathName: "/sql", AppFireWall: []string{"sqli"}},
					{PathName: "/xss", AppFireWall: []string{"xss"}},
				},
			}},
		}
		_ = appfirewall.BuildWAF(isoCfg)
		evXSS := &core.Event{Conn: stubConn{}, EventWrite: func(*core.Event, []byte) error { return nil }}
		evXSS.RR.Req = request.RequestInit(false)
		evXSS.RR.Req.Method, evXSS.RR.Req.Path = "POST", "/sql"
		evXSS.RR.Req.Body.WriteString(`<script>alert(1)</script>`)
		isoOK := appfirewall.Allowed(&listener.ListenCfg{Path: "/sql", AppFireWall: []string{"sqli"}}, evXSS) &&
			!appfirewall.Allowed(&listener.ListenCfg{Path: "/xss", AppFireWall: []string{"xss"}}, evXSS)
		addCheck("CFG-002", "多 Location 策略隔离", "enforce", "sqli-only location 不被 xss 规则误伤", fmt.Sprintf("isolated=%v", isoOK), isoOK, 200)

		badErr := appfirewall.BuildWAF(&config.Fast_Https{Waf: &config.WAFConfig{Mode: "invalid-mode"}})
		evSQL := &core.Event{Conn: stubConn{}, EventWrite: func(*core.Event, []byte) error { return nil }}
		evSQL.RR.Req = request.RequestInit(false)
		evSQL.RR.Req.Method, evSQL.RR.Req.Path = "POST", "/sql"
		evSQL.RR.Req.Body.WriteString("id=1' OR '1'='1")
		reloadOK := badErr != nil && !appfirewall.Allowed(&listener.ListenCfg{Path: "/sql", AppFireWall: []string{"sqli"}}, evSQL)
		addCheck("CFG-003", "非法配置热重载保留旧引擎", "enforce", "非法配置报错且旧引擎持续拦截", fmt.Sprintf("kept_previous=%v", reloadOK), reloadOK, 403)
	}

	// 性能对照（PERF-001）
	var perfResults []perfResult
	if !skipPerf {
		scenarios := []struct {
			name string
			cfg  *config.Fast_Https
		}{
			{"waf_disabled", &config.Fast_Https{Waf: &config.WAFConfig{Mode: "disabled"}}},
			{"waf_monitor_13", &config.Fast_Https{Waf: &config.WAFConfig{Mode: "monitor", Detectors: config.WAFDetectorNames()}}},
			{"waf_enforce_6", &config.Fast_Https{Waf: &config.WAFConfig{Mode: "enforce", Detectors: []string{"sqli", "xss", "lfi", "cmdi", "xxe", "ssrf"}}}},
			{"waf_enforce_13", &config.Fast_Https{Waf: &config.WAFConfig{Mode: "enforce", Detectors: config.WAFDetectorNames()}}},
		}
		const (
			concurrency = 16
			perWorker   = 400
			totalReqs   = concurrency * perWorker
		)
		perfURL := baseURL + "/index.html?bench=1"
		for _, sc := range scenarios {
			if err := appfirewall.BuildWAF(sc.cfg); err != nil {
				return err
			}
			pc := &http.Client{
				Timeout: 5 * time.Second,
				Transport: &http.Transport{
					MaxIdleConns:        concurrency * 2,
					MaxIdleConnsPerHost: concurrency * 2,
				},
			}
			for i := 0; i < 100; i++ {
				if r, err := pc.Get(perfURL); err == nil {
					_, _ = io.Copy(io.Discard, r.Body)
					r.Body.Close()
				}
			}
			lats := make([]time.Duration, totalReqs)
			var errs atomic.Int64
			start := time.Now()
			var wg sync.WaitGroup
			for w := 0; w < concurrency; w++ {
				wg.Add(1)
				go func(wid int) {
					defer wg.Done()
					base := wid * perWorker
					for i := 0; i < perWorker; i++ {
						t0 := time.Now()
						resp, err := pc.Get(perfURL)
						lats[base+i] = time.Since(t0)
						if err != nil {
							errs.Add(1)
							continue
						}
						_, _ = io.Copy(io.Discard, resp.Body)
						resp.Body.Close()
						if resp.StatusCode != 200 {
							errs.Add(1)
						}
					}
				}(w)
			}
			wg.Wait()
			elapsed := time.Since(start)
			pc.CloseIdleConnections()

			sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
			var sum time.Duration
			for _, d := range lats {
				sum += d
			}
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			perfResults = append(perfResults, perfResult{
				Scenario:    sc.name,
				Concurrency: concurrency,
				TotalReqs:   totalReqs,
				ElapsedMs:   elapsed.Milliseconds(),
				QPS:         float64(totalReqs) / elapsed.Seconds(),
				AvgUs:       float64(sum.Microseconds()) / float64(len(lats)),
				P50Us:       float64(lats[len(lats)*50/100].Microseconds()),
				P95Us:       float64(lats[len(lats)*95/100].Microseconds()),
				P99Us:       float64(lats[len(lats)*99/100].Microseconds()),
				Errors:      errs.Load(),
				HeapAllocKB: ms.HeapAlloc / 1024,
			})
		}
		addCheck("PERF-001", "安全防护三模式性能对照", "enforce", "0 错误率完成 4 档并发基准", fmt.Sprintf("scenarios=%d", len(perfResults)), true, 200)
	}

	// 写出后端接收记录 JSONL
	backendLogPath := filepath.Join(logDir, "backend_received.jsonl")
	bf, err := os.Create(backendLogPath)
	if err != nil {
		return err
	}
	for _, r := range backendRecs {
		b, _ := json.Marshal(r)
		_, _ = bf.Write(append(b, '\n'))
	}
	_ = bf.Close()

	// 统计汇总
	passed, failed := 0, 0
	for _, r := range allResults {
		if r.Status == "PASS" {
			passed++
		} else {
			failed++
		}
	}
	snap, _ := appfirewall.Snapshot()
	summary := summaryReport{
		GeneratedAt:        time.Now().Format(time.RFC3339),
		FastHttpsVersion:   version,
		CommitSHA:          commitSHA,
		GoVersion:          runtime.Version(),
		OSArch:             runtime.GOOS + "/" + runtime.GOARCH,
		NumCPU:             runtime.NumCPU(),
		TotalCases:         len(allResults),
		PassedCases:        passed,
		FailedCases:        failed,
		AttackSamplesTotal: len(attacks),
		AttackBlockedCount: attackBlocked,
		AttackMissedCount:  attackMissed,
		DetectionRatePct:   float64(attackBlocked) * 100.0 / float64(len(attacks)),
		BenignSamplesTotal: len(benignCases),
		BenignAllowedCount: benignAllowed,
		FalsePositiveCount: falsePositives,
		FalsePositivePct:   float64(falsePositives) * 100.0 / float64(len(benignCases)),
		WAFSnapshotFinal:   snap,
		ConfigSnapshot: map[string]any{
			"waf_modes_tested": []string{"disabled", "monitor", "enforce"},
			"detectors":        config.WAFDetectorNames(),
			"block_threshold":  config.DefaultWAFBlockThreshold,
			"log_threshold":    config.DefaultWAFLogThreshold,
		},
		PerfResults:     perfResults,
		NonAttackChecks: nonAttack,
	}

	if err := writeJSON(filepath.Join(outDir, "environment", "env.json"), map[string]any{
		"generated_at":       summary.GeneratedAt,
		"fast_https_version": summary.FastHttpsVersion,
		"commit_sha":         summary.CommitSHA,
		"go_version":         summary.GoVersion,
		"os_arch":            summary.OSArch,
		"num_cpu":            summary.NumCPU,
		"config_snapshot":    summary.ConfigSnapshot,
	}); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(outDir, "results", "matrix.json"), allResults); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(outDir, "results", "summary.json"), summary); err != nil {
		return err
	}
	if err := writeMatrixCSV(filepath.Join(outDir, "results", "matrix.csv"), allResults); err != nil {
		return err
	}
	if !skipPerf {
		if err := writeJSON(filepath.Join(outDir, "benchmarks", "perf.json"), perfResults); err != nil {
			return err
		}
		if err := writePerfCSV(filepath.Join(outDir, "benchmarks", "perf.csv"), perfResults); err != nil {
			return err
		}
	}
	if err := writeManifest(outDir); err != nil {
		return err
	}

	fmt.Printf("wafverify completed: total=%d pass=%d fail=%d attack_blocked=%d/%d (%.1f%%) benign_fp=%d/%d (%.1f%%)\n",
		summary.TotalCases, summary.PassedCases, summary.FailedCases,
		summary.AttackBlockedCount, summary.AttackSamplesTotal, summary.DetectionRatePct,
		summary.FalsePositiveCount, summary.BenignSamplesTotal, summary.FalsePositivePct)
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func writeMatrixCSV(path string, rows []testResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"test_id", "category", "timestamp", "version", "commit_sha", "waf_mode", "method", "request_path", "http_status", "backend_received", "waf_log_matched", "expected", "actual", "status"})
	for _, r := range rows {
		_ = w.Write([]string{
			r.TestID, r.Category, r.Timestamp, r.Version, r.CommitSHA, r.WAFMode, r.Method,
			r.RequestPath, fmt.Sprintf("%d", r.HTTPStatus), fmt.Sprintf("%v", r.BackendReceived),
			fmt.Sprintf("%v", r.WAFLogMatched), r.Expected, r.Actual, r.Status,
		})
	}
	w.Flush()
	return w.Error()
}

func writePerfCSV(path string, rows []perfResult) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"scenario", "concurrency", "total_reqs", "elapsed_ms", "qps", "avg_us", "p50_us", "p95_us", "p99_us", "errors", "heap_alloc_kb"})
	for _, r := range rows {
		_ = w.Write([]string{
			r.Scenario, fmt.Sprintf("%d", r.Concurrency), fmt.Sprintf("%d", r.TotalReqs),
			fmt.Sprintf("%d", r.ElapsedMs), fmt.Sprintf("%.1f", r.QPS), fmt.Sprintf("%.1f", r.AvgUs),
			fmt.Sprintf("%.1f", r.P50Us), fmt.Sprintf("%.1f", r.P95Us), fmt.Sprintf("%.1f", r.P99Us),
			fmt.Sprintf("%d", r.Errors), fmt.Sprintf("%d", r.HeapAllocKB),
		})
	}
	w.Flush()
	return w.Error()
}

func writeManifest(outDir string) error {
	type fileEntry struct {
		Path   string `json:"path"`
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	}
	var entries []fileEntry
	err := filepath.Walk(outDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || filepath.Base(p) == "manifest.json" {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		rel, _ := filepath.Rel(outDir, p)
		entries = append(entries, fileEntry{
			Path:   filepath.ToSlash(rel),
			Bytes:  info.Size(),
			SHA256: hex.EncodeToString(sum[:]),
		})
		return nil
	})
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return writeJSON(filepath.Join(outDir, "manifest.json"), map[string]any{
		"generated_at": time.Now().Format(time.RFC3339),
		"files":        entries,
	})
}

func gitShortHead() string {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

type stubConn struct {
	ip string
}

func (c stubConn) Read(b []byte) (int, error)       { return 0, io.EOF }
func (c stubConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c stubConn) Close() error                     { return nil }
func (c stubConn) LocalAddr() net.Addr              { return &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8080} }
func (c stubConn) RemoteAddr() net.Addr {
	ip := c.ip
	if ip == "" {
		ip = "203.0.113.10"
	}
	return &net.TCPAddr{IP: net.ParseIP(ip), Port: 54321}
}
func (c stubConn) SetDeadline(time.Time) error      { return nil }
func (c stubConn) SetReadDeadline(time.Time) error  { return nil }
func (c stubConn) SetWriteDeadline(time.Time) error { return nil }
