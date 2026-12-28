package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"fast-https/cmd/internal/cli"
	"fast-https/infra/logging"
	"fast-https/management/operation"
	"fast-https/modules/safe"
	"fast-https/runtime/metrics"
)

const (
	controlRateLimitMaxRate  = 100000
	controlRateLimitMaxBurst = 100000
	controlRateLimitCmdID    = "control.rate_limit"
)

var controlRateMu sync.Mutex

// ControlCapability 记录某类资源调节的可控能力矩阵（9E.2：缺任一步则保持建议模式）。
type ControlCapability struct {
	Kind        string `json:"kind"`
	Mode        string `json:"mode"` // controllable | advisory_only
	Scope       string `json:"scope"`
	Unit        string `json:"unit,omitempty"`
	Readable    bool   `json:"readable"`
	Previewable bool   `json:"previewable"`
	Mutable     bool   `json:"mutable"`
	Verifiable  bool   `json:"verifiable"`
	Revocable   bool   `json:"revocable"`
	Reason      string `json:"reason,omitempty"`
}

// ControlServerIdentity 是受控实例的运行标识。
type ControlServerIdentity struct {
	PID              int    `json:"pid"`
	StartedAt        string `json:"started_at"`
	ConfigGeneration uint64 `json:"config_generation"`
	Version          string `json:"version,omitempty"`
	State            string `json:"state"`
}

// ControlStateResponse 是 GET/POST /control/rate-limit 的响应体。
type ControlStateResponse struct {
	OK           bool                       `json:"ok"`
	Code         string                     `json:"code,omitempty"`
	Message      string                     `json:"message,omitempty"`
	Idempotent   bool                       `json:"idempotent,omitempty"`
	OperationID  string                     `json:"operation_id,omitempty"`
	Server       ControlServerIdentity      `json:"server"`
	RateLimit    safe.RateLimitControlState `json:"rate_limit"`
	Connections  metrics.ConnectionsInfo    `json:"connections"`
	Capabilities []ControlCapability        `json:"capabilities"`
}

// ControlRateLimitRequest 是 POST /control/rate-limit 的受限控制请求。
type ControlRateLimitRequest struct {
	Action                   string  `json:"action"` // set | clear
	Rate                     int     `json:"rate,omitempty"`
	Burst                    int     `json:"burst,omitempty"`
	Owner                    string  `json:"owner,omitempty"`
	RequestID                string  `json:"request_id"`
	ExpectedPID              int     `json:"expected_pid,omitempty"`
	ExpectedStartedAt        string  `json:"expected_started_at,omitempty"`
	ExpectedConfigGeneration *uint64 `json:"expected_config_generation,omitempty"`
	ExpectedRate             *int    `json:"expected_rate,omitempty"`
	ExpectedBurst            *int    `json:"expected_burst,omitempty"`
	ExpectedOverlayActive    *bool   `json:"expected_overlay_active,omitempty"`
	ExpectedOwner            string  `json:"expected_owner,omitempty"`
	RequireOwnerMatch        bool    `json:"require_owner_match,omitempty"`
}

// DefaultControlCapabilities 返回 9E.2 核实后的能力矩阵。
func DefaultControlCapabilities() []ControlCapability {
	return []ControlCapability{
		{
			Kind:        "global_rate_limit",
			Mode:        "controllable",
			Scope:       "global_per_ip",
			Unit:        "req/s per IP + burst",
			Readable:    true,
			Previewable: true,
			Mutable:     true,
			Verifiable:  true,
			Revocable:   true,
			Reason:      "已通过运行中实例 /control/rate-limit 校验读取、预览、写入、复查与撤销（恢复磁盘配置继承）",
		},
		{
			Kind:        "max_connections",
			Mode:        "advisory_only",
			Scope:       "instance",
			Unit:        "connections",
			Readable:    true,
			Previewable: false,
			Mutable:     false,
			Verifiable:  false,
			Revocable:   false,
			Reason:      "当前数据面未提供运行时连接数上限与既有连接处置控制入口，保持只读建议模式",
		},
		{
			Kind:        "memory_growth",
			Mode:        "advisory_only",
			Scope:       "instance",
			Readable:    true,
			Previewable: false,
			Mutable:     false,
			Verifiable:  false,
			Revocable:   false,
			Reason:      "仅引导查看内存趋势曲线与缓存配置，不执行自动清理",
		},
		{
			Kind:        "disk_low",
			Mode:        "advisory_only",
			Scope:       "volume",
			Readable:    true,
			Previewable: false,
			Mutable:     false,
			Verifiable:  false,
			Revocable:   false,
			Reason:      "仅定位受影响卷与日志/缓存入口，严禁自动删除文件",
		},
	}
}

func currentControlResponse(ok bool, code, message string) ControlStateResponse {
	snap := metrics.TakeSnapshot()
	return ControlStateResponse{
		OK:      ok,
		Code:    code,
		Message: message,
		Server: ControlServerIdentity{
			PID:              snap.Server.PID,
			StartedAt:        snap.Server.StartedAt,
			ConfigGeneration: snap.Server.ConfigGeneration,
			Version:          snap.Server.Version,
			State:            snap.Server.State,
		},
		RateLimit:    safe.GetGlobalRateLimitControl(),
		Connections:  snap.Connections,
		Capabilities: DefaultControlCapabilities(),
	}
}

func writeControlJSON(w http.ResponseWriter, status int, body ControlStateResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func serveControlRateLimit(w http.ResponseWriter, r *http.Request) {
	if !loopbackPeer(r.RemoteAddr) {
		writeControlJSON(w, http.StatusForbidden, ControlStateResponse{
			OK:      false,
			Code:    "FORBIDDEN",
			Message: "control request must come from loopback",
		})
		return
	}
	token, err := readRenewToken()
	if err != nil || !bearerOK(r.Header.Get("Authorization"), token) {
		writeControlJSON(w, http.StatusUnauthorized, ControlStateResponse{
			OK:      false,
			Code:    "UNAUTHORIZED",
			Message: "control bearer token rejected",
		})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeControlJSON(w, http.StatusOK, currentControlResponse(true, "", ""))
		return
	case http.MethodPost:
	default:
		http.NotFound(w, r)
		return
	}

	var req ControlRateLimitRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req); err != nil {
		writeControlJSON(w, http.StatusBadRequest, currentControlResponse(false, "BAD_REQUEST", "invalid control JSON payload"))
		return
	}
	req.Action = strings.TrimSpace(req.Action)
	req.RequestID = strings.TrimSpace(req.RequestID)
	req.Owner = strings.TrimSpace(req.Owner)
	if req.RequestID == "" {
		writeControlJSON(w, http.StatusBadRequest, currentControlResponse(false, "BAD_REQUEST", "request_id is required"))
		return
	}
	switch req.Action {
	case "set":
		if req.Rate < 1 || req.Rate > controlRateLimitMaxRate || req.Burst < 1 || req.Burst > controlRateLimitMaxBurst {
			writeControlJSON(w, http.StatusBadRequest, currentControlResponse(false, "OUT_OF_RANGE", fmt.Sprintf("rate and burst must be within 1..%d", controlRateLimitMaxRate)))
			return
		}
	case "clear":
	default:
		writeControlJSON(w, http.StatusBadRequest, currentControlResponse(false, "UNSUPPORTED_ACTION", "only set and clear actions are allowed"))
		return
	}

	controlRateMu.Lock()
	defer controlRateMu.Unlock()

	store := operation.Store{Dir: cli.StateDir()}
	args := map[string]string{
		"action": req.Action,
		"rate":   strconv.Itoa(req.Rate),
		"burst":  strconv.Itoa(req.Burst),
		"owner":  req.Owner,
	}
	rec, err := store.Begin(operation.BeginInput{
		RequestID: req.RequestID,
		Command:   controlRateLimitCmdID,
		Args:      args,
		Phase:     "started",
	})
	if err != nil {
		if errors.Is(err, operation.ErrRequestIDConflict) {
			writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "REQUEST_ID_CONFLICT", "request_id already used with different arguments"))
			return
		}
		writeControlJSON(w, http.StatusInternalServerError, currentControlResponse(false, "OPERATION_BEGIN_FAILED", err.Error()))
		return
	}
	if rec.Status == operation.StatusSucceeded {
		resp := currentControlResponse(true, "", "")
		resp.Idempotent = true
		resp.OperationID = rec.ID
		writeControlJSON(w, http.StatusOK, resp)
		return
	}

	snap := metrics.TakeSnapshot()
	cur := safe.GetGlobalRateLimitControl()

	// 9E.2/9E.3: 实例、配置代次与并发原值校验，冲突时绝不写入。
	if req.ExpectedPID > 0 && snap.Server.PID != req.ExpectedPID {
		_, _ = store.Finish(rec, operation.StatusFailed, "conflict", nil, &operation.ErrorBody{Code: "INSTANCE_CHANGED", Message: "server PID changed"})
		writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "INSTANCE_CHANGED", "server PID differs from expected instance"))
		return
	}
	if req.ExpectedStartedAt != "" && snap.Server.StartedAt != req.ExpectedStartedAt {
		_, _ = store.Finish(rec, operation.StatusFailed, "conflict", nil, &operation.ErrorBody{Code: "INSTANCE_CHANGED", Message: "server started_at changed"})
		writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "INSTANCE_CHANGED", "server started_at differs from expected instance"))
		return
	}
	if req.ExpectedConfigGeneration != nil && snap.Server.ConfigGeneration != *req.ExpectedConfigGeneration {
		_, _ = store.Finish(rec, operation.StatusFailed, "conflict", nil, &operation.ErrorBody{Code: "CONFIG_GENERATION_CHANGED", Message: "config generation changed"})
		writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "CONFIG_GENERATION_CHANGED", "server config_generation differs from expected version"))
		return
	}
	if req.ExpectedOverlayActive != nil && cur.OverlayActive != *req.ExpectedOverlayActive {
		_, _ = store.Finish(rec, operation.StatusFailed, "conflict", nil, &operation.ErrorBody{Code: "VALUE_CHANGED", Message: "overlay state changed concurrently"})
		writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "VALUE_CHANGED", "rate limit overlay state differs from expected"))
		return
	}
	if req.ExpectedRate != nil && cur.Rate != *req.ExpectedRate {
		_, _ = store.Finish(rec, operation.StatusFailed, "conflict", nil, &operation.ErrorBody{Code: "ADMIN_MODIFIED_VALUE", Message: "rate limit modified concurrently"})
		writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "ADMIN_MODIFIED_VALUE", "current rate differs from expected value"))
		return
	}
	if req.ExpectedBurst != nil && cur.Burst != *req.ExpectedBurst {
		_, _ = store.Finish(rec, operation.StatusFailed, "conflict", nil, &operation.ErrorBody{Code: "ADMIN_MODIFIED_VALUE", Message: "burst modified concurrently"})
		writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "ADMIN_MODIFIED_VALUE", "current burst differs from expected value"))
		return
	}
	if req.RequireOwnerMatch && cur.Owner != strings.TrimSpace(req.ExpectedOwner) {
		_, _ = store.Finish(rec, operation.StatusFailed, "conflict", nil, &operation.ErrorBody{Code: "ADMIN_MODIFIED_VALUE", Message: "rate limit owner mismatch"})
		writeControlJSON(w, http.StatusConflict, currentControlResponse(false, "ADMIN_MODIFIED_VALUE", "rate limit owner differs from expected owner; preserving current value"))
		return
	}

	var applyErr error
	if req.Action == "set" {
		applyErr = safe.SetGlobalRateLimitOwned(req.Rate, req.Burst, req.Owner)
	} else {
		applyErr = safe.ClearGlobalRateLimit(req.Owner)
	}
	if applyErr != nil {
		_, _ = store.Finish(rec, operation.StatusFailed, "failed", nil, &operation.ErrorBody{Code: "APPLY_FAILED", Message: applyErr.Error()})
		writeControlJSON(w, http.StatusInternalServerError, currentControlResponse(false, "APPLY_FAILED", applyErr.Error()))
		return
	}

	after := safe.GetGlobalRateLimitControl()
	_, _ = store.Finish(rec, operation.StatusSucceeded, "committed", map[string]any{
		"action":         req.Action,
		"rate":           after.Rate,
		"burst":          after.Burst,
		"overlay_active": after.OverlayActive,
		"owner":          after.Owner,
	}, nil)
	logging.ConsoleLog.Info().Msgf("control rate-limit %s rate=%d burst=%d overlay=%t owner=%s",
		req.Action, after.Rate, after.Burst, after.OverlayActive, after.Owner)

	resp := currentControlResponse(true, "", "")
	resp.OperationID = rec.ID
	writeControlJSON(w, http.StatusOK, resp)
}

func controlRateLimitURL() string {
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_CONTROL_URL")); v != "" {
		return v
	}
	return "http://" + renewListenAddr + "/control/rate-limit"
}

func fetchControlRateLimitState(ctx context.Context) (ControlStateResponse, int, error) {
	token, err := readRenewToken()
	if err != nil {
		return ControlStateResponse{}, 0, fmt.Errorf("control token unavailable: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, controlRateLimitURL(), nil)
	if err != nil {
		return ControlStateResponse{}, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return ControlStateResponse{}, 0, err
	}
	defer resp.Body.Close()
	var out ControlStateResponse
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32769))
	if err != nil {
		return out, resp.StatusCode, err
	}
	if len(raw) > 32768 {
		return out, resp.StatusCode, errors.New("control response too large")
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return out, resp.StatusCode, fmt.Errorf("control endpoint HTTP %d (%s): %s", resp.StatusCode, out.Code, out.Message)
	}
	// 代次 0 和不限流都是合法值，缺字段时不能按零值签发或复核计划。
	var fields struct {
		Server struct {
			Generation *uint64 `json:"config_generation"`
		} `json:"server"`
		Limit struct {
			Rate    *int  `json:"rate"`
			Burst   *int  `json:"burst"`
			Overlay *bool `json:"overlay_active"`
		} `json:"rate_limit"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil || fields.Server.Generation == nil ||
		fields.Limit.Rate == nil || fields.Limit.Burst == nil || fields.Limit.Overlay == nil {
		return ControlStateResponse{}, resp.StatusCode, errors.New("incomplete control state")
	}
	return out, resp.StatusCode, nil
}

func postControlRateLimit(ctx context.Context, body ControlRateLimitRequest) (ControlStateResponse, int, error) {
	token, err := readRenewToken()
	if err != nil {
		return ControlStateResponse{}, 0, fmt.Errorf("control token unavailable: %w", err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return ControlStateResponse{}, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, controlRateLimitURL(), bytes.NewReader(raw))
	if err != nil {
		return ControlStateResponse{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return ControlStateResponse{}, 0, err
	}
	defer resp.Body.Close()
	var out ControlStateResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32768)).Decode(&out); err != nil {
		return ControlStateResponse{}, resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return out, resp.StatusCode, fmt.Errorf("control endpoint HTTP %d (%s): %s", resp.StatusCode, out.Code, out.Message)
	}
	return out, resp.StatusCode, nil
}
