package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"fast-https/config"
	"fast-https/modules/safe"
)

func TestControlRateLimitEndpointReadSetVerifyConflictClear(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FASTHTTPS_STATE_DIR", dir)
	if err := writeRenewToken(); err != nil {
		t.Fatal(err)
	}
	prevLimit := config.Current().Limit
	config.Current().Limit.Rate = 50
	config.Current().Limit.Burst = 20
	t.Cleanup(func() {
		config.Current().Limit = prevLimit
		_ = safe.ClearGlobalRateLimit("test_cleanup")
	})
	_ = safe.ClearGlobalRateLimit("test_init")

	srv := httptest.NewServer(http.HandlerFunc(serveControlRateLimit))
	defer srv.Close()
	t.Setenv("FASTHTTPS_CONTROL_URL", srv.URL)

	// 1. 读当前运行状态与能力矩阵
	st, code, err := fetchControlRateLimitState(context.Background())
	if err != nil || code != http.StatusOK || !st.OK {
		t.Fatalf("GET state failed: code=%d err=%v st=%+v", code, err, st)
	}
	if st.RateLimit.OverlayActive || st.RateLimit.Rate != 50 || st.RateLimit.Burst != 20 {
		t.Fatalf("unexpected initial rate limit: %+v", st.RateLimit)
	}
	var rateCap, connCap *ControlCapability
	for i := range st.Capabilities {
		switch st.Capabilities[i].Kind {
		case "global_rate_limit":
			rateCap = &st.Capabilities[i]
		case "max_connections":
			connCap = &st.Capabilities[i]
		}
	}
	if rateCap == nil || rateCap.Mode != "controllable" || !rateCap.Revocable {
		t.Fatalf("global_rate_limit capability unexpected: %+v", rateCap)
	}
	if connCap == nil || connCap.Mode != "advisory_only" || connCap.Mutable {
		t.Fatalf("max_connections must stay advisory_only: %+v", connCap)
	}

	// 2. 受控写入（绑定实例、代次与原值）
	gen := st.Server.ConfigGeneration
	expRate, expBurst := 50, 20
	expOv := false
	setResp, code, err := postControlRateLimit(context.Background(), ControlRateLimitRequest{
		Action:                   "set",
		Rate:                     12,
		Burst:                    6,
		Owner:                    "adj:rec_1",
		RequestID:                "adjust:apply:rec_1",
		ExpectedPID:              st.Server.PID,
		ExpectedStartedAt:        st.Server.StartedAt,
		ExpectedConfigGeneration: &gen,
		ExpectedRate:             &expRate,
		ExpectedBurst:            &expBurst,
		ExpectedOverlayActive:    &expOv,
	})
	if err != nil || code != http.StatusOK || !setResp.RateLimit.OverlayActive || setResp.RateLimit.Rate != 12 || setResp.RateLimit.Burst != 6 {
		t.Fatalf("POST set failed: code=%d err=%v resp=%+v", code, err, setResp)
	}

	// 3. 同一 request_id 幂等重放不会冲突也不会重复写入
	dupResp, code, err := postControlRateLimit(context.Background(), ControlRateLimitRequest{
		Action:    "set",
		Rate:      12,
		Burst:     6,
		Owner:     "adj:rec_1",
		RequestID: "adjust:apply:rec_1",
	})
	if err != nil || code != http.StatusOK || !dupResp.Idempotent {
		t.Fatalf("idempotent replay failed: code=%d err=%v resp=%+v", code, err, dupResp)
	}

	// 4. 模拟管理员改值后，按原所有者撤销必须返回 409 且保留管理员新值
	if err := safe.SetGlobalRateLimit(30, 15); err != nil {
		t.Fatal(err)
	}
	appliedRate, appliedBurst := 12, 6
	ovTrue := true
	conflictResp, code, err := postControlRateLimit(context.Background(), ControlRateLimitRequest{
		Action:                "clear",
		Owner:                 "adj:rec_1",
		RequestID:             "adjust:revoke:rec_1_conflict",
		ExpectedRate:          &appliedRate,
		ExpectedBurst:         &appliedBurst,
		ExpectedOverlayActive: &ovTrue,
		ExpectedOwner:         "adj:rec_1",
		RequireOwnerMatch:     true,
	})
	if err == nil || code != http.StatusConflict || conflictResp.Code != "ADMIN_MODIFIED_VALUE" {
		t.Fatalf("expected 409 ADMIN_MODIFIED_VALUE, got code=%d err=%v resp=%+v", code, err, conflictResp)
	}
	if cur := safe.GetGlobalRateLimitControl(); cur.Rate != 30 || cur.Burst != 15 {
		t.Fatalf("admin value must be preserved, got %+v", cur)
	}

	// 5. 恢复受控所有者并正常撤销 -> 恢复磁盘配置继承 50/20
	if err := safe.SetGlobalRateLimitOwned(12, 6, "adj:rec_1"); err != nil {
		t.Fatal(err)
	}
	clearResp, code, err := postControlRateLimit(context.Background(), ControlRateLimitRequest{
		Action:                "clear",
		Owner:                 "adj:rec_1",
		RequestID:             "adjust:revoke:rec_1",
		ExpectedRate:          &appliedRate,
		ExpectedBurst:         &appliedBurst,
		ExpectedOverlayActive: &ovTrue,
		ExpectedOwner:         "adj:rec_1",
		RequireOwnerMatch:     true,
	})
	if err != nil || code != http.StatusOK || clearResp.RateLimit.OverlayActive || clearResp.RateLimit.Rate != 50 || clearResp.RateLimit.Burst != 20 {
		t.Fatalf("clear failed: code=%d err=%v resp=%+v", code, err, clearResp)
	}

	// 6. 未认证请求返回 401 时不得泄露运行态 Server/RateLimit/Capabilities
	unauthResp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("unauth GET failed: %v", err)
	}
	defer unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", unauthResp.StatusCode)
	}
	var leaked ControlStateResponse
	if err := json.NewDecoder(unauthResp.Body).Decode(&leaked); err != nil {
		t.Fatalf("decode 401 body: %v", err)
	}
	if leaked.Server.PID != 0 || leaked.RateLimit.Rate != 0 || len(leaked.Capabilities) != 0 {
		t.Fatalf("401 response leaked live state: %+v", leaked)
	}
}
