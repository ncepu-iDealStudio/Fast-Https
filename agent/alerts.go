package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const alertLifetime = 10 * time.Minute

func certAlertID(name, expiry string) string {
	at, err := time.Parse(time.RFC3339Nano, expiry)
	if name == "" || err != nil {
		return ""
	}
	return certEventID(name, at.UTC().Format(time.RFC3339Nano))
}

func (s *Store) migrateV9() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS agent_alert (
 id INTEGER PRIMARY KEY, target TEXT NOT NULL, incident TEXT NOT NULL,
 phase TEXT NOT NULL, kind TEXT NOT NULL, task_id TEXT NOT NULL,
 event_ms INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'pending',
 attempts INTEGER NOT NULL DEFAULT 0, next_ms INTEGER NOT NULL DEFAULT 0,
 started_ms INTEGER NOT NULL DEFAULT 0,
 UNIQUE(target,incident,phase)
);
CREATE INDEX IF NOT EXISTS agent_alert_due ON agent_alert(target,status,next_ms);
CREATE INDEX IF NOT EXISTS agent_alert_rate ON agent_alert(target,started_ms);
`)
	return err
}

type alertCopy struct{ impact, evidence, advice string }

// 消息只能选择固定文案，不拼接原始事件、模型输出或 CLI 返回值。
var alertCopies = map[string]alertCopy{
	"unreachable":            {"暂时无法确认服务状态", "Monitor 连续三次采集失败", "检查管理接口、业务探针和进程状态"},
	"escalated":              {"服务状态仍未确认，需要人工介入", "确认不可达一分钟后，同一事故仍连续采集失败", "请值班人员核对业务访问和托管服务日志"},
	"recovered":              {"此前的采集异常已恢复", "Monitor 已连续两次确认恢复", "复核业务可用性并留存事故记录"},
	"5xx_ratio":              {"部分请求返回服务器错误", "窗口内 5xx 比例超过配置阈值", "核查上游健康状态与错误日志"},
	"port_probe":             {"部分业务端口可能不可用", "管理接口正常，业务端口连接失败", "核查监听配置和本机连通性"},
	"stuck_suspected":        {"部分请求可能停滞", "活动请求长时间未减少且请求总数未增长", "检查长连接和上游响应时间"},
	"certificate_expiring":   {"到期后可能影响 TLS 连接", "证书剩余有效期低于预警阈值", "核对证书清单及续期安排"},
	"certificate_read_error": {"无法确认部分证书有效性", "Monitor 读取证书失败", "核对证书文件及读取权限"},
}

type alert struct {
	id, eventMS                 int64
	incident, phase, kind, task string
	attempts                    int
}

func (a alert) text() string {
	title := map[string]string{"initial": "首次告警", "escalated": "告警升级", "recovered": "恢复通知"}[a.phase]
	msg := alertCopies[a.kind]
	return fmt.Sprintf("【Fast-Https %s】\n事故编号 %s\n时间 %s\n影响 %s\n证据 %s\n建议 %s",
		title, a.incident, time.UnixMilli(a.eventMS).UTC().Format(time.RFC3339), msg.impact, msg.evidence, msg.advice)
}

// 新事件和待发记录共用事务。启用通知后不扫描历史任务。
func queueAlert(tx *sql.Tx, target string, ev lineEvent, id string, now time.Time) error {
	if _, ok := alertCopies[ev.Type]; !ok || ev.Type == "escalated" {
		return nil
	}
	incident := ev.IncidentID
	if incident == "" && ev.Type == "certificate_expiring" {
		if name, ok := strings.CutPrefix(ev.Message, "certificate expiring: "); ok {
			name, _, _ = strings.Cut(name, " days_left=")
			incident = certAlertID(name, ev.NotAfter)
		}
	}
	if incident == "" && (ev.Type == "certificate_expiring" || ev.Type == "certificate_read_error") {
		incident = id
	}
	if !validEventID(incident) {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, ev.Time)
	if err != nil || at.After(now.Add(time.Minute)) {
		return nil
	}
	var e incidentEvidence
	if len(ev.Evidence) > 0 {
		if json.Unmarshal(ev.Evidence, &e) != nil ||
			e.IncidentID != "" && e.IncidentID != incident {
			return nil
		}
	}
	if ev.Type == "recovered" {
		if e.IncidentID != incident || e.evaluate(at) == nil || len(e.History) < 2 || e.Recovering {
			return nil
		}
		for _, obs := range e.History[len(e.History)-2:] {
			if obs.Collection != "ok" || obs.Probe != "" && obs.Probe != "healthy" {
				return nil
			}
		}
		if now.Sub(at) > alertLifetime {
			target = ""
		}
		return queueRecovery(tx, target, incident, id, at)
	}
	if e.Intent == "maintenance" || e.Intent == "stopped" {
		return nil
	}
	status := "pending"
	if now.Sub(at) > alertLifetime {
		// 保留事故锚点，只有新的持续异常证据才能产生一次升级。
		if ev.Type != "unreachable" {
			return nil
		}
		status = "expired"
	}
	_, err = tx.Exec(`INSERT OR IGNORE INTO agent_alert(target,incident,phase,kind,task_id,event_ms,status)
  VALUES(?,?,'initial',?,?,?,?)`, target, incident, ev.Type, "t_"+id, at.UnixMilli(), status)
	return err
}

// 关闭同一事故的历史目的地，即使处理恢复时通知已关闭或已换群。
func queueRecovery(tx *sql.Tx, target, incident, id string, at time.Time) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO agent_alert(target,incident,phase,kind,task_id,event_ms,status)
 SELECT target,incident,'recovered','recovered',?,?,CASE WHEN target=? THEN 'pending' ELSE 'superseded' END
 FROM agent_alert WHERE incident=? AND phase='initial' AND kind='unreachable' AND event_ms<?`,
		"t_"+id, at.UnixMilli(), target, incident, at.UnixMilli())
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE agent_alert AS a SET status='superseded'
 WHERE incident=? AND phase<>'recovered' AND status IN ('pending','retry')
 AND EXISTS(SELECT 1 FROM agent_alert r WHERE r.target=a.target AND r.incident=a.incident AND r.phase='recovered')`, incident)
	if err != nil {
		return err
	}
	return suppressOrphanRecovery(tx, target, incident)
}

func suppressOrphanRecovery(tx *sql.Tx, target, incident string) error {
	_, err := tx.Exec(`UPDATE agent_alert SET status='superseded' WHERE target=?1 AND incident=?2
 AND phase='recovered' AND status='pending' AND NOT EXISTS (
 SELECT 1 FROM agent_alert WHERE target=?1 AND incident=?2 AND phase<>'recovered'
 AND status IN ('sent','unknown','sending'))`, target, incident)
	return err
}

// 升级须有同一事故的最新证据。缺样、恢复中或进入维护期都不能仅靠计时器升级。
func (s *Store) escalateAlert(target, dir string, now time.Time) error {
	sample, _, err := loadObservation(dir)
	if err != nil || sample == nil || sample.decision == nil || sample.decision.Classification == "planned_stop" || sample.Collection == "ok" {
		return err
	}
	e := sample.evidence
	age := now.Sub(sample.At)
	if !validEventID(e.IncidentID) || len(e.History) != 3 || age < 0 || age/3 >= time.Duration(sample.Interval)*time.Millisecond {
		return nil
	}
	for _, obs := range e.History {
		if obs.Collection == "ok" {
			return nil
		}
	}
	_, err = s.db.Exec(`INSERT OR IGNORE INTO agent_alert(target,incident,phase,kind,task_id,event_ms)
 SELECT target,incident,'escalated','escalated',task_id,? FROM agent_alert
 WHERE target=? AND incident=? AND kind='unreachable' AND phase='initial'
 AND event_ms<=? AND NOT EXISTS(SELECT 1 FROM agent_alert WHERE target=? AND incident=? AND phase='recovered')`,
		sample.At.UnixMilli(), target, e.IncidentID, sample.At.Add(-time.Minute).UnixMilli(), target, e.IncidentID)
	return err
}
