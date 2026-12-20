package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

func (s *Store) migrateV6() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS agent_observation (
 id INTEGER PRIMARY KEY CHECK(id=1), sample TEXT NOT NULL
 )`)
	return err
}

const maxObservation = 64 << 10

// 旧 Monitor 没有 latest.json。缺失或损坏时清除缓存，不阻塞事件消费。
func readObservation(dir string) (json.RawMessage, time.Duration, error) {
	f, err := os.Open(filepath.Join(dir, "latest.json"))
	if os.IsNotExist(err) {
		return nil, time.Second, nil
	}
	if err != nil {
		return nil, time.Second, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxObservation+1))
	if err != nil {
		return nil, time.Second, err
	}
	var sample struct {
		Evidence   *incidentEvidence `json:"evidence"`
		Version    string            `json:"schema_version"`
		At         time.Time         `json:"sampled_at"`
		Interval   int64             `json:"interval_ms"`
		Collection string            `json:"collection"`
		Server     struct {
			PID   int    `json:"pid"`
			State string `json:"state"`
			Start string `json:"started_at"`
		} `json:"server"`
		Requests *struct {
			Total *uint64 `json:"total"`
		} `json:"requests"`
	}
	if len(raw) > maxObservation || json.Unmarshal(raw, &sample) != nil || sample.Version != "1" || sample.At.IsZero() || sample.Interval < 100 || sample.Collection == "" {
		return nil, time.Second, nil
	}
	if sample.Collection == "ok" && (sample.Server.PID <= 0 || sample.Server.State == "" || sample.Server.Start == "" || sample.Requests == nil || sample.Requests.Total == nil) {
		return nil, time.Second, nil
	}
	return attachTriage(raw, sample.Evidence, sample.At), time.Duration(min(sample.Interval/2, 1000)) * time.Millisecond, nil
}

func (s *Store) refreshObservation(dir string) (time.Duration, error) {
	raw, delay, readErr := readObservation(dir)
	var err error
	if len(raw) == 0 {
		_, err = s.db.Exec("DELETE FROM agent_observation WHERE id=1")
	} else {
		_, err = s.db.Exec(`INSERT INTO agent_observation(id,sample) VALUES(1,?)
 ON CONFLICT(id) DO UPDATE SET sample=excluded.sample WHERE sample<>excluded.sample`, string(raw))
	}
	if err != nil {
		return delay, err
	}
	return delay, readErr
}

func (st *Store) watchObservations(ctx context.Context, dir string) {
	for ctx.Err() == nil {
		delay, err := st.refreshObservation(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "agent: observation: %v\n", err)
			delay = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
