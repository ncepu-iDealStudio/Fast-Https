package appfirewall

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/modules/proxy"
	"fast-https/runtime/events"
	"fast-https/runtime/listener"

	"golang.org/x/net/http2"
)

// TestRemainingTenDetectorsRegression 针对除首批三类（sqli/xss/cmdi）外的其余 10 类检测器：
// nosqli、ssti、ldapi、lfi、xxe、ssrf、openredirect、smuggling、crlf、graphql，
// 逐一验证单检测器隔离命中、三模式（disabled/monitor/enforce）与 H1/H2 一致性及正常业务零误报。
func TestRemainingTenDetectorsRegression(t *testing.T) {
	type benignSpec struct {
		name        string
		method      string
		uri         string
		contentType string
		body        string
	}
	type detSpec struct {
		detector    string
		cwe         string
		fixtureName string
		method      string
		uri         string
		contentType string
		body        string
		extraHeader map[string]string
		benign      benignSpec
	}

	specs := []detSpec{
		{
			detector:    "nosqli",
			cwe:         "CWE-943",
			fixtureName: "mongo_ne_operator_json",
			method:      "POST",
			uri:         "/api/login",
			contentType: "application/json",
			body:        `{"username":"admin","password":{"$ne":""}}`,
			benign: benignSpec{
				name:        "normal_json_price_filter",
				method:      "POST",
				uri:         "/api/items",
				contentType: "application/json",
				body:        `{"category":"books","currency":"CNY","minPrice":20}`,
			},
		},
		{
			detector:    "ssti",
			cwe:         "CWE-1336",
			fixtureName: "jinja_template_expr",
			method:      "POST",
			uri:         "/api/render",
			contentType: "application/json",
			body:        `{"template":"{{7*7}} {{config.items()}}"}`,
			benign: benignSpec{
				name:        "normal_markdown_doc",
				method:      "POST",
				uri:         "/api/render",
				contentType: "text/plain; charset=utf-8",
				body:        "Project summary: version 9.0 released on 2026-12-31.",
			},
		},
		{
			detector:    "ldapi",
			cwe:         "CWE-90",
			fixtureName: "ldap_wildcard_filter",
			method:      "GET",
			uri:         "/api/directory?user=*)(uid=*))(|(uid=*",
			benign: benignSpec{
				name:   "normal_directory_lookup",
				method: "GET",
				uri:    "/api/directory?user=maxichen&dept=security",
			},
		},
		{
			detector:    "lfi",
			cwe:         "CWE-22",
			fixtureName: "dotdot_passwd_traversal",
			method:      "GET",
			uri:         "/api/download?file=../../../../etc/passwd",
			benign: benignSpec{
				name:   "normal_download_filename",
				method: "GET",
				uri:    "/api/download?file=manual-v9.pdf",
			},
		},
		{
			detector:    "xxe",
			cwe:         "CWE-611",
			fixtureName: "xml_external_entity_doctype",
			method:      "POST",
			uri:         "/api/xml",
			contentType: "application/xml",
			body:        `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>`,
			benign: benignSpec{
				name:        "normal_plain_xml",
				method:      "POST",
				uri:         "/api/xml",
				contentType: "application/xml",
				body:        `<?xml version="1.0"?><note><to>QA</to><body>Ready</body></note>`,
			},
		},
		{
			detector:    "ssrf",
			cwe:         "CWE-918",
			fixtureName: "cloud_metadata_url",
			method:      "GET",
			uri:         "/api/fetch?url=http://169.254.169.254/latest/meta-data/",
			benign: benignSpec{
				name:   "normal_public_doc_ref",
				method: "GET",
				uri:    "/api/fetch?topic=http-status-codes&lang=zh",
			},
		},
		{
			detector:    "openredirect",
			cwe:         "CWE-601",
			fixtureName: "external_next_redirect",
			method:      "GET",
			uri:         "/login?next=https://evil.example.invalid/phish",
			benign: benignSpec{
				name:   "normal_relative_next_path",
				method: "GET",
				uri:    "/login?next=/dashboard/overview",
			},
		},
		{
			detector:    "smuggling",
			cwe:         "CWE-444",
			fixtureName: "te_cl_conflict_header",
			method:      "POST",
			uri:         "/api/submit",
			contentType: "text/plain",
			body:        "0\r\n\r\n",
			extraHeader: map[string]string{
				"Transfer-Encoding": "chunked",
				"Content-Length":    "5",
			},
			benign: benignSpec{
				name:        "normal_post_submit",
				method:      "POST",
				uri:         "/api/submit",
				contentType: "application/json",
				body:        `{"status":"ok"}`,
			},
		},
		{
			detector:    "crlf",
			cwe:         "CWE-113",
			fixtureName: "encoded_crlf_set_cookie",
			method:      "GET",
			uri:         "/api/redirect?lang=en%0d%0aSet-Cookie:%20session=hijack",
			benign: benignSpec{
				name:   "normal_lang_query",
				method: "GET",
				uri:    "/api/redirect?lang=zh-CN",
			},
		},
		{
			detector:    "graphql",
			cwe:         "CWE-400",
			fixtureName: "deep_nested_introspection",
			method:      "POST",
			uri:         "/graphql",
			contentType: "application/json",
			body:        `{"query":"{ __schema { types { name fields { name type { name ofType { name ofType { name ofType { name } } } } } } } }"}`,
			benign: benignSpec{
				name:        "normal_graphql_item_query",
				method:      "POST",
				uri:         "/graphql",
				contentType: "application/json",
				body:        `{"query":"query { project(id: \"1\") { id name } }"}`,
			},
		},
	}

	for _, sp := range specs {
		sp := sp
		t.Run(sp.detector+"_"+sp.cwe, func(t *testing.T) {
			t.Cleanup(ShutdownWAF)
			ResetStatsForTest()

			rules := []string{sp.detector}
			loc := &listener.ListenCfg{AppFireWall: rules}

			// 1. 单检测器隔离检查：核实检测器注册生效，记录真实 score、blocked 与 findings 归属
			if err := BuildWAF(cfgWith(rules, &config.WAFConfig{
				Mode:           "enforce",
				BlockThreshold: 50,
				LogThreshold:   25,
			})); err != nil {
				t.Fatalf("BuildWAF(%s): %v", sp.detector, err)
			}
			st := current.Load()
			if st == nil {
				t.Fatalf("expected active state for %s", sp.detector)
			}
			eng := st.engineFor(loc)
			if eng == nil {
				t.Fatalf("expected isolated engine for %s", sp.detector)
			}

			ev := testEvent(sp.method, sp.uri, sp.body)
			if sp.contentType != "" {
				ev.RR.Req.Headers["Content-Type"] = sp.contentType
			}
			for k, v := range sp.extraHeader {
				ev.RR.Req.Headers[k] = v
			}
			res := eng.Check(toHTTPRequest(ev))
			dets := uniqueDetectors(res.Findings)
			if !containsString(dets, sp.detector) {
				t.Fatalf("isolated detector=%s fixture=%s did not attribute to %s (score=%d blocked=%v detectors=%v)",
					sp.detector, sp.fixtureName, sp.detector, res.TotalScore, res.Blocked, dets)
			}
			t.Logf("isolated category=%s cwe=%s fixture=%s score=%d blocked=%v action=%s detectors=%v",
				sp.detector, sp.cwe, sp.fixtureName, res.TotalScore, res.Blocked, res.Action, dets)

			// 2. 三模式 + H1/H2 裁决一致性 + 正常业务零误报
			for _, mode := range []string{"disabled", "monitor", "enforce"} {
				if err := BuildWAF(cfgWith(rules, &config.WAFConfig{
					Mode:           mode,
					BlockThreshold: 50,
					LogThreshold:   25,
				})); err != nil {
					t.Fatalf("BuildWAF(%s/%s): %v", sp.detector, mode, err)
				}
				for _, h2 := range []bool{false, true} {
					posEv := testEvent(sp.method, sp.uri, sp.body)
					posEv.RR.Req.H2 = h2
					if sp.contentType != "" {
						posEv.RR.Req.Headers["Content-Type"] = sp.contentType
					}
					for k, v := range sp.extraHeader {
						posEv.RR.Req.Headers[k] = v
					}
					gotPos := Allowed(loc, posEv)
					wantPos := true
					if mode == "enforce" && res.Blocked {
						wantPos = false
					}
					if gotPos != wantPos {
						t.Fatalf("category=%s mode=%s h2=%v allowed=%v want=%v (score=%d)",
							sp.detector, mode, h2, gotPos, wantPos, res.TotalScore)
					}
					if posEv.RR.Req.Body.String() != sp.body {
						t.Fatalf("category=%s WAF mutated positive request body", sp.detector)
					}

					// 正常业务对照必须零误报且正文 SHA-256 不变
					bEv := testEvent(sp.benign.method, sp.benign.uri, sp.benign.body)
					bEv.RR.Req.H2 = h2
					if sp.benign.contentType != "" {
						bEv.RR.Req.Headers["Content-Type"] = sp.benign.contentType
					}
					wantHash := sha256Hex([]byte(sp.benign.body))
					if !Allowed(loc, bEv) {
						t.Fatalf("FALSE POSITIVE: category=%s mode=%s h2=%v benign=%s blocked",
							sp.detector, mode, h2, sp.benign.name)
					}
					if sha256Hex(bEv.RR.Req.Body.Bytes()) != wantHash {
						t.Fatalf("category=%s benign=%s body mutated", sp.detector, sp.benign.name)
					}
				}
			}
		})
	}
}

// TestRemainingDetectorsServiceH1H2Regression 将其余检测器从组件级推进至真实服务级
// （TLS ALPN HTTP/1.1 与协商 HTTP/2.0 + 独立模拟后端 + safe.log + X-Request-ID 关联），
// 并明确区分协议层拦截（smuggling TE+CL 冲突由 HTTP/1.1 解析器返回 400）与 WAF 层拦截（403）。
func TestRemainingDetectorsServiceH1H2Regression(t *testing.T) {
	oldCfg := config.Current()
	t.Cleanup(func() { config.Store(oldCfg, nil) })
	config.Store(&config.Fast_Https{Security: &config.SecurityConfig{RequestIDHeader: true}}, nil)

	var (
		mu      sync.Mutex
		records = make(map[string][]backendRecord)
	)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cid := r.Header.Get("X-Case-ID")
		mu.Lock()
		records[cid] = append(records[cid], backendRecord{
			CaseID:     cid,
			Method:     r.Method,
			Path:       r.URL.RequestURI(),
			BodySHA256: sha256Hex(body),
			Proto:      r.Proto,
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK:" + cid))
	}))
	defer backend.Close()

	logDir := t.TempDir()
	if err := logging.Open(logDir); err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	t.Cleanup(logging.CloseLogFiles)

	proxy.Register()
	core.SetServices(core.Services{
		RejectWAF: func(cfg *listener.ListenCfg, ev *core.Event) bool {
			return !Allowed(cfg, ev)
		},
	})
	t.Cleanup(func() {
		core.SetServices(core.Services{})
		ShutdownWAF()
	})

	tlsCert := generateSelfSignedCert(t)
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer rawLn.Close()
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		NextProtos:   []string{"h2", "http/1.1"},
	})
	addr := rawLn.Addr().String()

	allNine := []string{"nosqli", "ssti", "ldapi", "lfi", "xxe", "ssrf", "openredirect", "crlf", "graphql"}
	lis := &listener.Listener{
		Port: fmt.Sprintf("%d", rawLn.Addr().(*net.TCPAddr).Port),
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {
				{
					ID:          1,
					Path:        "^/",
					PathRe:      regexp.MustCompile("^/"),
					Type:        config.PROXY_HTTP,
					ProxyAddr:   strings.TrimPrefix(backend.URL, "http://"),
					AppFireWall: allNine,
				},
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			conn, acceptErr := tlsLn.Accept()
			if acceptErr != nil {
				return
			}
			go events.H2HandleEvent(lis, conn, ctx)
		}
	}()

	h1Client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}},
			ForceAttemptHTTP2: false,
			DisableKeepAlives: true,
		},
	}
	h2Client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http2.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}},
		},
	}

	type svcCase struct {
		detector    string
		method      string
		uri         string
		contentType string
		body        string
		bMethod     string
		bURI        string
		bMIME       string
		bBody       string
	}
	cases := []svcCase{
		{"nosqli", "POST", "/api/login", "application/json", `{"username":"admin","password":{"$ne":""}}`, "POST", "/api/items", "application/json", `{"category":"books","minPrice":20}`},
		{"ssti", "POST", "/api/render", "application/json", `{"template":"{{7*7}} {{config.items()}}"}`, "POST", "/api/render", "text/plain; charset=utf-8", "Release note v10.0"},
		{"ldapi", "GET", "/api/directory?user=*)(uid=*))(|(uid=*", "", "", "GET", "/api/directory?user=maxichen&dept=sec", "", ""},
		{"lfi", "GET", "/api/download?file=../../../../etc/passwd", "", "", "GET", "/api/download?file=manual-v10.pdf", "", ""},
		{"xxe", "POST", "/api/xml", "application/xml", `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><root>&xxe;</root>`, "POST", "/api/xml", "application/xml", `<?xml version="1.0"?><note><body>ok</body></note>`},
		{"ssrf", "GET", "/api/fetch?url=http://169.254.169.254/latest/meta-data/", "", "", "GET", "/api/fetch?topic=http-codes", "", ""},
		{"openredirect", "GET", "/login?next=https://evil.example.invalid/phish", "", "", "GET", "/login?next=/dashboard", "", ""},
		{"crlf", "GET", "/api/redirect?lang=en%0d%0aSet-Cookie:%20session=hijack", "", "", "GET", "/api/redirect?lang=zh-CN", "", ""},
		{"graphql", "POST", "/graphql", "application/json", `{"query":"{ __schema { types { name fields { name type { name ofType { name ofType { name ofType { name } } } } } } } }"}`, "POST", "/graphql", "application/json", `{"query":"query { project(id: \"1\") { id name } }"}`},
	}

	type expectedLog struct {
		reqID    string
		detector string
		proto    string
		mode     string
	}
	var wantLogs []expectedLog

	for _, mode := range []string{"disabled", "monitor", "enforce"} {
		t.Run("mode_"+mode, func(t *testing.T) {
			ResetStatsForTest()
			if err := BuildWAF(cfgWith(allNine, &config.WAFConfig{
				Mode:           mode,
				BlockThreshold: 50,
				LogThreshold:   25,
			})); err != nil {
				t.Fatalf("BuildWAF(%s): %v", mode, err)
			}

			for _, proto := range []struct {
				label  string
				want   string
				logVal string
				client *http.Client
			}{
				{"H1", "HTTP/1.1", "HTTP/1.1", h1Client},
				{"H2", "HTTP/2.0", "HTTP/2", h2Client},
			} {
				for _, tc := range cases {
					// 正向防御回归样本
					cid := fmt.Sprintf("%s-%s-%s-POS", mode, proto.label, tc.detector)
					req, err := http.NewRequest(tc.method, "https://"+addr+tc.uri, strings.NewReader(tc.body))
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("X-Case-ID", cid)
					if tc.contentType != "" {
						req.Header.Set("Content-Type", tc.contentType)
					}
					resp, err := proto.client.Do(req)
					if err != nil {
						t.Fatalf("%s failed: %v", cid, err)
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()

					if resp.Proto != proto.want {
						t.Fatalf("%s proto=%s want=%s", cid, resp.Proto, proto.want)
					}
					rid := resp.Header.Get("X-Request-ID")
					if rid == "" {
						t.Fatalf("%s missing X-Request-ID", cid)
					}
					wantStatus := http.StatusOK
					wantHits := 1
					if mode == "enforce" {
						wantStatus = http.StatusForbidden
						wantHits = 0
					}
					if resp.StatusCode != wantStatus {
						t.Fatalf("%s status=%d want=%d", cid, resp.StatusCode, wantStatus)
					}
					mu.Lock()
					gotHits := len(records[cid])
					mu.Unlock()
					if gotHits != wantHits {
						t.Fatalf("%s backend_hits=%d want=%d", cid, gotHits, wantHits)
					}
					if mode != "disabled" {
						wantLogs = append(wantLogs, expectedLog{rid, tc.detector, proto.logVal, mode})
					}

					// 对应正常业务对照
					bcid := fmt.Sprintf("%s-%s-%s-BENIGN", mode, proto.label, tc.detector)
					breq, err := http.NewRequest(tc.bMethod, "https://"+addr+tc.bURI, strings.NewReader(tc.bBody))
					if err != nil {
						t.Fatal(err)
					}
					breq.Header.Set("X-Case-ID", bcid)
					if tc.bMIME != "" {
						breq.Header.Set("Content-Type", tc.bMIME)
					}
					bresp, err := proto.client.Do(breq)
					if err != nil {
						t.Fatalf("%s benign failed: %v", bcid, err)
					}
					_, _ = io.Copy(io.Discard, bresp.Body)
					_ = bresp.Body.Close()
					if bresp.StatusCode != http.StatusOK {
						t.Fatalf("FALSE POSITIVE %s status=%d want 200", bcid, bresp.StatusCode)
					}
					mu.Lock()
					brecs := append([]backendRecord(nil), records[bcid]...)
					mu.Unlock()
					if len(brecs) != 1 || brecs[0].BodySHA256 != sha256Hex([]byte(tc.bBody)) {
						t.Fatalf("%s benign backend delivery mismatch: %+v", bcid, brecs)
					}
				}
			}
		})
	}

	// 交叉校验 safe.log：每条 monitor/enforce 请求均按 X-Request-ID 精确匹配目标检测器与真实协议
	rawSafe, err := os.ReadFile(filepath.Join(logDir, "safe.log"))
	if err != nil {
		t.Fatalf("read safe.log: %v", err)
	}
	byID := make(map[string]safeLogEntry)
	for _, line := range strings.Split(strings.TrimSpace(string(rawSafe)), "\n") {
		if line == "" {
			continue
		}
		var e safeLogEntry
		if json.Unmarshal([]byte(line), &e) == nil && e.RequestID != "" {
			byID[e.RequestID] = e
		}
	}
	for _, w := range wantLogs {
		e, ok := byID[w.reqID]
		if !ok {
			t.Fatalf("safe.log missing request_id=%s (detector=%s mode=%s proto=%s)", w.reqID, w.detector, w.mode, w.proto)
		}
		if e.Proto != w.proto || !strings.Contains(","+e.Detectors+",", ","+w.detector+",") {
			t.Fatalf("safe.log mismatch for %s: got proto=%q detectors=%q, want proto=%q detector=%q",
				w.reqID, e.Proto, e.Detectors, w.proto, w.detector)
		}
	}
	t.Logf("service-level verified 9 detectors x 3 modes x H1/H2 (108 HTTP observations + %d safe.log correlated events)", len(wantLogs))

	// 第 10 类 smuggling（TE+CL 冲突）：经原始 TCP 报文验证自研 HTTP/1.1 解析层直接返回 400 拒绝且不穿透后端
	t.Run("smuggling_protocol_layer_400", func(t *testing.T) {
		h1Ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer h1Ln.Close()
		go func() {
			for {
				c, e := h1Ln.Accept()
				if e != nil {
					return
				}
				go events.HandleEvent(lis, c, ctx)
			}
		}()
		conn, err := net.DialTimeout("tcp", h1Ln.Addr().String(), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		rawReq := "POST /api/submit HTTP/1.1\r\nHost: 127.0.0.1\r\nX-Case-ID: SMUGGLING-RAW\r\nTransfer-Encoding: chunked\r\nContent-Length: 5\r\n\r\n0\r\n\r\n"
		if _, err := conn.Write([]byte(rawReq)); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 512)
		n, _ := conn.Read(buf)
		respHead := string(buf[:n])
		if !strings.Contains(respHead, "400") {
			t.Fatalf("expected HTTP/1.1 parser to reject TE+CL conflict with 400, got: %q", respHead)
		}
		mu.Lock()
		hits := len(records["SMUGGLING-RAW"])
		mu.Unlock()
		if hits != 0 {
			t.Fatalf("smuggling TE+CL request reached backend (%d hits)", hits)
		}
		t.Logf("verified smuggling TE+CL rejected at HTTP/1.1 parser boundary (400) before WAF/backend")
	})
}
