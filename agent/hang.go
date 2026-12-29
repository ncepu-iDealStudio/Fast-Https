package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const localRuntime = "http://127.0.0.1:9088/runtime"

// 只有常驻观测循环可以建立健康基线。重启 Agent 后重新确认，不能
// 从积压事件、旧数据库、模型建议或单次查询发起操作。
type hangController struct {
	baseline          string
	lastProbe         time.Time
	lastProbeInstance string
	lastGuarded       string
}

func healthURL(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/fast-https-health.txt", port)
}

// 拒绝连接、错误正文、HTTP 错误、重定向和本机取消均不能证明卡死。
// 只有已建立连接、发出请求、超时仍未收到首字节才算无响应。
func checkHangEndpoint(parent context.Context, url string, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	var sent, received atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteRequest:         func(info httptrace.WroteRequestInfo) { sent.Store(info.Err == nil) },
		GotFirstResponseByte: func() { received.Store(true) },
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, url, nil)
	if err != nil {
		return "invalid"
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && sent.Load() && !received.Load() {
			return "timeout"
		}
		return "invalid"
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65))
	if resp.StatusCode == 200 && err == nil && len(data) <= 64 && strings.TrimSpace(string(data)) == "fast-https-ok" {
		return "healthy"
	}
	return "invalid"
}

func bothUnresponsive(ctx context.Context, port int) bool {
	done := make(chan string, 1)
	go func() { done <- checkHangEndpoint(ctx, localRuntime, time.Second) }()
	business := checkHangEndpoint(ctx, healthURL(port), time.Second)
	return <-done == "timeout" && business == "timeout" && ctx.Err() == nil
}

func (c *hangController) observeHealthy(ctx context.Context, cfg Config, sample *liveSample, s RecoveryState) {
	if s.Instance == "" || s.Instance != s.Manager.Instance || sample.Server.State != "running" ||
		sample.Server.PID != s.Manager.PID || s.Intent != "running" || sample.evidence.HealthPort != cfg.HealthPort {
		c.baseline = ""
		return
	}
	var ports []struct {
		Port string `json:"port"`
		SSL  bool   `json:"ssl"`
	}
	_ = json.Unmarshal(sample.doc["listeners"], &ports)
	for _, listener := range ports {
		if !listener.SSL && listener.Port == strconv.Itoa(cfg.HealthPort) {
			if c.baseline == s.Instance || (c.lastProbeInstance == s.Instance && s.Now.Sub(c.lastProbe) < 5*time.Second) {
				return
			}
			c.lastProbe = s.Now
			c.lastProbeInstance = s.Instance
			if checkHangEndpoint(ctx, healthURL(cfg.HealthPort), time.Second) == "healthy" {
				c.baseline = s.Instance
			}
			return
		}
	}
	c.baseline = ""
}

func (c *hangController) eligible(cfg Config, sample *liveSample, s RecoveryState) bool {
	if !cfg.AutoRestartHang || cfg.HealthPort <= 0 || cfg.RuntimeURL != localRuntime ||
		sample == nil || sample.decision == nil || sample.evidence == nil ||
		sample.evidence.HealthPort != cfg.HealthPort || sample.evidence.Recovering ||
		s.Instance == "" || c.baseline != s.Instance || len(s.History) != 3 ||
		s.Interval < time.Second || s.Interval > 30*time.Second ||
		s.History[2].At.Sub(s.History[0].At) < s.Interval ||
		planRecovery(*sample.decision, s).Decision != "request_approval" {
		return false
	}
	// 不接受仅有分类字符串而没有对应原始证据的输入，且必须排除过载与证据冲突。
	if state, _ := assessOutageOverload(s.History, s.Overload); state != "clear" {
		return false
	}
	return evaluateIncidentWithOverload(s.History, s.Intent, s.Overload).Classification == "hang_suspected"
}

// 复查允许跨越 Monitor 的采样边界，但事故、进程和托管状态必须保持一致。
func (c *hangController) stillHung(ctx context.Context, cfg Config, prior RecoveryState) bool {
	sample, _, err := loadObservation(cfg.MonitorDir)
	if err != nil || sample == nil || sample.decision == nil {
		return false
	}
	next := sample.managerSnapshot(ctx, cfg)
	next.ConfigOK = prior.ConfigOK
	next.Now = time.Now()
	return c.eligible(cfg, sample, next) && next.Incident == prior.Incident && next.Instance == prior.Instance &&
		next.Manager == prior.Manager && !sample.At.Before(prior.History[2].At) && ctx.Err() == nil
}

func (st *Store) handleHang(ctx context.Context, cfg Config, sample *liveSample, s RecoveryState) (RecoveryPlan, error) {
	c := st.recovery
	p := planRecovery(*sample.decision, s)
	p.DryRun, p.ExpiresAt = false, time.Time{}
	if s.Manager.Scope == "windows" {
		p.Unit = "fast-https.exe"
	}
	// 9F.3 / 9F.6 / 9F.7: 维护期或紧急停用期间严禁重启；维护期清空健康基线，退出后须重新获取有效样本。
	if blocked, reason := st.maintenanceBlockState(s.Now); blocked {
		c.baseline = ""
		p.Decision, p.Reason = "deny", reason
		return p, nil
	}
	if cfg.EmergencyPaused {
		c.baseline = ""
		p.Decision, p.Reason = "deny", "emergency_paused"
		return p, nil
	}
	if s.Intent != "running" || sample.evidence.HealthPort != cfg.HealthPort {
		c.baseline = ""
	}
	if sample.Collection == "ok" && p.Reason != "stale_evidence" {
		c.observeHealthy(ctx, cfg, sample, s)
	}
	p.Baseline = c.baseline != "" && c.baseline == s.Instance && s.Instance == s.Manager.Instance &&
		p.Reason != "stale_evidence" && s.Interval >= time.Second && s.Interval <= 30*time.Second
	if p.Reason == "no_fault" && !p.Baseline {
		p.Reason = "baseline_unverified"
	}
	if !validEventID(s.Incident) {
		if err := st.verifyOpenHangAttempt(&p, *sample.decision, s); err != nil {
			return p, err
		}
		return p, nil
	}
	if found, err := st.checkHangAttempt(&p, *sample.decision, s); err != nil || found {
		return p, err
	}
	// 保护规则抑制了可能的卡死重启时记录冲突/过载审计，方便事后复核是否漏判真卡死。
	if p.Reason == "overload_defer_restart" || p.Reason == "evidence_conflict" {
		key := s.Manager.Scope + ":" + s.Incident + ":" + p.Reason
		if c.lastGuarded != key {
			outcome := "deferred_overload"
			if p.Reason == "evidence_conflict" {
				outcome = "escalated_conflict"
			}
			if tx, err := st.db.Begin(); err == nil {
				if auditHang(tx, s.Now, p, outcome) == nil && tx.Commit() == nil {
					c.lastGuarded = key
				} else {
					_ = tx.Rollback()
				}
			}
		}
		return p, nil
	}
	if p.Reason != "config_unverified" {
		return p, nil
	}
	if !p.Baseline {
		p.Decision, p.Reason = "deny", "baseline_unverified"
		return p, nil
	}
	s.ConfigOK = validateRecoveryConfig(ctx, cfg.FastHTTPSBin, nil)
	if !s.ConfigOK {
		return p, nil
	}
	s.Now = time.Now()
	p.Decision, p.Reason = "deny", "recheck_failed"
	if !c.eligible(cfg, sample, s) {
		return p, nil
	}
	if !bothUnresponsive(ctx, cfg.HealthPort) || !c.stillHung(ctx, cfg, s) {
		return p, nil
	}
	claimed, err := st.claimHang(ctx, p, time.Now())
	if err != nil || !claimed {
		p.Decision, p.Reason = "wait", "cooldown"
		return p, err
	}
	// 先落盘再执行。若进程在此中断，新 Agent 只能验证结果，不能重放。
	outcome := "cancelled"
	if c.stillHung(ctx, cfg, s) && st.restartStillAuthorized(cfg) {
		call, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = requestHangRestart(call, s.Manager)
		cancel()
		outcome = "requested"
		if err != nil {
			outcome = "request_failed"
		}
	}
	p.setHangOutcome(outcome)
	return p, st.finishHang(p, "claimed", outcome, time.Now())
}

// 探测和持久化期间可能收到紧急暂停、撤权、端口变更或新维护窗口。
func (st *Store) restartStillAuthorized(cfg Config) bool {
	if blocked, _ := st.maintenanceBlockState(time.Now()); blocked {
		return false
	}
	current, err := cfg.automationConfig()
	return err == nil && current.AutoRestartHang && !current.EmergencyPaused && current.HealthPort == cfg.HealthPort
}
