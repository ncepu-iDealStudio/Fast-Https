package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const staticBody = "<h1>fast-https performance fixture</h1>\n"

type runtimeFixture struct {
	Dir      string
	URL      string
	upstream *httptest.Server
}

func newRuntimeFixture() (*runtimeFixture, error) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "upstream-ok\n")
	}))
	port, err := reserveTCPPort()
	if err != nil {
		upstream.Close()
		return nil, err
	}
	root, err := os.MkdirTemp("", "fast-https-perf-")
	if err != nil {
		upstream.Close()
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			upstream.Close()
			_ = os.RemoveAll(root)
		}
	}()
	for _, dir := range []string{"config", "config/cert", "httpdoc/root", "logs"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(root, "httpdoc/root/index.html"), []byte(staticBody), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(root, "config/mime.json"), []byte("{}\n"), 0o644); err != nil {
		return nil, err
	}
	cfg := map[string]any{
		"log_root": filepath.Join(root, "logs"),
		"http": map[string]any{
			"include": []string{},
			"server": []any{map[string]any{
				"listen":      port,
				"server_name": "127.0.0.1",
				"location": []any{
					map[string]any{"url": "/api/", "type": "proxy", "proxy_pass": upstream.URL},
					map[string]any{"url": "/", "type": "local", "root": filepath.Join(root, "httpdoc/root"), "index": []string{"index.html"}},
				},
			}},
		},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(root, "config/fast-https.json"), data, 0o644); err != nil {
		return nil, err
	}
	ok = true
	return &runtimeFixture{
		Dir:      root,
		URL:      fmt.Sprintf("http://127.0.0.1:%d", port),
		upstream: upstream,
	}, nil
}

func (f *runtimeFixture) Close() {
	if f.upstream != nil {
		f.upstream.Close()
	}
	_ = os.RemoveAll(f.Dir)
}

func reserveTCPPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

type serverProcess struct {
	cmd    *exec.Cmd
	log    *os.File
	done   chan error
	exited chan struct{}
}

func startExternalServer(binary string, fixture *runtimeFixture) (*serverProcess, error) {
	absoluteBinary, err := filepath.Abs(binary)
	if err != nil {
		return nil, err
	}
	logFile, err := os.Create(filepath.Join(fixture.Dir, "server.log"))
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(absoluteBinary, "start")
	cmd.Dir = fixture.Dir
	cmd.Env = append(os.Environ(), "FASTHTTPS_FOREGROUND=1", "FAST_HTTPS_LANG=en")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	proc := &serverProcess{cmd: cmd, log: logFile, done: make(chan error, 1), exited: make(chan struct{})}
	go func() {
		proc.done <- cmd.Wait()
		close(proc.exited)
	}()
	return proc, nil
}

func (p *serverProcess) Close() {
	select {
	case <-p.exited:
		<-p.done
	default:
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		select {
		case <-p.exited:
			<-p.done
		case <-time.After(5 * time.Second):
		}
	}
	_ = p.log.Close()
}

func (p *serverProcess) waitReady(url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case <-p.exited:
			return fmt.Errorf("服务提前退出：\n%s", p.logTail())
		default:
		}
		if err := checkURL(url + "/index.html"); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("等待服务就绪超时：%v\n%s", lastErr, p.logTail())
}

func (p *serverProcess) logTail() string {
	data, err := os.ReadFile(filepath.Join(p.cmd.Dir, "server.log"))
	if err != nil {
		return err.Error()
	}
	if len(data) > 8192 {
		data = data[len(data)-8192:]
	}
	return string(data)
}

func waitForHTTP(url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if err := checkURL(url); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("等待 %s 超时：%w", url, lastErr)
}

func checkURL(url string) error {
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Timeout: 500 * time.Millisecond, Transport: transport}
	defer transport.CloseIdleConnections()
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(io.Discard, resp.Body)
	closeErr := resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("状态码为 %d", resp.StatusCode)
	}
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func newLoadClient(concurrency int) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			MaxConnsPerHost:     concurrency,
			MaxIdleConns:        concurrency,
			MaxIdleConnsPerHost: concurrency,
			IdleConnTimeout:     30 * time.Second,
			DisableCompression:  true,
		},
	}
}

func runScenario(binary, scenario string, duration, warmup time.Duration, concurrency int) (result, error) {
	var res result
	if !validScenario(scenario) {
		return res, fmt.Errorf("未知场景 %q", scenario)
	}
	absoluteBinary, err := filepath.Abs(binary)
	if err != nil {
		return res, err
	}
	info, err := os.Stat(absoluteBinary)
	if err != nil {
		return res, err
	}
	fixture, err := newRuntimeFixture()
	if err != nil {
		return res, err
	}
	defer fixture.Close()
	proc, err := startExternalServer(absoluteBinary, fixture)
	if err != nil {
		return res, err
	}
	defer proc.Close()
	if err := proc.waitReady(fixture.URL, 20*time.Second); err != nil {
		return res, err
	}
	client := newLoadClient(concurrency)
	defer client.CloseIdleConnections()
	if warmup > 0 {
		warm, err := runLoad(client, fixture.URL, scenario, concurrency, warmup)
		if err != nil {
			return res, err
		}
		if warm.Errors != 0 {
			return res, fmt.Errorf("预热出现 %d 个错误：%s", warm.Errors, strings.Join(warm.ErrorSamples, "; "))
		}
	}
	res, err = runLoad(client, fixture.URL, scenario, concurrency, duration)
	if err != nil {
		return res, err
	}
	res.Binary = absoluteBinary
	res.BinaryBytes = info.Size()
	res.Concurrency = concurrency
	return res, nil
}

func runLoad(client *http.Client, baseURL, scenario string, concurrency int, duration time.Duration) (result, error) {
	res := result{Scenario: scenario}
	if !validScenario(scenario) {
		return res, fmt.Errorf("未知场景 %q", scenario)
	}
	var requests atomic.Uint64
	var errorsTotal atomic.Uint64
	var requestID atomic.Uint64
	errorSamples := make(chan string, 8)
	latencies := make([][]time.Duration, concurrency)
	start := time.Now()
	deadline := start.Add(duration)
	var wg sync.WaitGroup
	for worker := 0; worker < concurrency; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			local := make([]time.Duration, 0, 1024)
			for time.Now().Before(deadline) {
				requests.Add(1)
				id := requestID.Add(1)
				path, _ := scenarioPath(scenario, id)
				requestStart := time.Now()
				req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
				if err != nil {
					recordLoadError(err, &errorsTotal, errorSamples)
					continue
				}
				req.Header.Set("Accept-Encoding", "identity")
				resp, err := client.Do(req)
				if err != nil {
					recordLoadError(err, &errorsTotal, errorSamples)
					continue
				}
				_, copyErr := io.Copy(io.Discard, resp.Body)
				closeErr := resp.Body.Close()
				if copyErr != nil {
					recordLoadError(copyErr, &errorsTotal, errorSamples)
					continue
				}
				if closeErr != nil {
					recordLoadError(closeErr, &errorsTotal, errorSamples)
					continue
				}
				if resp.StatusCode != http.StatusOK {
					recordLoadError(fmt.Errorf("%s 返回 %d", path, resp.StatusCode), &errorsTotal, errorSamples)
					continue
				}
				local = append(local, time.Since(requestStart))
			}
			latencies[worker] = local
		}(worker)
	}
	wg.Wait()
	elapsed := time.Since(start)
	res.Requests = requests.Load()
	res.Errors = errorsTotal.Load()
	res.StartedAt = start.UTC()
	res.DurationSeconds = elapsed.Seconds()
	successful := res.Requests - res.Errors
	if res.DurationSeconds > 0 {
		res.QPS = float64(successful) / res.DurationSeconds
	}
	all := make([]time.Duration, 0, int(successful))
	for _, local := range latencies {
		all = append(all, local...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	res.P50MS = durationMS(percentile(all, 0.50))
	res.P99MS = durationMS(percentile(all, 0.99))
	close(errorSamples)
	for sample := range errorSamples {
		res.ErrorSamples = append(res.ErrorSamples, sample)
	}
	return res, nil
}

func recordLoadError(err error, total *atomic.Uint64, samples chan string) {
	total.Add(1)
	select {
	case samples <- err.Error():
	default:
	}
}

func scenarioPath(scenario string, id uint64) (string, error) {
	switch scenario {
	case "static":
		return "/index.html", nil
	case "proxy":
		return "/api/health", nil
	case "mixed":
		if id%2 == 0 {
			return "/index.html", nil
		}
		return "/api/health", nil
	default:
		return "", fmt.Errorf("未知场景 %q", scenario)
	}
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	index := int(float64(len(sorted))*p+0.999999) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

func durationMS(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
