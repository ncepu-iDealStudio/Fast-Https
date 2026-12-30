package appfirewall

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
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

// TestCoreDetectorsComponentRegression verifies component-level detector attribution,
// mode contracts, document recheck differentiation, and benign business controls
// for the three priority categories: sqli (CWE-89), xss (CWE-79), and cmdi (CWE-78).
func TestCoreDetectorsComponentRegression(t *testing.T) {
	type benignCase struct {
		name          string
		method        string
		uri           string
		contentType   string
		body          string
		expectRecheck bool
	}
	type categorySpec struct {
		detector    string
		cwe         string
		fixtureName string
		method      string
		uri         string
		contentType string
		body        string
		benign      []benignCase
	}

	const jsonTechDoc = `<script type="application/json">{"course":"waf","year":2026}</script>`

	specs := []categorySpec{
		{
			detector:    "sqli",
			cwe:         "CWE-89",
			fixtureName: "boolean_tautology_query",
			method:      "GET",
			uri:         "/api/users?id=1%20OR%201%3D1--",
			benign: []benignCase{
				{
					name:        "quoted_surname_obrien",
					method:      "POST",
					uri:         "/api/contacts",
					contentType: "application/json",
					body:        `{"name":"O'Brien","department":"Operations"}`,
				},
				{
					name:        "quoted_surname_dangelo",
					method:      "POST",
					uri:         "/api/contacts",
					contentType: "application/x-www-form-urlencoded",
					body:        "name=D%27Angelo&note=Quarterly+review",
				},
				{
					name:        "sql_teaching_note",
					method:      "POST",
					uri:         "/api/docs",
					contentType: "text/plain; charset=utf-8",
					body:        "Database lesson: use parameterized placeholders instead of concatenating user input.",
				},
			},
		},
		{
			detector:    "xss",
			cwe:         "CWE-79",
			fixtureName: "html_script_block",
			method:      "POST",
			uri:         "/api/comments",
			contentType: "text/html",
			body:        `<script type="application/json">{}</script>`,
			benign: []benignCase{
				{
					name:          "legit_json_tech_doc_pr64",
					method:        "POST",
					uri:           "/api/metadata",
					contentType:   "text/plain; charset=utf-8",
					body:          jsonTechDoc,
					expectRecheck: true,
				},
				{
					name:        "normal_html_paragraph",
					method:      "POST",
					uri:         "/api/comments",
					contentType: "text/html",
					body:        "<p>Meeting notes for <strong>Fast-Https V8</strong>.</p>",
				},
			},
		},
		{
			detector:    "cmdi",
			cwe:         "CWE-78",
			fixtureName: "shell_chaining_param",
			method:      "GET",
			uri:         "/api/tools?host=127.0.0.1;cat%20/etc/passwd",
			benign: []benignCase{
				{
					name:        "software_install_guide",
					method:      "POST",
					uri:         "/api/docs",
					contentType: "text/plain; charset=utf-8",
					body:        "Install Go 1.27.5, set PATH, and run go test across the workspace.",
				},
				{
					name:        "ordinary_filename_param",
					method:      "GET",
					uri:         "/api/files?name=report-2026-12-30_final.pdf",
				},
			},
		},
	}

	for _, sp := range specs {
		t.Run(sp.detector+"_"+sp.cwe, func(t *testing.T) {
			// 1. Single-detector isolation: proves the named detector itself fires
			// without relying on any other detector rule.
			t.Run("isolated_detector", func(t *testing.T) {
				t.Cleanup(ShutdownWAF)
				ResetStatsForTest()
				rules := []string{sp.detector}
				loc := &listener.ListenCfg{AppFireWall: rules}
				if err := BuildWAF(cfgWith(rules, &config.WAFConfig{
					Mode:           "enforce",
					BlockThreshold: 50,
					LogThreshold:   25,
				})); err != nil {
					t.Fatalf("BuildWAF(%s): %v", sp.detector, err)
				}
				st := current.Load()
				if st == nil {
					t.Fatal("expected active wafState")
				}
				eng := st.engineFor(loc)
				if eng == nil {
					t.Fatalf("expected isolated engine for %s", sp.detector)
				}
				ev := testEvent(sp.method, sp.uri, sp.body)
				if sp.contentType != "" {
					ev.RR.Req.Headers["Content-Type"] = sp.contentType
				}
				res := eng.Check(toHTTPRequest(ev))
				dets := uniqueDetectors(res.Findings)
				if !res.Blocked || !containsString(dets, sp.detector) {
					t.Fatalf("isolated %s fixture not blocked by %s: blocked=%v score=%d detectors=%v findings=%+v",
						sp.fixtureName, sp.detector, res.Blocked, res.TotalScore, dets, res.Findings)
				}
				if Allowed(loc, ev) {
					t.Fatalf("Allowed() unexpectedly passed isolated %s fixture in enforce mode", sp.detector)
				}
				t.Logf("isolated category=%s cwe=%s fixture=%s blocked=%v score=%d detectors=%v",
					sp.detector, sp.cwe, sp.fixtureName, res.Blocked, res.TotalScore, dets)
			})

			// 2. Three modes with full 13-detector policy + benign controls.
			for _, mode := range []string{"disabled", "monitor", "enforce"} {
				t.Run("mode_"+mode, func(t *testing.T) {
					t.Cleanup(ShutdownWAF)
					ResetStatsForTest()
					all := config.WAFDetectorNames()
					if err := BuildWAF(&config.Fast_Https{
						Waf: &config.WAFConfig{
							Mode:           mode,
							Detectors:      all,
							BlockThreshold: 50,
							LogThreshold:   25,
						},
					}); err != nil {
						t.Fatalf("BuildWAF(%s): %v", mode, err)
					}

					// Positive fixture across H1 and H2 metadata
					for _, h2 := range []bool{false, true} {
						ev := testEvent(sp.method, sp.uri, sp.body)
						ev.RR.Req.H2 = h2
						if sp.contentType != "" {
							ev.RR.Req.Headers["Content-Type"] = sp.contentType
						}
						got := Allowed(nil, ev)
						want := mode != "enforce"
						if got != want {
							t.Fatalf("detector=%s mode=%s h2=%v allowed=%v want=%v", sp.detector, mode, h2, got, want)
						}
						if ev.RR.Req.Body.String() != sp.body {
							t.Fatalf("WAF mutated request body for %s", sp.fixtureName)
						}
					}

					// Benign controls must never be blocked and body bytes must remain intact.
					for _, bc := range sp.benign {
						wantHash := sha256Hex([]byte(bc.body))
						for _, h2 := range []bool{false, true} {
							ev := testEvent(bc.method, bc.uri, bc.body)
							ev.RR.Req.H2 = h2
							if bc.contentType != "" {
								ev.RR.Req.Headers["Content-Type"] = bc.contentType
							}
							if !Allowed(nil, ev) {
								t.Fatalf("FALSE POSITIVE: category=%s mode=%s h2=%v benign=%s was blocked",
									sp.detector, mode, h2, bc.name)
							}
							if gotHash := sha256Hex(ev.RR.Req.Body.Bytes()); gotHash != wantHash {
								t.Fatalf("benign body mutated for %s: got=%s want=%s", bc.name, gotHash, wantHash)
							}
						}
					}

					snap, _ := Snapshot()
					if mode != "disabled" {
						if snap.ByDetector[sp.detector] < 2 {
							t.Fatalf("expected detector %s hit count >= 2 in mode=%s, got stats=%+v",
								sp.detector, mode, snap.ByDetector)
						}
					}
					t.Logf("mode=%s category=%s inspected=%d blocked=%d monitored=%d logged=%d by_detector=%v",
						mode, sp.detector, snap.InspectedTotal, snap.BlockedTotal, snap.MonitoredTotal, snap.LoggedTotal, snap.ByDetector)
				})
			}
		})
	}
}

type backendRecord struct {
	CaseID     string
	Method     string
	Path       string
	BodySHA256 string
	Proto      string
}

type safeLogEntry struct {
	EventType string `json:"event_type"`
	Detectors string `json:"detectors"`
	Score     int    `json:"score"`
	Mode      string `json:"mode"`
	Action    string `json:"action"`
	Blocked   bool   `json:"blocked"`
	Proto     string `json:"proto"`
	Method    string `json:"method"`
	Path      string `json:"path"`
	RequestID string `json:"request_id"`
}

// TestCoreDetectorsServiceH1H2Regression verifies real HTTP/1.1 and negotiated HTTP/2
// service-level verdicts through Fast-Https events.HandleEvent, safe.log attribution,
// and independent mock-backend delivery for sqli, xss, and cmdi across disabled,
// monitor, and enforce modes.
func TestCoreDetectorsServiceH1H2Regression(t *testing.T) {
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
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("BACKEND_OK:" + cid))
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
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		NextProtos:   []string{"h2", "http/1.1"},
	}

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer rawLn.Close()
	tlsLn := tls.NewListener(rawLn, tlsCfg)
	addr := rawLn.Addr().String()

	lis := &listener.Listener{
		Port: fmt.Sprintf("%d", rawLn.Addr().(*net.TCPAddr).Port),
		HostMap: map[string][]listener.ListenCfg{
			config.DEFAULT_PORT: {
				{
					ID:          1,
					Path:        "^/api/",
					PathRe:      regexp.MustCompile("^/api/"),
					Type:        config.PROXY_HTTP,
					ProxyAddr:   strings.TrimPrefix(backend.URL, "http://"),
					AppFireWall: []string{"sqli", "xss", "cmdi"},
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
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
				NextProtos:         []string{"http/1.1"},
			},
			ForceAttemptHTTP2: false,
			DisableKeepAlives: true,
		},
	}
	h2Client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http2.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true,
				NextProtos:         []string{"h2"},
			},
		},
	}

	type serviceCase struct {
		id          string
		detector    string
		method      string
		path        string
		contentType string
		body        string
		isBenign    bool
	}

	const jsonTechDoc = `<script type="application/json">{"course":"waf","year":2026}</script>`
	cases := []serviceCase{
		{
			id:       "SQLI-POS",
			detector: "sqli",
			method:   "GET",
			path:     "/api/users?id=1%20OR%201%3D1--",
		},
		{
			id:          "SQLI-BENIGN",
			detector:    "sqli",
			method:      "POST",
			path:        "/api/contacts",
			contentType: "application/json",
			body:        `{"name":"O'Brien","role":"reviewer"}`,
			isBenign:    true,
		},
		{
			id:          "XSS-POS",
			detector:    "xss",
			method:      "POST",
			path:        "/api/comments",
			contentType: "text/html",
			body:        `<script type="application/json">{}</script>`,
		},
		{
			id:          "XSS-DOC-RECHECK",
			detector:    "xss",
			method:      "POST",
			path:        "/api/metadata",
			contentType: "text/plain; charset=utf-8",
			body:        jsonTechDoc,
			isBenign:    true,
		},
		{
			id:       "CMDI-POS",
			detector: "cmdi",
			method:   "GET",
			path:     "/api/tools?host=127.0.0.1;cat%20/etc/passwd",
		},
		{
			id:       "CMDI-BENIGN",
			detector: "cmdi",
			method:   "GET",
			path:     "/api/files?name=report-2026-12-30_final.pdf",
			isBenign: true,
		},
	}

	safeLogPath := filepath.Join(logDir, "safe.log")

	for _, mode := range []string{"disabled", "monitor", "enforce"} {
		t.Run("mode_"+mode, func(t *testing.T) {
			ResetStatsForTest()
			if err := BuildWAF(cfgWith([]string{"sqli", "xss", "cmdi"}, &config.WAFConfig{
				Mode:           mode,
				BlockThreshold: 50,
				LogThreshold:   25,
			})); err != nil {
				t.Fatalf("BuildWAF(%s): %v", mode, err)
			}

			for _, proto := range []struct {
				label  string
				want   string
				client *http.Client
			}{
				{"H1", "HTTP/1.1", h1Client},
				{"H2", "HTTP/2.0", h2Client},
			} {
				for _, tc := range cases {
					cid := fmt.Sprintf("%s-%s-%s", mode, proto.label, tc.id)
					req, err := http.NewRequest(tc.method, "https://"+addr+tc.path, strings.NewReader(tc.body))
					if err != nil {
						t.Fatal(err)
					}
					req.Host = "waf-service.test"
					req.Header.Set("X-Case-ID", cid)
					if tc.contentType != "" {
						req.Header.Set("Content-Type", tc.contentType)
					}

					resp, err := proto.client.Do(req)
					if err != nil {
						t.Fatalf("%s request failed: %v", cid, err)
					}
					respBody, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()

					if resp.Proto != proto.want {
						t.Fatalf("%s negotiated proto=%s want=%s", cid, resp.Proto, proto.want)
					}

					wantBlocked := mode == "enforce" && !tc.isBenign
					wantStatus := http.StatusOK
					if wantBlocked {
						wantStatus = http.StatusForbidden
					}
					if resp.StatusCode != wantStatus {
						t.Fatalf("%s status=%d want=%d body=%q", cid, resp.StatusCode, wantStatus, string(respBody))
					}

					mu.Lock()
					gotRecs := append([]backendRecord(nil), records[cid]...)
					mu.Unlock()

					if wantBlocked {
						if len(gotRecs) != 0 {
							t.Fatalf("%s blocked by WAF but backend still received %d request(s)", cid, len(gotRecs))
						}
					} else {
						if len(gotRecs) != 1 {
							t.Fatalf("%s expected backend delivery=1, got=%d", cid, len(gotRecs))
						}
						if gotRecs[0].BodySHA256 != sha256Hex([]byte(tc.body)) {
							t.Fatalf("%s backend body sha256 mismatch: got=%s want=%s",
								cid, gotRecs[0].BodySHA256, sha256Hex([]byte(tc.body)))
						}
					}
					t.Logf("case=%s proto=%s status=%d backend_hits=%d", cid, resp.Proto, resp.StatusCode, len(gotRecs))
				}
			}
		})
	}

	rawLog, err := os.ReadFile(safeLogPath)
	if err != nil {
		t.Fatalf("read safe.log: %v", err)
	}
	var (
		seenBlock   = make(map[string]int)
		seenMonitor = make(map[string]int)
		seenRecheck int
	)
	for _, line := range strings.Split(strings.TrimSpace(string(rawLog)), "\n") {
		if line == "" {
			continue
		}
		var e safeLogEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Action == "document_rechecked" {
			seenRecheck++
		}
		for _, d := range strings.Split(e.Detectors, ",") {
			d = strings.TrimSpace(d)
			if d == "" {
				continue
			}
			if e.EventType == "waf_block" && e.Blocked {
				seenBlock[d]++
			}
			if e.EventType == "waf_monitor" && !e.Blocked {
				seenMonitor[d]++
			}
		}
	}
	for _, d := range []string{"sqli", "xss", "cmdi"} {
		if seenBlock[d] < 2 {
			t.Errorf("safe.log missing enforce waf_block events for %s (got %d, want >=2 for H1+H2)", d, seenBlock[d])
		}
		if seenMonitor[d] < 2 {
			t.Errorf("safe.log missing monitor waf_monitor events for %s (got %d, want >=2 for H1+H2)", d, seenMonitor[d])
		}
	}
	if seenRecheck < 2 {
		t.Errorf("safe.log missing document_rechecked audit entries (got %d, want >=2)", seenRecheck)
	}
	t.Logf("safe.log summary: block=%v monitor=%v document_rechecked=%d", seenBlock, seenMonitor, seenRecheck)
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func generateSelfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "waf-service.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"waf-service.test", "localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
}
