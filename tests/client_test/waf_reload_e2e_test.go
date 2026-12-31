package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

type wafReloadRuntimeSnap struct {
	Server struct {
		PID               int    `json:"pid"`
		State             string `json:"state"`
		StartedAt         string `json:"started_at"`
		ConfigGeneration  uint64 `json:"config_generation"`
		ConfigSHA256      string `json:"config_sha256"`
		LastReloadOK      *bool  `json:"last_reload_ok,omitempty"`
		LastReloadAt      string `json:"last_reload_at,omitempty"`
		ReloadFailedTotal uint64 `json:"reload_failed_total"`
	} `json:"server"`
	WAF struct {
		Enabled        bool   `json:"enabled"`
		Mode           string `json:"mode"`
		BlockThreshold int    `json:"block_threshold"`
		LogThreshold   int    `json:"log_threshold"`
		InspectedTotal uint64 `json:"inspected_total"`
		BlockedTotal   uint64 `json:"blocked_total"`
		MonitoredTotal uint64 `json:"monitored_total"`
	} `json:"waf"`
}

type wafReloadObs struct {
	Round       int    `json:"round"`
	Phase       string `json:"phase"`
	CaseID      string `json:"case_id"`
	Proto       string `json:"proto"`
	InputKind   string `json:"input_kind"`
	Status      int    `json:"status"`
	Expect      int    `json:"expect"`
	BackendHits int    `json:"backend_hits"`
	BodyMatch   bool   `json:"body_match"`
	PID         int    `json:"pid"`
	ReloadGen   uint64 `json:"config_generation"`
	WAFMode     string `json:"waf_mode"`
}

type wafReloadPhaseSummary struct {
	Round               int    `json:"round"`
	Phase               string `json:"phase"`
	ConfigSHA256        string `json:"config_sha256"`
	RuntimeConfigSHA256 string `json:"runtime_config_sha256"`
	CLIExitCode         int    `json:"cli_exit_code"`
	CLIOutput         string `json:"cli_output,omitempty"`
	SignalTested      bool   `json:"signal_tested"`
	PID               int    `json:"pid"`
	Port              int    `json:"port"`
	ConfigGeneration  uint64 `json:"config_generation"`
	ReloadFailedTotal uint64 `json:"reload_failed_total"`
	LastReloadOK      *bool  `json:"last_reload_ok,omitempty"`
	EffectiveWAFMode  string `json:"effective_waf_mode"`
	Timestamp         string `json:"timestamp"`
}

// TestWAFServiceCrossModeReloadE2E validates real service-level WAF hot-reload
// across four phases (A: monitor -> B: enforce -> C: invalid config retains B -> D: restore monitor)
// over real TLS HTTP/1.1 and negotiated HTTP/2.0, across two independent server startups.
func TestWAFServiceCrossModeReloadE2E(t *testing.T) {
	if os.Getenv("FASTHTTPS_E2E_WAF_RELOAD") != "1" {
		t.Skip("set FASTHTTPS_E2E_WAF_RELOAD=1 to run service-level WAF cross-mode reload e2e")
	}
	if runtimeBusy() {
		t.Fatal("127.0.0.1:9088 is already in use; stop the other Fast-Https instance before this e2e")
	}

	repo, err := findRepoRoot()
	if err != nil {
		t.Fatal(err)
	}

	buildDir := t.TempDir()
	bin := filepath.Join(buildDir, "fast-https-waf-reload-e2e")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "fast-https.go")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fast-https: %v\n%s", err, out)
	}

	evidenceDir := strings.TrimSpace(os.Getenv("FASTHTTPS_WAF_RELOAD_EVIDENCE_DIR"))
	var (
		allPhases []wafReloadPhaseSummary
		allObs    []wafReloadObs
		roundPIDs []int
	)

	for round := 1; round <= 2; round++ {
		round := round
		t.Run(fmt.Sprintf("round_%d", round), func(t *testing.T) {
			phases, obs, pid := runWAFReloadRound(t, repo, bin, round, evidenceDir)
			allPhases = append(allPhases, phases...)
			allObs = append(allObs, obs...)
			roundPIDs = append(roundPIDs, pid)
		})
	}

	if len(roundPIDs) == 2 && roundPIDs[0] == roundPIDs[1] {
		t.Fatalf("two independent server startups unexpectedly shared PID %d", roundPIDs[0])
	}

	if evidenceDir != "" {
		if err := os.MkdirAll(evidenceDir, 0o755); err != nil {
			t.Fatalf("mkdir evidence dir: %v", err)
		}
		writeJSONFile(t, filepath.Join(evidenceDir, "phases.json"), allPhases)
		writeJSONFile(t, filepath.Join(evidenceDir, "observations.json"), allObs)
	}
}

func runWAFReloadRound(t *testing.T, repo, bin string, round int, evidenceDir string) ([]wafReloadPhaseSummary, []wafReloadObs, int) {
	t.Helper()

	type rec struct {
		BodySHA256 string
	}
	var (
		mu      sync.Mutex
		records = make(map[string][]rec)
	)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cid := r.Header.Get("X-Case-ID")
		sum := sha256.Sum256(body)
		mu.Lock()
		records[cid] = append(records[cid], rec{BodySHA256: hex.EncodeToString(sum[:])})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("BACKEND_OK:" + cid))
	}))
	defer backend.Close()

	work := t.TempDir()
	for _, dir := range []string{"config/cert", "config/conf.d", "httpdoc/root", "logs"} {
		if err := os.MkdirAll(filepath.Join(work, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyFile(filepath.Join(repo, "config", "mime.json"), filepath.Join(work, "config", "mime.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "httpdoc", "root", "index.html"), []byte("waf-reload-e2e"), 0o644); err != nil {
		t.Fatal(err)
	}

	certPath := filepath.Join(work, "config", "cert", "reload-e2e.crt")
	keyPath := filepath.Join(work, "config", "cert", "reload-e2e.key")
	writeSelfSignedPEM(t, certPath, keyPath)

	port := reserveTCPPort(t)
	cfgPath := filepath.Join(work, "config", "fast-https.json")
	renderCfg := func(wafMode string) []byte {
		return []byte(fmt.Sprintf(`{
  "waf": {
    "mode": %q,
    "detectors": ["xss", "cmdi"],
    "block_threshold": 50,
    "log_threshold": 25
  },
  "http": {
    "server": [{
      "listen": "%d ssl h2",
      "server_name": "127.0.0.1",
      "ssl": {
        "cert": "./config/cert/reload-e2e.crt",
        "key": "./config/cert/reload-e2e.key"
      },
      "location": [{
        "url": "^/api/",
        "type": "proxy",
        "proxy_pass": %q,
        "appfirewall": ["xss", "cmdi"]
      }]
    }],
    "include": []
  }
}
`, wafMode, port, backend.URL))
	}

	cfgA := renderCfg("monitor")
	cfgB := renderCfg("enforce")
	cfgC := renderCfg("bad-mode")
	cfgD := renderCfg("monitor")
	hashA := sha256HexBytes(cfgA)
	hashB := sha256HexBytes(cfgB)
	hashC := sha256HexBytes(cfgC)
	hashD := sha256HexBytes(cfgD)
	if hashA == hashB || hashA != hashD {
		t.Fatalf("config digest invariant failed: A=%s B=%s D=%s", hashA, hashB, hashD)
	}

	if err := os.WriteFile(cfgPath, cfgA, 0o644); err != nil {
		t.Fatal(err)
	}

	srvCmd, srvLog := startRuntimeServer(t, bin, work)
	srvDone := make(chan struct{})
	go func() {
		_ = srvCmd.Wait()
		close(srvDone)
	}()
	t.Cleanup(func() {
		_ = runStop(bin, work)
		select {
		case <-srvDone:
		case <-time.After(3 * time.Second):
			if srvCmd.Process != nil {
				_ = srvCmd.Process.Kill()
			}
			<-srvDone
		}
		_ = waitPortState("127.0.0.1:9088", false, 5*time.Second)
	})

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	if err := waitPortState(addr, true, 25*time.Second); err != nil {
		t.Fatalf("round %d site port not ready: %v\n%s", round, err, srvLog.String())
	}
	if err := waitRuntimeReady(15 * time.Second); err != nil {
		t.Fatalf("round %d /runtime not ready: %v\n%s", round, err, srvLog.String())
	}

	snapA := fetchWAFRuntimeSnap(t)
	basePID := snapA.Server.PID
	if basePID == 0 || snapA.WAF.Mode != "monitor" || !snapA.WAF.Enabled || len(snapA.Server.ConfigSHA256) != 64 {
		t.Fatalf("round %d phase A unexpected runtime snap: %+v", round, snapA)
	}
	runtimeSHAA := snapA.Server.ConfigSHA256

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

	const (
		normalBody   = "Quarterly meeting"
		controlBody  = `<script type="application/json">{}</script>`
		normalMIME   = "text/plain"
		controlMIME  = "text/html"
	)

	var (
		phases []wafReloadPhaseSummary
		obs    []wafReloadObs
	)

	verifyPhase := func(phase string, snap wafReloadRuntimeSnap, expectControlStatus int) {
		t.Helper()
		if snap.Server.PID != basePID {
			t.Fatalf("round %d phase %s PID changed: got %d want %d", round, phase, snap.Server.PID, basePID)
		}
		for _, proto := range []struct {
			label  string
			want   string
			client *http.Client
		}{
			{"H1", "HTTP/1.1", h1Client},
			{"H2", "HTTP/2.0", h2Client},
		} {
			for _, inp := range []struct {
				kind   string
				body   string
				mime   string
				expect int
			}{
				{"normal_business", normalBody, normalMIME, http.StatusOK},
				{"waf_control", controlBody, controlMIME, expectControlStatus},
			} {
				cid := fmt.Sprintf("R%d-%s-%s-%s", round, phase, proto.label, inp.kind)
				req, err := http.NewRequest(http.MethodPost, "https://"+addr+"/api/metadata", strings.NewReader(inp.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", inp.mime)
				req.Header.Set("X-Case-ID", cid)

				resp, err := proto.client.Do(req)
				if err != nil {
					t.Fatalf("%s request failed: %v", cid, err)
				}
				respBody, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()

				if resp.Proto != proto.want {
					t.Fatalf("%s negotiated proto=%s want=%s", cid, resp.Proto, proto.want)
				}
				if resp.StatusCode != inp.expect {
					t.Fatalf("%s status=%d want=%d resp=%q", cid, resp.StatusCode, inp.expect, string(respBody))
				}

				mu.Lock()
				gotRecs := append([]rec(nil), records[cid]...)
				mu.Unlock()

				wantHits := 1
				if inp.expect == http.StatusForbidden {
					wantHits = 0
				}
				if len(gotRecs) != wantHits {
					t.Fatalf("%s backend hits=%d want=%d", cid, len(gotRecs), wantHits)
				}
				bodyMatch := wantHits == 0 || gotRecs[0].BodySHA256 == sha256HexBytes([]byte(inp.body))
				if !bodyMatch {
					t.Fatalf("%s backend body sha256 mismatch", cid)
				}

				obs = append(obs, wafReloadObs{
					Round:       round,
					Phase:       phase,
					CaseID:      cid,
					Proto:       resp.Proto,
					InputKind:   inp.kind,
					Status:      resp.StatusCode,
					Expect:      inp.expect,
					BackendHits: len(gotRecs),
					BodyMatch:   bodyMatch,
					PID:         snap.Server.PID,
					ReloadGen:   snap.Server.ConfigGeneration,
					WAFMode:     snap.WAF.Mode,
				})
				t.Logf("round=%d phase=%s pid=%d gen=%d waf_mode=%s proto=%s input=%s status=%d backend_hits=%d",
					round, phase, snap.Server.PID, snap.Server.ConfigGeneration, snap.WAF.Mode, resp.Proto, inp.kind, resp.StatusCode, len(gotRecs))
			}
		}
	}

	// Phase A: monitor
	phases = append(phases, wafReloadPhaseSummary{
		Round:               round,
		Phase:               "A_monitor",
		ConfigSHA256:        hashA,
		RuntimeConfigSHA256: snapA.Server.ConfigSHA256,
		CLIExitCode:         0,
		PID:                 snapA.Server.PID,
		Port:                port,
		ConfigGeneration:    snapA.Server.ConfigGeneration,
		ReloadFailedTotal:   snapA.Server.ReloadFailedTotal,
		LastReloadOK:        snapA.Server.LastReloadOK,
		EffectiveWAFMode:    snapA.WAF.Mode,
		Timestamp:           time.Now().Format(time.RFC3339Nano),
	})
	verifyPhase("A_monitor", snapA, http.StatusOK)

	// Phase B: valid update -> enforce
	if err := os.WriteFile(cfgPath, cfgB, 0o644); err != nil {
		t.Fatal(err)
	}
	exitB, outB := runReloadCLI(bin, work)
	if exitB != 0 {
		t.Fatalf("round %d phase B reload failed (exit=%d): %s", round, exitB, outB)
	}
	snapB := waitReloadCondition(t, 15*time.Second, func(s wafReloadRuntimeSnap) bool {
		return s.Server.ConfigGeneration > snapA.Server.ConfigGeneration && s.WAF.Mode == "enforce" && s.Server.State == "running"
	})
	if len(snapB.Server.ConfigSHA256) != 64 || snapB.Server.ConfigSHA256 == runtimeSHAA {
		t.Fatalf("round %d phase B runtime config_sha256 did not change: A=%s B=%s", round, runtimeSHAA, snapB.Server.ConfigSHA256)
	}
	runtimeSHAB := snapB.Server.ConfigSHA256
	phases = append(phases, wafReloadPhaseSummary{
		Round:               round,
		Phase:               "B_enforce",
		ConfigSHA256:        hashB,
		RuntimeConfigSHA256: snapB.Server.ConfigSHA256,
		CLIExitCode:         exitB,
		CLIOutput:           strings.TrimSpace(outB),
		PID:                 snapB.Server.PID,
		Port:                port,
		ConfigGeneration:    snapB.Server.ConfigGeneration,
		ReloadFailedTotal:   snapB.Server.ReloadFailedTotal,
		LastReloadOK:        snapB.Server.LastReloadOK,
		EffectiveWAFMode:    snapB.WAF.Mode,
		Timestamp:           time.Now().Format(time.RFC3339Nano),
	})
	verifyPhase("B_enforce", snapB, http.StatusForbidden)

	// Phase C: invalid update -> retains B (enforce)
	// Layer 1: CLI pre-check rejects invalid waf.mode before signalling server.
	if err := os.WriteFile(cfgPath, cfgC, 0o644); err != nil {
		t.Fatal(err)
	}
	exitC, outC := runReloadCLI(bin, work)
	if exitC == 0 {
		t.Fatalf("round %d phase C CLI pre-check unexpectedly succeeded on invalid waf.mode", round)
	}
	// Layer 2 (Unix): directly send SIGINT to test server-side rejection of invalid config.
	signalTested := false
	snapC := fetchWAFRuntimeSnap(t)
	if runtime.GOOS != "windows" && srvCmd.Process != nil {
		signalTested = true
		if err := srvCmd.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatalf("round %d phase C direct SIGINT failed: %v", round, err)
		}
		snapC = waitReloadCondition(t, 15*time.Second, func(s wafReloadRuntimeSnap) bool {
			return s.Server.ReloadFailedTotal > snapB.Server.ReloadFailedTotal && s.Server.State == "running"
		})
		if snapC.Server.ConfigGeneration != snapB.Server.ConfigGeneration || snapC.WAF.Mode != "enforce" || snapC.Server.ConfigSHA256 != runtimeSHAB {
			t.Fatalf("round %d phase C server-side rejection failed to retain B: %+v (want sha=%s)", round, snapC, runtimeSHAB)
		}
	}
	phases = append(phases, wafReloadPhaseSummary{
		Round:               round,
		Phase:               "C_invalid_retains_B",
		ConfigSHA256:        hashC,
		RuntimeConfigSHA256: snapC.Server.ConfigSHA256,
		CLIExitCode:         exitC,
		CLIOutput:           strings.TrimSpace(outC),
		SignalTested:        signalTested,
		PID:                 snapC.Server.PID,
		Port:                port,
		ConfigGeneration:    snapC.Server.ConfigGeneration,
		ReloadFailedTotal:   snapC.Server.ReloadFailedTotal,
		LastReloadOK:        snapC.Server.LastReloadOK,
		EffectiveWAFMode:    snapC.WAF.Mode,
		Timestamp:           time.Now().Format(time.RFC3339Nano),
	})
	verifyPhase("C_invalid_retains_B", snapC, http.StatusForbidden)

	// Phase D: restore monitor (byte-identical to A)
	if err := os.WriteFile(cfgPath, cfgD, 0o644); err != nil {
		t.Fatal(err)
	}
	exitD, outD := runReloadCLI(bin, work)
	if exitD != 0 {
		t.Fatalf("round %d phase D reload failed (exit=%d): %s", round, exitD, outD)
	}
	snapD := waitReloadCondition(t, 15*time.Second, func(s wafReloadRuntimeSnap) bool {
		return s.Server.ConfigGeneration > snapC.Server.ConfigGeneration && s.WAF.Mode == "monitor" && s.Server.State == "running"
	})
	if snapD.Server.ConfigSHA256 != runtimeSHAA {
		t.Fatalf("round %d phase D runtime config_sha256 did not restore to A: got=%s want=%s", round, snapD.Server.ConfigSHA256, runtimeSHAA)
	}
	phases = append(phases, wafReloadPhaseSummary{
		Round:               round,
		Phase:               "D_restore_monitor",
		ConfigSHA256:        hashD,
		RuntimeConfigSHA256: snapD.Server.ConfigSHA256,
		CLIExitCode:         exitD,
		CLIOutput:           strings.TrimSpace(outD),
		PID:                 snapD.Server.PID,
		Port:                port,
		ConfigGeneration:    snapD.Server.ConfigGeneration,
		ReloadFailedTotal:   snapD.Server.ReloadFailedTotal,
		LastReloadOK:        snapD.Server.LastReloadOK,
		EffectiveWAFMode:    snapD.WAF.Mode,
		Timestamp:           time.Now().Format(time.RFC3339Nano),
	})
	verifyPhase("D_restore_monitor", snapD, http.StatusOK)

	// Verify safe.log captured both waf_monitor (phases A/D) and waf_block (phases B/C).
	safeLogBytes, err := os.ReadFile(filepath.Join(work, "logs", "safe.log"))
	if err != nil {
		t.Fatalf("round %d read safe.log: %v", round, err)
	}
	safeLogStr := string(safeLogBytes)
	if !strings.Contains(safeLogStr, `"event_type":"waf_monitor"`) || !strings.Contains(safeLogStr, `"event_type":"waf_block"`) {
		t.Fatalf("round %d safe.log missing expected waf_monitor/waf_block entries:\n%s", round, safeLogStr)
	}

	if evidenceDir != "" {
		rDir := filepath.Join(evidenceDir, fmt.Sprintf("round_%d", round))
		_ = os.MkdirAll(rDir, 0o755)
		_ = os.WriteFile(filepath.Join(rDir, "safe.log.jsonl"), safeLogBytes, 0o644)
		_ = os.WriteFile(filepath.Join(rDir, "server_stdout.txt"), srvLog.Bytes(), 0o644)
		if sysBytes, err := os.ReadFile(filepath.Join(work, "logs", "system.log")); err == nil {
			_ = os.WriteFile(filepath.Join(rDir, "system.log.jsonl"), sysBytes, 0o644)
		}
	}

	h1Client.CloseIdleConnections()
	h2Client.CloseIdleConnections()

	if err := runStop(bin, work); err != nil {
		t.Fatalf("round %d stop failed: %v", round, err)
	}
	<-srvDone
	if err := waitPortState("127.0.0.1:9088", false, 10*time.Second); err != nil {
		t.Fatalf("round %d /runtime still reachable after stop: %v", round, err)
	}

	return phases, obs, basePID
}

func runReloadCLI(bin, work string) (int, string) {
	cmd := exec.Command(bin, "reload")
	cmd.Dir = work
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	return -1, fmt.Sprintf("%v: %s", err, string(out))
}

func fetchWAFRuntimeSnap(t *testing.T) wafReloadRuntimeSnap {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:9088/runtime")
	if err != nil {
		t.Fatalf("GET /runtime: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /runtime status=%d", resp.StatusCode)
	}
	var s wafReloadRuntimeSnap
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		t.Fatalf("decode /runtime: %v", err)
	}
	return s
}

func waitReloadCondition(t *testing.T, timeout time.Duration, pred func(wafReloadRuntimeSnap) bool) wafReloadRuntimeSnap {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last wafReloadRuntimeSnap
	client := &http.Client{Timeout: 500 * time.Millisecond}
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://127.0.0.1:9088/runtime")
		if err == nil && resp.StatusCode == http.StatusOK {
			var s wafReloadRuntimeSnap
			if decErr := json.NewDecoder(resp.Body).Decode(&s); decErr == nil {
				last = s
				if pred(s) {
					_ = resp.Body.Close()
					return s
				}
			}
			_ = resp.Body.Close()
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for /runtime reload condition; last snapshot=%+v", last)
	return last
}

func writeSelfSignedPEM(t *testing.T, certPath, keyPath string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
