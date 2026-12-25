package cmd

import (
	"database/sql"
	"fast-https/cmd/internal/cli"
	"fast-https/management/operation"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReconcileNeverReplays(t *testing.T) {
	dbPath, args := setupApprovalTransactionTest(t)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if ok, err := claimApproval(db, "p_tx"); !ok || err != nil {
		t.Fatal(err)
	}
	args[1] = "reconcile"
	out, stderr, code := runCLI(t, args...)
	if code != 0 {
		t.Fatalf("reconcile: %d %s %s", code, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dbPath), "drained.json")); !os.IsNotExist(err) {
		t.Fatal("reconcile wrote list")
	}
	if a, s := approvalAndTask(t, dbPath); a != "review" || s != "WAITING_HUMAN" {
		t.Fatalf("got %s %s", a, s)
	}
	args[1] = "approve"
	if out, _, code := runCLI(t, args...); code == 0 || strings.Contains(out, "applied\":true") {
		t.Fatal("replayed uncertain write")
	}
}
func TestCorruptDrainNotOverwritten(t *testing.T) {
	dbPath, args := setupApprovalTransactionTest(t)
	f := filepath.Join(filepath.Dir(dbPath), "drained.json")
	if err := os.WriteFile(f, []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runCLI(t, args...); code == 0 {
		t.Error("accepted corrupt list")
	}
	raw, _ := os.ReadFile(f)
	if string(raw) != "{bad" {
		t.Errorf("rewrote list %s", raw)
	}
}

func TestConcurrentListWriterRejected(t *testing.T) {
	_, args := setupApprovalTransactionTest(t)
	before := prepareApprovedDrain
	defer func() { prepareApprovedDrain = before }()
	prepareApprovedDrain = func() error {
		_, _, code := runCLI(t, "upstream", "drain", "10.0.0.2:8080", "--config", args[4], "--yes", "--json")
		if code == 0 {
			t.Error("different writer modified list while approval was in flight")
		}
		return nil
	}
	if out, _, code := runCLI(t, args...); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
}

func TestRuntimeMustObserveDrain(t *testing.T) {
	path, args := setupApprovalTransactionTest(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "drained.json"), []byte(`{"addresses":["10.0.0.1:8080"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	serveApproveRuntime(t, strings.Replace(twoUpstreamRuntime("unhealthy", "healthy"), `"health":"unhealthy"`, `"health":"unhealthy","drained":false`, 1))
	if _, _, err := verifyDrainEffect("drain", "10.0.0.1:8080", args[4]); err == nil {
		t.Fatal("verified local list without runtime agreement")
	}
}

func TestReconcileVerifiedAndReject(t *testing.T) {
	for _, command := range []string{"reconcile", "reject"} {
		t.Run(command, func(t *testing.T) {
			path, args := setupApprovalTransactionTest(t)
			wantApproval, wantStatus := "rejected", "CANCELLED"
			if command == "reconcile" {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if ok, err := claimApproval(db, "p_tx"); !ok || err != nil {
					t.Fatal(err)
				}
				store := operation.Store{Dir: cli.StateDir()}
				if _, err := store.Begin(approvalOperation("p_tx", "drain", "10.0.0.1:8080")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(path), "drained.json"), []byte(`{"addresses":["10.0.0.1:8080"]}`), 0600); err != nil {
					t.Fatal(err)
				}
				wantApproval, wantStatus = "approved", "COMPLETED"
				args[1] = command
			} else {
				args = []string{"agent", "reject", "p_tx", "--yes", "--json"}
			}
			if out, _, code := runCLI(t, args...); code != 0 {
				t.Fatalf("%s: %s", command, out)
			}
			if a, s := approvalAndTask(t, path); a != wantApproval || s != wantStatus {
				t.Fatalf("%s %s", a, s)
			}
			if _, _, code := runCLI(t, args...); code == 0 {
				t.Fatal("accepted duplicate decision")
			}
		})
	}
}
func TestApprovalRuntimeMismatch(t *testing.T) {
	path, args := setupApprovalTransactionTest(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE agent_task SET context_json='{"runtime_url":"http://127.0.0.1:1/runtime"}'`); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runCLI(t, args...); code == 0 {
		t.Fatal("approved another runtime")
	}
}
