package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAlertClockRollbackDoesNotSilenceQueue(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	target := "local:19091"

	// 模拟 NTP 回拨前曾发送过一条未来时间戳的告警，以及一条未来时间戳的 sending 记录。
	if _, err := st.db.Exec(`INSERT INTO agent_alert(target,incident,phase,kind,task_id,event_ms,status,attempts,next_ms,started_ms)
 VALUES (?,'future_sent','initial','unreachable','t_1',?,'sent',1,0,?),
        (?,'future_sending','initial','unreachable','t_2',?,'sending',1,0,?),
        (?,'current_inc','initial','unreachable','t_3',?,'pending',0,0,0)`,
		target, future.UnixMilli(), future.UnixMilli(),
		target, future.UnixMilli(), future.UnixMilli(),
		target, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	sink := &alertSink{channel: "local", target: target}
	// 第一步应把停留在未来时间戳的 sending 异常记录回收为 unknown，避免永久阻塞队列。
	if err := st.deliverAlert(t.Context(), sink, now); err != nil {
		t.Fatal(err)
	}
	var staleStatus string
	if err := st.db.QueryRow(`SELECT status FROM agent_alert WHERE incident='future_sending'`).Scan(&staleStatus); err != nil || staleStatus != "unknown" {
		t.Fatalf("future_sending status = %q err=%v", staleStatus, err)
	}

	// 第二步应能正常领取当前待发告警，不被 1 小时后的 future_sent 阻塞。
	a, err := st.claimAlert(t.Context(), target, now)
	if err != nil {
		t.Fatalf("claimAlert blocked by future started_ms: %v", err)
	}
	if a.incident != "current_inc" {
		t.Fatalf("incident = %q, want current_inc", a.incident)
	}
}

func TestHangCooldownClockRollback(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	d, s := recoveryFixture()
	p := planRecovery(d, s)
	p.DryRun = false

	// 先写入一条时间在 1 小时后的旧记录，模拟时钟回拨。
	if ok, err := st.claimHang(t.Context(), p, s.Now.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("claim future failed: ok=%v err=%v", ok, err)
	}
	// 当前时间的新事故不应被未来时间戳无限拉长冷却期。
	p.Incident = strings.Repeat("c", 32)
	if ok, err := st.claimHang(t.Context(), p, s.Now); err != nil || !ok {
		t.Fatalf("new hang wrongly blocked by clock rollback: ok=%v err=%v", ok, err)
	}
}

func TestCollectPendingCancelDoesNotSaveTruncatedContext(t *testing.T) {
	dir := t.TempDir()
	st := mustStore(t, dir)
	evID := strings.Repeat("a", 32)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	if _, err := st.InsertEvent(lineEvent{Type: "5xx_ratio", Severity: "error", Message: "spike", Time: now.Format(time.RFC3339)}, evID, now); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	_, err := CollectPending(dir, CollectOptions{
		RuntimeURL: "http://127.0.0.1:0/runtime",
		Now:        now,
		Ctx:        ctx,
		Run: func(c context.Context, name string, args ...string) ([]byte, error) {
			calls++
			cancel()
			return nil, context.Canceled
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want early stop at 1", calls)
	}
	st = mustStore(t, dir)
	defer st.Close()
	raw, err := st.ContextJSON("t_" + evID)
	if err != nil {
		t.Fatal(err)
	}
	if raw != "" {
		t.Fatalf("truncated context was saved on cancel: %s", raw)
	}
}

func TestStoreBeatFirstInsertLastSuccess(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	started := now.Add(-time.Minute).Format(time.RFC3339)

	// 无错误首次插入应记录 last_success_at。
	stOK := mustStore(t, t.TempDir())
	defer stOK.Close()
	if err := stOK.Beat(now, 10, started, "", ""); err != nil {
		t.Fatal(err)
	}
	var lastOK sql.NullString
	if err := stOK.db.QueryRow(`SELECT last_success_at FROM agent_heartbeat WHERE id = 1`).Scan(&lastOK); err != nil {
		t.Fatal(err)
	}
	if !lastOK.Valid || lastOK.String != now.Format(time.RFC3339) {
		t.Fatalf("ok beat last_success_at = %+v, want %s", lastOK, now.Format(time.RFC3339))
	}

	// 有错误首次插入不应写入 last_success_at。
	stErr := mustStore(t, t.TempDir())
	defer stErr.Close()
	if err := stErr.Beat(now, 10, started, "", "boom"); err != nil {
		t.Fatal(err)
	}
	var lastErr sql.NullString
	if err := stErr.db.QueryRow(`SELECT last_success_at FROM agent_heartbeat WHERE id = 1`).Scan(&lastErr); err != nil {
		t.Fatal(err)
	}
	if lastErr.Valid {
		t.Fatalf("error beat should leave last_success_at NULL, got %q", lastErr.String)
	}
}

func TestStorePruneOldRecords(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	old := now.Add(-45 * 24 * time.Hour)
	recent := now.Add(-24 * time.Hour)

	oldISO := old.Format(time.RFC3339)
	recentISO := recent.Format(time.RFC3339)
	if _, err := st.db.Exec(`INSERT INTO agent_task(task_id,event_id,status,attempts,context_json,created_at,updated_at) VALUES
 ('t_old_done','e1','COMPLETED',1,'{"big":"payload"}',?,?),
 ('t_old_open','e2','WAITING_HUMAN',1,'{"keep":"me"}',?,?),
 ('t_new_done','e3','COMPLETED',1,'{"recent":"keep"}',?,?)`,
		oldISO, oldISO, oldISO, oldISO, recentISO, recentISO); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO agent_alert(target,incident,phase,kind,task_id,event_ms,status) VALUES
 ('t','i1','initial','unreachable','t1',?,'sent'),
 ('t','i2','initial','unreachable','t2',?,'pending')`,
		old.UnixMilli(), old.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := st.pruneOldRecords(now); err != nil {
		t.Fatal(err)
	}
	for id, wantEmpty := range map[string]bool{"t_old_done": true, "t_old_open": false, "t_new_done": false} {
		raw, err := st.ContextJSON(id)
		if err != nil {
			t.Fatal(id, err)
		}
		if (raw == "") != wantEmpty {
			t.Fatalf("%s context=%q wantEmpty=%v", id, raw, wantEmpty)
		}
	}
	var alerts int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM agent_alert`).Scan(&alerts); err != nil || alerts != 1 {
		t.Fatalf("remaining alerts = %d err=%v, want 1", alerts, err)
	}
}

func TestConcurrentOpenStoreMigration(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := OpenStore(dir)
			if err != nil {
				errs <- err
				return
			}
			v, verr := st.SchemaVersion()
			_ = st.Close()
			if verr != nil {
				errs <- verr
				return
			}
			if v != 12 {
				errs <- errors.New("unexpected schema version")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent OpenStore failed: %v", err)
	}
}

func TestHangVerifyOpenAttemptWithoutIncident(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	d, s := recoveryFixture()
	p := planRecovery(d, s)
	p.DryRun = false
	p.Baseline = true
	if ok, err := st.claimHang(t.Context(), p, s.Now); err != nil || !ok {
		t.Fatal(err)
	}
	if err := st.finishHang(p, "claimed", "requested", s.Now); err != nil {
		t.Fatal(err)
	}
	// 模拟 Monitor 已越过单帧 EventRecovered，新帧不再携带 IncidentID。
	s.Incident = ""
	s.Now = s.Now.Add(2 * time.Second)
	d.At = s.Now
	s.Instance, s.Manager.Instance, s.Manager.PID = "202:99", "202:99", 202
	s.History = []Observation{
		{At: s.Now.Add(-time.Second), Instance: "202:99", Process: "alive", Collection: "ok", Probe: "healthy"},
		{At: s.Now, Instance: "202:99", Process: "alive", Collection: "ok", Probe: "healthy"},
	}
	out := RecoveryPlan{DryRun: false, Baseline: true, Unit: p.Unit, Manager: s.Manager}
	if err := st.verifyOpenHangAttempt(&out, d, s); err != nil {
		t.Fatal(err)
	}
	if out.Reason != "recovery_verified" {
		t.Fatalf("expected recovery_verified without IncidentID, got %+v", out)
	}
	var outcome string
	if err := st.db.QueryRow(`SELECT outcome FROM agent_hang_restart WHERE incident_id=?`, p.Incident).Scan(&outcome); err != nil || outcome != "verified" {
		t.Fatalf("db outcome = %q err=%v", outcome, err)
	}
}

func TestCertPollFailureThrottledOnSameStore(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	mon := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	failRunner := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return nil, errors.New("binary missing")
	}
	for i := range 3 {
		if _, err := st.pollCerts(t.Context(), mon, "missing", 30, failRunner, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := st.AuditCount("cert_list_failed"); err != nil || n != 1 {
		t.Fatalf("audits within 1h = %d err=%v, want 1", n, err)
	}
	// 超过 1 小时后再失败应再次记录。
	if _, err := st.pollCerts(t.Context(), mon, "missing", 30, failRunner, now.Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n, err := st.AuditCount("cert_list_failed"); err != nil || n != 2 {
		t.Fatalf("audits after 1h = %d err=%v, want 2", n, err)
	}
}

func TestHangVerifyOpenAttemptAcceptsEmptyPostRecoveryProbeAndClockRollback(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	d, s := recoveryFixture()
	p := planRecovery(d, s)
	p.DryRun = false
	p.Baseline = true
	if ok, err := st.claimHang(t.Context(), p, s.Now); err != nil || !ok {
		t.Fatal(err)
	}
	if err := st.finishHang(p, "claimed", "requested", s.Now); err != nil {
		t.Fatal(err)
	}
	// 真实 Monitor 跨过单帧 EventRecovered 后 obs.Probe 为 ""。
	s.Incident = ""
	s.Now = s.Now.Add(2 * time.Second)
	d.At = s.Now
	s.Instance, s.Manager.Instance, s.Manager.PID = "202:99", "202:99", 202
	s.History = []Observation{
		{At: s.Now.Add(-time.Second), Instance: "202:99", Process: "alive", Collection: "ok", Probe: ""},
		{At: s.Now, Instance: "202:99", Process: "alive", Collection: "ok", Probe: ""},
	}
	out := RecoveryPlan{DryRun: false, Baseline: true, Unit: p.Unit, Manager: s.Manager}
	if err := st.verifyOpenHangAttempt(&out, d, s); err != nil {
		t.Fatal(err)
	}
	if out.Reason != "recovery_verified" {
		t.Fatalf("expected recovery_verified with empty post-recovery probe, got %+v", out)
	}

	// 时钟回拨后，未来时间戳的未结案重启记录应被 expireHangAttempts 清理为 unconfirmed。
	futureP := p
	futureP.Incident = "inc-future-000001"
	futureAt := s.Now.Add(time.Hour)
	if ok, err := st.claimHang(t.Context(), futureP, futureAt); err != nil || !ok {
		t.Fatalf("claim future: ok=%v err=%v", ok, err)
	}
	if err := st.expireHangAttempts(s.Now); err != nil {
		t.Fatal(err)
	}
	var outcome string
	if err := st.db.QueryRow(`SELECT outcome FROM agent_hang_restart WHERE incident_id=?`, futureP.Incident).Scan(&outcome); err != nil || outcome != "unconfirmed" {
		t.Fatalf("future hang outcome = %q err=%v, want unconfirmed", outcome, err)
	}
}

func TestIndependentDiskLowAlertNotDroppedByUnreachableEvidence(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	st.alertTarget = "feishu:test"
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ev := lineEvent{
		Type:       "disk_low",
		Time:       now.Format(time.RFC3339Nano),
		IncidentID: "deadbeef00000001deadbeef00000001",
		Message:    "disk state low space",
		Evidence:   []byte(`{"incident_id":"feedface00000001feedface00000001","intent":"running"}`),
	}
	tx, err := st.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := queueAlert(tx, st.alertTarget, ev, "ev1", now); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM agent_alert WHERE incident='deadbeef00000001deadbeef00000001'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("disk_low alert count = %d err=%v, want 1", count, err)
	}
}
