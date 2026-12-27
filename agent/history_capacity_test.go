package main

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestHistoryCapacity(t *testing.T) {
	dir := t.TempDir()
	db, err := openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	stamp := now.UnixNano()
	_, err = db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO points SELECT ?-i,'{}' FROM seq`, historyRows, stamp)
	if err != nil {
		t.Fatal(err)
	}
	var budget historyBudget
	for i := range 140 {
		at := now.Add(time.Duration(i) * time.Second)
		if err = budget.write(db, historyRecord{at: at.UnixNano()}, at); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var newest, oldest int64
	if err = db.QueryRow("SELECT count(*),max(at_ns),min(at_ns) FROM points").Scan(&n, &newest, &oldest); err != nil || n > historyRows || n < historyRows-128 || newest != now.Add(139*time.Second).UnixNano() || oldest <= stamp-historyRows {
		t.Fatalf("%d %d %d %v", n, newest, oldest, err)
	}
}

func TestLowSpaceSuspendsOnlyHistory(t *testing.T) {
	dir := t.TempDir()
	st := &Store{}
	checks := 0
	stop := st.startHistoryWithSpace(dir, func(string) (uint64, bool) {
		checks++
		if checks == 1 {
			return historyReserve - 1, true
		}
		return historyReserve, true
	})
	at := time.Now().UnixNano()
	st.history <- historyRecord{at: at - 1}
	st.history <- historyRecord{at: at}
	stop()
	db, err := openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	var saved int64
	if err = db.QueryRow("SELECT count(*),max(at_ns) FROM points").Scan(&n, &saved); err != nil || n != 1 || saved != at {
		t.Fatalf("low space: %d, %d %v", n, saved, err)
	}
}

func TestHistoryFullAndLock(t *testing.T) {
	dir := t.TempDir()
	db, err := openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA max_page_count=2"); err != nil {
		t.Fatal(err)
	}
	var budget historyBudget
	now := time.Now()
	for i := range 200 {
		record := historyRecord{at: now.UnixNano() - int64(i+1), point: historyPoint{Interval: 1000, Instance: "1:1234"}}
		if err = budget.write(db, record, now); err != nil {
			break
		}
	}
	var full *sqlite.Error
	if !errors.As(err, &full) || full.Code() != sqlite3.SQLITE_FULL {
		t.Fatalf("expected SQLITE_FULL, got %v", err)
	}
	if _, err = db.Exec("PRAGMA max_page_count=8192"); err != nil {
		t.Fatal(err)
	}
	lock, err := sql.Open("sqlite", filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err = lock.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	record := historyRecord{at: now.UnixNano()}
	if err = budget.write(db, record, now); err == nil {
		t.Fatal("expected locked database")
	}
	cfg := defaultConfig()
	cfg.StateDir = dir
	cfg.MonitorDir = t.TempDir()
	cfg.FastHTTPSBin = filepath.Join(t.TempDir(), "missing")
	cfg.RuntimeURL = "http://127.0.0.1:0/runtime"
	writeEvents(t, cfg.MonitorDir, `{"time":"2026-11-10T01:00:00Z","type":"collect_error","severity":"error","message":"one","event_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`+"\n")
	historyFixture(t, cfg.MonitorDir, now)
	if err = runCycle(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if n, err := st.TaskCount(); n != 1 || err != nil {
		t.Fatalf("events blocked: tasks=%d err=%v", n, err)
	}
	var count int
	if err = st.db.QueryRow("SELECT count(*) FROM agent_observation").Scan(&count); err != nil || count != 1 {
		t.Fatalf("latest %v %d", err, count)
	}
	if _, err = lock.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err = budget.write(db, record, now); err != nil {
		t.Fatal(err)
	}
}
