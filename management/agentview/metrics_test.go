package agentview

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestMetricsWaitForShortWriter(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("CREATE TABLE agent_observation(id INTEGER PRIMARY KEY,sample TEXT); BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		time.Sleep(80 * time.Millisecond)
		_, err := db.Exec("COMMIT")
		done <- err
	}()
	_, readErr := ReadMetrics(dir)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
}
