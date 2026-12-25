package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAuditLifecycle(t *testing.T) {
	id := strings.Repeat("5", 32)
	dir := seedTask(t, "5xx_ratio", "sensitive-message", id, "", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"10.0.0.1:80","health":"unhealthy"},{"location_ids":[1],"address":"10.0.0.2:80","health":"healthy"}]},"commands":{"logs":{"token":"sensitive-token"}},"warnings":["sensitive-warning"]}`)
	if _, err := DiagnosePending(dir, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	st := mustStore(t, dir)
	defer st.Close()
	rows, err := st.db.Query("SELECT kind,payload_json FROM agent_audit WHERE task_id=? ORDER BY id", "t_"+id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind, raw string
		if err := rows.Scan(&kind, &raw); err != nil {
			t.Fatal(err)
		}
		if !json.Valid([]byte(raw)) || strings.Contains(raw, "sensitive-") {
			t.Fatal(raw)
		}
		if kind == "plan" && (!strings.Contains(raw, "10.0.0.1:80") || !strings.Contains(raw, "plan_hash")) {
			t.Fatal(raw)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(kinds, ",") != "event,context,diagnosis,plan,escalation" {
		t.Fatal(kinds)
	}
}

func TestAuditFailureRollsBackEvent(t *testing.T) {
	st := mustStore(t, t.TempDir())
	defer st.Close()
	if _, err := st.db.Exec(`CREATE TRIGGER stop_audit BEFORE INSERT ON agent_audit BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertEvent(lineEvent{Type: "5xx_ratio"}, strings.Repeat("e", 32), time.Now()); err == nil {
		t.Fatal("missing audit accepted")
	}
	if n, err := st.TaskCount(); err != nil || n != 0 {
		t.Fatalf("task count %d %v", n, err)
	}
}

func TestApprovalExpiry(t *testing.T) {
	id := strings.Repeat("8", 32)
	dir := seedTask(t, "5xx_ratio", "error", id, "", `{"runtime":{"upstreams":[{"location_ids":[1],"address":"a:80","health":"unhealthy"},{"location_ids":[1],"address":"b:80","health":"healthy"}]}}`)
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if _, err := DiagnosePending(dir, now, nil); err != nil {
		t.Fatal(err)
	}
	st := mustStore(t, dir)
	defer st.Close()
	var expires string
	if err := st.db.QueryRow("SELECT expires_at FROM agent_approval").Scan(&expires); err != nil || expires != "2026-12-20T00:30:00Z" {
		t.Fatal(expires, err)
	}
	for _, offset := range []time.Duration{29, 30, 31} {
		if _, err := DiagnosePending(dir, now.Add(offset*time.Minute), nil); err != nil {
			t.Fatal(err)
		}
		want := "WAITING_APPROVAL"
		if offset >= 30 {
			want = "WAITING_HUMAN"
		}
		if status, err := st.taskStatus("t_" + id); err != nil || status != want {
			t.Fatal(status, err)
		}
	}
	if count, err := st.AuditCount("expiration"); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestOldPendingApprovalAndClaimedActionSurviveExpiry(t *testing.T) {
	s := mustStore(t, t.TempDir())
	defer s.Close()
	if _, err := s.db.Exec(`INSERT INTO agent_approval(plan_id,status,expires_at) VALUES ('legacy','pending',NULL),('claimed','executing','2000-01-01T00:00:00Z'),('review','review','2000-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := s.expireApprovals(time.Now()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM agent_approval WHERE status='expired'").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
