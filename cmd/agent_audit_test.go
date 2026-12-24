package cmd

import (
	"database/sql"
	"fast-https/management/agentview"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentAuditCommands(t *testing.T) {
	path, args := setupApprovalTransactionTest(t)
	if out, _, code := runCLI(t, args...); code != 0 {
		t.Fatal(out)
	}
	out, _, code := runCLI(t, "agent", "audit", "--event-id", "tx", "--resource", "10.0.0.1:8080", "--action", "drain", "--json")
	if code != 0 || !strings.Contains(out, "operation_id") || !strings.Contains(out, "COMPLETED") || !strings.Contains(out, "verification") {
		t.Fatal(out)
	}
	if out, _, code = runCLI(t, "agent", "audit", "--event-id", "tx", "--since", "2100-01-01T00:00:00Z", "--json"); code != 0 || !strings.Contains(out, `"records":[]`) {
		t.Fatal(out)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES ('2026-11-12T00:00:00Z','t1','diagnosis','secret-in-legacy-log'),('2026-11-12T01:00:00Z','t1','model_call','{"provider":"local","token":"secret-in-new-log"}')`); err != nil {
		t.Fatal(err)
	}
	out, _, code = runCLI(t, "agent", "audit", "--task-id", "t1", "--limit", "2", "--json")
	if code != 0 || strings.Contains(out, "secret-in-") || !strings.Contains(out, "local") {
		t.Fatal(out)
	}
	for _, bad := range [][]string{{"--limit", "0"}, {"--since", "bad"}, {"--since", "2026-02-01T00:00:00Z", "--until", "2026-01-01T00:00:00Z"}} {
		if _, _, code := runCLI(t, append([]string{"agent", "audit", "--json"}, bad...)...); code == 0 {
			t.Fatal(bad)
		}
	}
}
func TestAgentAuditReadOnlyMissing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(agentview.EnvDir, dir)
	for _, command := range []string{"audit", "escalations"} {
		if out, _, code := runCLI(t, "agent", command, "--json"); code != 0 {
			t.Fatal(out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "agent.db")); !os.IsNotExist(err) {
		t.Fatal("created database")
	}
}

func TestEscalationResolution(t *testing.T) {
	path, _ := setupApprovalTransactionTest(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	args := []string{"agent", "resolve", "t1", "--outcome", "resolved", "--json"}
	if _, _, code := runCLI(t, append(args, "--yes")...); code == 0 {
		t.Fatal("bypassed approval")
	}
	if _, err := db.Exec(`
 CREATE TABLE agent_diagnosis(task_id TEXT PRIMARY KEY,classification TEXT,cause TEXT,impact TEXT,evidence_json TEXT);
 INSERT INTO agent_event(event_id,monitor_type,severity,summary) VALUES ('tx','unreachable','error','test outage token=not-for-output');
 INSERT INTO agent_diagnosis VALUES ('t1','service_unavailable','failed "api_key": "not-for-output"','offline','["runtime"]');
 DELETE FROM agent_approval; DELETE FROM agent_plan;
 UPDATE agent_task SET status='ESCALATED',context_json='{"token":"not-for-output"}';`); err != nil {
		t.Fatal(err)
	}
	out, _, code := runCLI(t, "agent", "escalations", "--json")
	if code != 0 || !strings.Contains(out, "service_unavailable") || !strings.Contains(out, "offline") || strings.Contains(out, "not-for-output") {
		t.Fatal(out)
	}
	if _, _, code := runCLI(t, args...); code == 0 {
		t.Fatal("missing yes")
	}
	if out, _, code := runCLI(t, append(args, "--yes")...); code != 0 {
		t.Fatal(out)
	}
	if _, _, code := runCLI(t, append(args, "--yes")...); code == 0 {
		t.Fatal("duplicate resolution")
	}
	if out, _, code := runCLI(t, "agent", "escalations", "--json"); code != 0 || !strings.Contains(out, `"escalations":[]`) {
		t.Fatal(out)
	}
	if out, _, code := runCLI(t, "agent", "audit", "--kind", "resolution", "--json"); code != 0 || !strings.Contains(out, "resolved") {
		t.Fatal(out)
	}
}

func TestExpiredApprovalNeverRuns(t *testing.T) {
	path, args := setupApprovalTransactionTest(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE agent_approval SET expires_at='2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if out, _, code := runCLI(t, args...); code != 10 || !strings.Contains(out, "expired") {
		t.Fatalf("%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "drained.json")); !os.IsNotExist(err) {
		t.Fatal("modified list")
	}
	if a, s := approvalAndTask(t, path); a != "expired" || s != "WAITING_HUMAN" {
		t.Fatalf("%s %s", a, s)
	}
}
func TestAuditBlocksUnrecordedApproval(t *testing.T) {
	path, args := setupApprovalTransactionTest(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_trace BEFORE INSERT ON agent_audit WHEN NEW.kind='operation' BEGIN SELECT RAISE(ABORT,'audit failed'); END`); err != nil {
		t.Fatal(err)
	}
	if out, _, code := runCLI(t, args...); code == 0 {
		t.Fatal("accepted missing operation audit", out)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "drained.json")); !os.IsNotExist(err) {
		t.Fatal("modified list")
	}
	if a, s := approvalAndTask(t, path); a != "pending" || s != "WAITING_APPROVAL" {
		t.Fatalf("%s %s", a, s)
	}
}

func TestReviewCannotBeClosedAsManualIncident(t *testing.T) {
	path, _ := setupApprovalTransactionTest(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE agent_task SET status='WAITING_HUMAN'; UPDATE agent_approval SET status='review'`); err != nil {
		t.Fatal(err)
	}
	if out, _, code := runCLI(t, "agent", "resolve", "t1", "--outcome", "resolved", "--yes", "--json"); code != 10 {
		t.Fatalf("%d %s", code, out)
	}
	if a, s := approvalAndTask(t, path); a != "review" || s != "WAITING_HUMAN" {
		t.Fatal(a, s)
	}
}

func TestAuditCursorAndTimeWindow(t *testing.T) {
	path, _ := setupApprovalTransactionTest(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO agent_audit(at,task_id,kind,payload_json) VALUES
 ('2026-12-19T23:59:59Z','t1','first','legacy'),
 ('2026-12-20T00:00:00Z','t1','second','{"action":"drain"}'),
 ('2026-12-20T00:00:01Z','t1','third','{}')`); err != nil {
		t.Fatal(err)
	}
	out, _, code := runCLI(t, "agent", "audit", "--since", "2026-12-20T08:00:00+08:00", "--until", "2026-12-20T00:00:01Z", "--json")
	if code != 0 || !strings.Contains(out, "second") || strings.Contains(out, "first") || strings.Contains(out, "third") {
		t.Fatal(out)
	}
	out, _, code = runCLI(t, "agent", "audit", "--before-id", "3", "--limit", "1", "--json")
	if code != 0 || !strings.Contains(out, "second") || strings.Contains(out, "first") || strings.Contains(out, "third") {
		t.Fatal(out)
	}
	out, _, code = runCLI(t, "agent", "audit", "--action", "drain", "--json")
	if code != 0 || !strings.Contains(out, "second") || strings.Contains(out, "legacy") {
		t.Fatal(out)
	}
}
