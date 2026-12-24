package cmd

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"fast-https/cmd/internal/cli"
	"fast-https/management/agentview"
	"fast-https/management/operation"
)

func setupApprovalTransactionTest(t *testing.T) (dbPath string, args []string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(agentview.EnvDir, dir)
	t.Setenv("FASTHTTPS_STATE_DIR", dir)
	t.Setenv("FASTHTTPS_UPSTREAM_DRAIN_FILE", filepath.Join(dir, "drained.json"))
	serveApproveRuntime(t, twoUpstreamRuntime("unhealthy", "healthy"))
	dbPath = filepath.Join(dir, "agent.db")
	writeApprovablePlan(t, dbPath, "tx", []string{"upstream drain 10.0.0.1:8080"})
	return dbPath, []string{"agent", "approve", "p_tx", "--config", writeProxyConfig(t, dir), "--yes", "--json"}
}

func TestApprovalTransactionRollsBackOnWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		name, table, rejectStatus, wantApproval, wantTask string
	}{
		{"claim", "agent_task", "EXECUTING", "pending", "WAITING_APPROVAL"},
		{"restore", "agent_task", "WAITING_APPROVAL", "executing", "EXECUTING"},
		{"complete_task", "agent_task", "COMPLETED", "executing", "VERIFYING"},
		{"complete_approval", "agent_approval", "approved", "executing", "VERIFYING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbPath, args := setupApprovalTransactionTest(t)
			db, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TRIGGER reject_write BEFORE UPDATE OF status ON ` + tc.table + `
WHEN NEW.status = '` + tc.rejectStatus + `' BEGIN SELECT RAISE(ABORT, 'injected write failure'); END`); err != nil {
				t.Fatal(err)
			}
			if tc.name == "restore" {
				prev := prepareApprovedDrain
				t.Cleanup(func() { prepareApprovedDrain = prev })
				prepareApprovedDrain = func() error { return errors.New("injected prepare failure") }
			}

			out, stderr, code := runCLI(t, args...)
			if code == 0 || !strings.Contains(out+stderr, "injected write failure") {
				t.Fatalf("write error not reported: exit=%d stdout=%s stderr=%s", code, out, stderr)
			}
			if tc.name == "restore" && !strings.Contains(out+stderr, "injected prepare failure") {
				t.Fatalf("lost original failure: stdout=%s stderr=%s", out, stderr)
			}
			approval, task := approvalAndTask(t, dbPath)
			if approval != tc.wantApproval || task != tc.wantTask {
				t.Fatalf("approval/task = %s/%s, want %s/%s", approval, task, tc.wantApproval, tc.wantTask)
			}
			if tc.name == "claim" {
				var actor, decidedAt sql.NullString
				if err := db.QueryRow(`SELECT actor, decided_at FROM agent_approval WHERE plan_id = 'p_tx'`).Scan(&actor, &decidedAt); err != nil {
					t.Fatal(err)
				}
				if actor.Valid || decidedAt.Valid {
					t.Fatalf("failed claim left decision metadata: actor=%v decided_at=%v", actor, decidedAt)
				}
			}
		})
	}
}

func TestApprovalDuplicateLeavesExecutorUndisturbed(t *testing.T) {
	dbPath, args := setupApprovalTransactionTest(t)
	store := operation.Store{Dir: cli.StateDir()}
	lookup := func() operation.Record {
		t.Helper()
		rec, found, err := store.Lookup("approve:p_tx")
		if err != nil || !found {
			t.Fatalf("operation lookup: found=%v err=%v", found, err)
		}
		return rec
	}
	prev := prepareApprovedDrain
	t.Cleanup(func() { prepareApprovedDrain = prev })
	calls := 0
	// Interleave a second CLI invocation after the owner claims but before it writes the list.
	prepareApprovedDrain = func() error {
		calls++
		if calls != 1 {
			t.Fatal("duplicate reached the action")
		}
		before := lookup()
		if before.Status != operation.StatusRunning {
			t.Fatalf("owner operation status = %s", before.Status)
		}
		out, stderr, code := runCLI(t, args...)
		if code != 10 {
			t.Fatalf("duplicate did not return conflict: exit=%d stdout=%s stderr=%s", code, out, stderr)
		}
		if approval, task := approvalAndTask(t, dbPath); approval != "executing" || task != "EXECUTING" {
			t.Fatalf("duplicate changed owner state to %s/%s", approval, task)
		}
		if after := lookup(); !reflect.DeepEqual(before, after) {
			t.Fatalf("duplicate changed running operation: before=%+v after=%+v", before, after)
		}
		return nil
	}
	out, stderr, code := runCLI(t, args...)
	if code != 0 || calls != 1 {
		t.Fatalf("owner exit=%d actions=%d stdout=%s stderr=%s", code, calls, out, stderr)
	}
	if approval, task := approvalAndTask(t, dbPath); approval != "approved" || task != "COMPLETED" {
		t.Fatalf("owner finished with %s/%s", approval, task)
	}
	if rec := lookup(); rec.Status != operation.StatusSucceeded {
		t.Fatalf("owner operation ended with %s", rec.Status)
	}
}
