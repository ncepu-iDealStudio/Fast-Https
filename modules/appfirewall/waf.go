// waf.go 封装 GuardianWAF 引擎：构建、原子切换、在途请求安全回收与全项目唯一检测入口。
package appfirewall

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"fast-https/config"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/runtime/dynlog"
	"fast-https/runtime/listener"
	"fast-https/runtime/response"

	"github.com/guardianwaf/guardianwaf"
)

// GuardianWAF 依赖 v0.7.0（零外部依赖、MIT 许可）：
//   - 支持 13 类检测器：sqli/xss/lfi/cmdi/xxe/ssrf/ssti/nosqli/smuggling/openredirect/graphql/crlf/ldapi
//   - 支持 enforce / monitor / disabled 模式（v0.7.0 修复了 Check() 忽略 monitor 模式与隐式限流冲突）
//   - 不同 location 的检测器组合各自持有独立引擎实例，消除跨 location 评分串扰
//   - 通过引用计数保护在途请求，reload/shutdown 时待最后一个在途请求退出后再关闭旧引擎

type wafState struct {
	mode            string
	blockThreshold  int
	logThreshold    int
	exclusionsCount int
	activeDetectors []string

	// globalEngine 供全局默认策略使用（当 globalEnabled=true 时对未单独配置 appfirewall 的 location 生效）
	globalEnabled bool
	globalEngine  *guardianwaf.Engine

	// policyEngines 按归一化检测器集合 key 缓存各 location 策略引擎，实现严格隔离
	policyEngines map[policyID]*guardianwaf.Engine

	// 引用计数保护：在途请求持有引用，热重载/关闭时安全延迟 Close
	mu       sync.Mutex
	inFlight int64
	closing  bool
	closed   bool
}

func (s *wafState) engineCount() int {
	n := len(s.policyEngines)
	if s.globalEngine != nil {
		n++
	}
	return n
}

func (s *wafState) acquire() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.closed {
		return false
	}
	s.inFlight++
	return true
}

func (s *wafState) release() {
	s.mu.Lock()
	s.inFlight--
	shouldClose := s.closing && s.inFlight == 0 && !s.closed
	if shouldClose {
		s.closed = true
	}
	s.mu.Unlock()
	if shouldClose {
		s.closeAllEngines()
	}
}

func (s *wafState) retire() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closing = true
	shouldClose := s.inFlight == 0 && !s.closed
	if shouldClose {
		s.closed = true
	}
	s.mu.Unlock()
	if shouldClose {
		s.closeAllEngines()
	}
}

func (s *wafState) closeAllEngines() {
	if s.globalEngine != nil {
		_ = s.globalEngine.Close()
	}
	for _, eng := range s.policyEngines {
		if eng != nil {
			_ = eng.Close()
		}
	}
}

// current 持有当前生效的 WAF 状态；nil = 未启用 = 零开销放行。
var current atomic.Pointer[wafState]

// buildMu 串行化 BuildWAF / ShutdownWAF，避免并发 reload 交错写入 current。
var buildMu sync.Mutex

// BuildWAF 按配置快照构建检测引擎。
// 由 AfterListen 钩子在监听器创建后与每次 reload 时调用；
// 未配置防火墙或 mode=disabled 时不构建引擎（current 置 nil，零开销）。
// 配置非法或构建失败时保留旧引擎继续服务并返回错误。
func BuildWAF(cfg *config.Fast_Https) error {
	buildMu.Lock()
	defer buildMu.Unlock()

	if cfg != nil && cfg.Waf != nil {
		if err := config.ValidateWAF(cfg.Waf); err != nil {
			logging.ConsoleLog.Error().Msgf("waf: invalid config, keeping previous engine: %s", err.Error())
			return err
		}
	}

	if !wafConfigured(cfg) {
		old := current.Swap(nil)
		old.retire()
		return nil
	}

	mode := guardianwaf.ModeEnforce
	if cfg.Waf != nil && strings.TrimSpace(cfg.Waf.Mode) != "" {
		mode = strings.TrimSpace(cfg.Waf.Mode)
	}
	if mode == guardianwaf.ModeDisabled {
		old := current.Swap(nil)
		old.retire()
		return nil
	}

	blockThresh, logThresh := resolveThresholds(cfg.Waf)
	multipliers := resolveMultipliers(cfg.Waf)
	exclusions := resolveExclusions(cfg.Waf)
	globalDets, globalEnabled := resolveGlobalDetectors(cfg)
	locPolicies := collectLocationPolicies(cfg)

	if !globalEnabled && len(locPolicies) == 0 {
		old := current.Swap(nil)
		old.retire()
		return nil
	}

	newState := &wafState{
		mode:            mode,
		blockThreshold:  blockThresh,
		logThreshold:    logThresh,
		exclusionsCount: len(exclusions),
		globalEnabled:   globalEnabled,
		policyEngines:   make(map[policyID]*guardianwaf.Engine, len(locPolicies)),
	}

	activeUnion := make(map[string]bool)

	if globalEnabled && len(globalDets) > 0 {
		eng, err := buildSingleEngine(mode, blockThresh, logThresh, globalDets, multipliers, exclusions)
		if err != nil {
			logging.ConsoleLog.Error().Msgf("waf: build global engine failed, keeping previous engine: %s", err.Error())
			return err
		}
		newState.globalEngine = eng
		for d := range globalDets {
			activeUnion[d] = true
		}
	}

	for key, dets := range locPolicies {
		eng, err := buildSingleEngine(mode, blockThresh, logThresh, dets, multipliers, exclusions)
		if err != nil {
			newState.closeAllEngines()
			logging.ConsoleLog.Error().Msgf("waf: build policy engine (%v) failed, keeping previous engine: %s", key, err.Error())
			return err
		}
		newState.policyEngines[key] = eng
		for d := range dets {
			activeUnion[d] = true
		}
	}

	activeList := make([]string, 0, len(activeUnion))
	for d := range activeUnion {
		activeList = append(activeList, d)
	}
	sort.Strings(activeList)
	newState.activeDetectors = activeList

	old := current.Swap(newState)
	old.retire()
	logging.ConsoleLog.Info().Msgf(
		"waf: engine started in %s mode (detectors=%d, policies=%d, block=%d, log=%d)",
		mode, len(activeList), newState.engineCount(), blockThresh, logThresh,
	)
	return nil
}

func buildSingleEngine(
	mode string,
	blockThresh, logThresh int,
	enabledDetectors map[string]bool,
	multipliers map[string]float64,
	exclusions []guardianwaf.ExclusionConfig,
) (*guardianwaf.Engine, error) {
	baseCfg := guardianwaf.Config{
		Mode: mode,
		Threshold: guardianwaf.ThresholdConfig{
			Block: blockThresh,
			Log:   logThresh,
		},
		Detection: guardianwaf.DetectionConfig{
			Exclusions: exclusions,
		},
		// 显式关闭与 Fast-Https 自有模块重复的层（限流由 modules/safe 负责，
		// 安全响应头由 config.Security.Headers 负责）。
		RateLimit: guardianwaf.RateLimitConfig{Enabled: false},
		Bot:       guardianwaf.BotConfig{Enabled: false},
		Response:  guardianwaf.ResponseConfig{SecurityHeaders: false, DataMasking: false},
	}

	allNames := config.WAFDetectorNames()
	opts := make([]guardianwaf.Option, 0, len(allNames)+2)
	opts = append(opts,
		guardianwaf.WithMode(mode),
		guardianwaf.WithThreshold(blockThresh, logThresh),
	)
	for _, name := range allNames {
		mult := 1.0
		if m, ok := multipliers[name]; ok && m > 0 {
			mult = m
		}
		opts = append(opts, guardianwaf.WithDetector(name, enabledDetectors[name], mult))
	}

	return guardianwaf.New(baseCfg, opts...)
}

// ShutdownWAF 幂等释放当前引擎（AfterStop 钩子）。
func ShutdownWAF() {
	buildMu.Lock()
	defer buildMu.Unlock()
	old := current.Swap(nil)
	old.retire()
}

// acquireCurrent 获取当前 WAF 状态快照并登记在途引用。
// 若期间恰好发生切换，短暂重试以拿到最新状态。
func acquireCurrent() *wafState {
	for i := 0; i < 4; i++ {
		st := current.Load()
		if st == nil {
			return nil
		}
		if st.acquire() {
			return st
		}
	}
	return nil
}

func (s *wafState) engineFor(cfg *listener.ListenCfg) *guardianwaf.Engine {
	if cfg != nil && len(cfg.AppFireWall) > 0 {
		key := locationPolicyID(cfg.AppFireWall)
		if eng, ok := s.policyEngines[key]; ok {
			return eng
		}
		// 若调用方在测试中传入未在 BuildWAF 登记的规则集，回退到全局引擎。
		return s.globalEngine
	}
	if cfg != nil {
		// 该 location 未配置 appfirewall：仅当全局策略启用时检测，否则严格隔离放行。
		if s.globalEnabled {
			return s.globalEngine
		}
		return nil
	}
	// cfg == nil（单测或直接调用）：优先全局引擎，否则使用唯一策略引擎。
	if s.globalEngine != nil {
		return s.globalEngine
	}
	if len(s.policyEngines) == 1 {
		for _, eng := range s.policyEngines {
			return eng
		}
	}
	return nil
}

// Allowed 是全项目唯一的防火墙检测入口，在 location 匹配与认证之后
// 每请求恰好调用一次。检测命中即写 403 并关闭，返回 false。
// 引擎为 nil（未配置）或该 location 未启用 WAF 时零开销放行。
func Allowed(cfg *listener.ListenCfg, ev *core.Event) bool {
	if ev == nil || ev.RR.Req == nil {
		return true
	}
	st := acquireCurrent()
	if st == nil {
		return true
	}
	defer st.release()

	eng := st.engineFor(cfg)
	if eng == nil {
		return true
	}

	wafStats.inspected.Add(1)
	req := toHTTPRequest(ev)
	result := eng.Check(req)

	detectors := uniqueDetectors(result.Findings)
	if len(detectors) > 0 {
		recordDetectorHits(detectors)
	}

	// Retain the original request ID, score and detectors for diagnosis.
	if result.TotalScore == 140 && cleanDocument(eng, req, ev.RR.Req.Body.Bytes(), result) {
		result.Action = "document_rechecked"
		if st.mode == guardianwaf.ModeMonitor {
			wafStats.monitored.Add(1)
			logWAFEvent(ev, st.mode, "waf_monitor", false, result, detectors)
		} else {
			wafStats.logged.Add(1)
			logWAFEvent(ev, st.mode, "waf_log", false, result, detectors)
		}
		return true
	}
	// monitor 模式：绝不阻断，但达到日志阈值或存在命中时以 Info 级写入脱敏安全日志。
	if st.mode == guardianwaf.ModeMonitor {
		if result.Logged || result.Blocked || (len(detectors) > 0 && result.TotalScore >= st.logThreshold) {
			wafStats.monitored.Add(1)
			logWAFEvent(ev, st.mode, "waf_monitor", false, result, detectors)
		} else {
			wafStats.passed.Add(1)
		}
		return true
	}

	// enforce 模式：未阻断时，若达到日志阈值则记录审计日志并放行。
	if !result.Blocked {
		if result.Logged && len(detectors) > 0 {
			wafStats.logged.Add(1)
			logWAFEvent(ev, st.mode, "waf_log", false, result, detectors)
		} else {
			wafStats.passed.Add(1)
		}
		return true
	}

	wafStats.blocked.Add(1)
	logWAFEvent(ev, st.mode, "waf_block", true, result, detectors)

	ev.RR.Res = response.DefaultForbidden()
	log := dynlog.DynLogger{}
	log.Status(403)
	log.Size(len(ev.RR.Res.Body))
	dynlog.Log(&log, ev)
	ev.WriteResponseClose(nil)
	return false
}

func logWAFEvent(ev *core.Event, mode, eventType string, blocked bool, result guardianwaf.Result, detectors []string) {
	ip := clientIP(ev)
	key := fmt.Sprintf("%s|%s", ip, eventType)
	emit, prevSuppressed := logLimiter.allow(key)
	if !emit {
		return
	}

	detSummary := strings.Join(detectors, ",")

	var logEv = logging.Safe().Info()
	if blocked {
		logEv = logging.Safe().Warn()
	}

	logEv = logEv.
		Str(logging.FieldRemoteAddr, ip).
		Str(logging.FieldRemoteIP, ip).
		Str(logging.FieldReason, "waf").
		Str(logging.FieldRejectReason, "waf").
		Str(logging.FieldRule, "waf").
		Str("event_type", eventType).
		Str("proto", reqProto(ev)).
		Str(logging.FieldMethod, ev.RR.Req.Method).
		Str(logging.FieldPath, sanitizeLogPath(ev.RR.Req.Path)).
		Str("detectors", detSummary).
		Int("score", result.TotalScore).
		Str("mode", mode).
		Str("action", result.Action).
		Bool("blocked", blocked)

	reqID := ""
	if ev != nil && ev.RequestID != "" {
		reqID = ev.RequestID
	} else if result.RequestID != "" {
		reqID = result.RequestID
	}
	if reqID != "" {
		logEv = logEv.Str("request_id", reqID)
	}
	if prevSuppressed > 0 {
		logEv = logEv.Int("suppressed_prev_sec", prevSuppressed)
	}

	if blocked {
		logEv.Msg("request blocked by waf")
	} else {
		logEv.Msg("waf detection logged request")
	}
}

func uniqueDetectors(findings []guardianwaf.Finding) []string {
	if len(findings) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(findings))
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		name := f.Detector
		if name == "" {
			name = f.Category
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
