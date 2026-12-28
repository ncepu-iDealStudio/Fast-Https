package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *Store) migrateV6() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS agent_observation (
 id INTEGER PRIMARY KEY CHECK(id=1), sample TEXT NOT NULL
 )`)
	return err
}

const maxObservation = 512 << 10

type liveSample struct {
	Version    string    `json:"schema_version"`
	At         time.Time `json:"sampled_at"`
	Interval   int64     `json:"interval_ms"`
	Collection string    `json:"collection"`
	Server     struct {
		PID   int    `json:"pid"`
		State string `json:"state"`
		Start string `json:"started_at"`
	} `json:"server"`
	Requests *struct {
		Total *uint64 `json:"total"`
	} `json:"requests"`
	Process struct {
		PID      int    `json:"pid"`
		Identity string `json:"identity"`
		State    string `json:"state"`
	} `json:"process"`
	doc      map[string]json.RawMessage
	source   []byte
	evidence *incidentEvidence
	decision *Decision
}

// 旧 Monitor 没有 latest.json。缺失或损坏时清除缓存，不阻塞事件消费。
func loadObservation(dir string) (*liveSample, time.Duration, error) {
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
	var s liveSample
	s.source = raw
	if len(raw) > maxObservation {
		return nil, time.Second, fmt.Errorf("latest.json exceeds %d bytes limit", maxObservation)
	}
	if json.Unmarshal(raw, &s.doc) != nil {
		return nil, time.Second, nil
	}
	// 只使用最终保留的一份证据，拒绝外部预填的判断，包括大小写变体。
	for key := range s.doc {
		if strings.EqualFold(key, "triage") || strings.EqualFold(key, "recovery") {
			delete(s.doc, key)
		}
	}
	body, err := json.Marshal(s.doc)
	if err != nil || json.Unmarshal(body, &s) != nil || s.Version != "1" || s.At.IsZero() || s.Interval < 100 || s.Interval > int64((1<<63-1)/time.Millisecond) || s.Collection == "" {
		return nil, time.Second, nil
	}
	if s.Collection == "ok" && (s.Server.PID <= 0 || s.Server.State == "" || s.Server.Start == "" || s.Requests == nil || s.Requests.Total == nil) {
		return nil, time.Second, nil
	}
	if evidence := s.doc["evidence"]; evidence != nil && json.Unmarshal(evidence, &s.evidence) == nil && s.evidence != nil && s.evidence.Interval == s.Interval {
		if d := s.evidence.evaluate(s.At); d != nil && s.evidence.History[len(s.evidence.History)-1].Collection == s.Collection {
			s.decision = d
			s.doc["triage"], _ = json.Marshal(d)
		}
	}
	return &s, time.Duration(min(s.Interval/2, 1000)) * time.Millisecond, nil
}

func readObservation(dir string) (json.RawMessage, time.Duration, error) {
	s, delay, err := loadObservation(dir)
	if s == nil {
		return nil, delay, err
	}
	raw, err := json.Marshal(s.doc)
	return raw, delay, err
}

func (st *Store) refreshObservation(ctx context.Context, cfg Config) (time.Duration, error) {
	sample, delay, readErr := loadObservation(cfg.MonitorDir)
	if readErr != nil {
		// 瞬时 I/O 错误（如 Windows 文件轮转共享锁冲突）或超限错误不得破坏已有观测与恢复状态。
		return delay, readErr
	}
	var state RecoveryState
	var livePlan RecoveryPlan
	if st.recovery != nil {
		if err := st.expireHangAttempts(time.Now()); err != nil {
			return delay, err
		}
	}
	if sample != nil && sample.decision != nil {
		if st.recovery == nil {
			state = sample.inspectRecovery(ctx, cfg)
		} else {
			state = sample.managerSnapshot(ctx, cfg)
			state.Now = time.Now()
			var err error
			livePlan, err = st.handleHang(ctx, cfg, sample, state)
			if err != nil {
				return delay, err
			}
		}
	}
	if ctx.Err() != nil {
		return delay, ctx.Err()
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return delay, err
	}
	defer tx.Rollback()
	// 先取得写锁，再核对最新样本，模拟状态、审计和 CLI 缓存一起提交。
	if _, err = tx.Exec("UPDATE agent_observation SET sample=sample WHERE 0"); err != nil {
		return delay, err
	}
	current, _, curReadErr := loadObservation(cfg.MonitorDir)
	if curReadErr != nil {
		return delay, curReadErr
	}
	if sample == nil || current == nil || !bytes.Equal(current.source, sample.source) {
		// 校验跨越采样边界时仅发布新读数，绝不沿用旧建议。
		sample = current
		state = RecoveryState{}
	}
	var incident string
	if sample != nil && sample.decision != nil {
		incident = sample.evidence.IncidentID
	}
	if err := lockOtherIncidents(tx, cfg.ManagerScope, incident, time.Now()); err != nil {
		return delay, err
	}
	if sample == nil {
		_, err = tx.Exec("DELETE FROM agent_observation WHERE id=1")
	} else {
		if state.Interval != 0 {
			state.Now = time.Now()
			plan := livePlan
			if st.recovery == nil {
				plan, err = recordSimulation(tx, *sample.decision, state)
				if err != nil {
					return delay, err
				}
			} else {
				if sample.evidence.Intent == "running" {
					sample.decision.BlockedReason = "自动恢复状态见 recovery"
				}
				if sample.decision.Classification == "hang_suspected" {
					sample.decision.Action = plan.Decision
				}
				sample.doc["triage"], _ = json.Marshal(sample.decision)
			}
			sample.doc["recovery"], err = json.Marshal(plan)
			if err != nil {
				return delay, err
			}
		}
		raw, encodeErr := json.Marshal(sample.doc)
		if encodeErr != nil {
			return delay, encodeErr
		}
		_, err = tx.Exec(`INSERT INTO agent_observation(id,sample) VALUES(1,?)
 ON CONFLICT(id) DO UPDATE SET sample=excluded.sample WHERE sample<>excluded.sample`, string(raw))
	}
	if err != nil {
		return delay, err
	}
	if err = tx.Commit(); err != nil {
		return delay, err
	}
	if st.history != nil && sample != nil && !sample.At.Equal(st.historyAt) {
		if record, ok := summarize(sample); ok {
			select {
			case st.history <- record:
				st.historyAt = sample.At
			default:
			}
		}
	}
	return delay, readErr
}

func (st *Store) watchObservations(ctx context.Context, cfg Config) {
	stopHistory := st.startHistory(cfg.StateDir)
	defer stopHistory()
	var healthPort int
	for ctx.Err() == nil {
		current, loadErr := cfg.automationConfig()
		if loadErr != nil {
			// 权限文件损坏时仍更新观测，但不允许任何恢复动作。
			current = cfg
			current.EmergencyPaused = true
		}
		if !current.AutoRestartHang {
			st.recovery = nil
		} else if st.recovery == nil || current.HealthPort != healthPort {
			st.recovery = &hangController{}
		}
		healthPort = current.HealthPort
		delay, err := st.refreshObservation(ctx, current)
		if err != nil && ctx.Err() == nil {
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
