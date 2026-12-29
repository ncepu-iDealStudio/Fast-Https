package agentview

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestHeartbeatOwner(t *testing.T) {
	d := t.TempDir()
	db, e := sql.Open("sqlite", filepath.Join(d, "agent.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("CREATE TABLE agent_heartbeat(id INTEGER,pid INTEGER,heartbeat_at TEXT); INSERT INTO agent_heartbeat VALUES(1,167,?)", time.Now().UTC().Format(time.RFC3339)); e != nil {
		t.Fatal(e)
	}
	s, e := ReadStatus(d)
	if e != nil || s.PID != 167 || s.Status != "online" {
		t.Fatal(s, e)
	}
}
