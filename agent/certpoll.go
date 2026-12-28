package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const defaultCertWarnDays = 30

type certItem struct {
	Domains  []string `json:"domains"`
	File     string   `json:"file"`
	NotAfter string   `json:"not_after"`
	DaysLeft *int     `json:"days_left"`
}

// PollCerts 在 Monitor 还没写过同一张证书的过期事件时，用 cert list 补一条任务。
// CLI 失败只记审计，不编造证书状态。
func PollCerts(monitorDir, stateDir, binary string, warnDays int, run cmdRunner, now time.Time) (int, error) {
	if warnDays < 1 {
		warnDays = defaultCertWarnDays
	}
	if now.IsZero() {
		now = time.Now()
	}
	st, err := OpenStore(stateDir)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	return st.pollCerts(context.Background(), monitorDir, binary, warnDays, run, now)
}

func (st *Store) pollCerts(ctx context.Context, monitorDir, binary string, warnDays int, run cmdRunner, now time.Time) (int, error) {
	if warnDays < 1 {
		warnDays = defaultCertWarnDays
	}
	if now.IsZero() {
		now = time.Now()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := runAllowed(ctx, run, binary, []string{"cert", "list", "--json"})
	if err != nil {
		return 0, st.auditCertFailure(err.Error(), now)
	}
	var envelope struct {
		OK   bool `json:"ok"`
		Data struct {
			Certificates []certItem `json:"certificates"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || !envelope.OK {
		return 0, st.auditCertFailure("cert list JSON is not ok", now)
	}
	st.lastCertErr, st.lastCertErrAt = "", time.Time{}
	// 延迟最多扫描一次 events.jsonl，并优先按 SQLite agent_event 去重，
	// 既避免每张快到期证书重复整文件读入 10 MiB，也在日志轮转后仍能识别已报告证书。
	var monitorCertEvents []reportedCertEvent
	monitorLoaded := false
	added := 0
	for _, item := range envelope.Data.Certificates {
		if item.DaysLeft == nil {
			if err := st.Audit("cert_list_skipped", "days_left missing", now); err != nil {
				return added, err
			}
			continue
		}
		if *item.DaysLeft >= warnDays {
			continue
		}
		name := certName(item)
		if st.certAlreadyInStore(item) {
			continue
		}
		if !monitorLoaded {
			monitorCertEvents = loadReportedCertEvents(monitorDir)
			monitorLoaded = true
		}
		if matchReportedCert(monitorCertEvents, item) {
			continue
		}
		id := certEventID(name, item.NotAfter)
		ev := lineEvent{
			NotAfter: item.NotAfter,
			Time:     now.UTC().Format(time.RFC3339Nano),
			Type:     "certificate_expiring",
			Severity: "warning",
			Message:  "certificate expiring: " + name + " days_left=" + strconv.Itoa(*item.DaysLeft),
			EventID:  id,
		}
		nameForAlert := name
		if item.File != "" {
			nameForAlert = filepath.Base(item.File)
		}
		ev.IncidentID = certAlertID(nameForAlert, item.NotAfter)
		ok, err := st.InsertEvent(ev, id, now)
		if err != nil {
			return added, err
		}
		if ok {
			added++
		}
	}
	return added, nil
}

func (st *Store) auditCertFailure(msg string, now time.Time) error {
	if st.lastCertErr == msg && !st.lastCertErrAt.IsZero() && now.Sub(st.lastCertErrAt) >= 0 && now.Sub(st.lastCertErrAt) < time.Hour {
		return nil
	}
	if err := st.Audit("cert_list_failed", msg, now); err != nil {
		return err
	}
	st.lastCertErr, st.lastCertErrAt = msg, now
	return nil
}

func certName(item certItem) string {
	if len(item.Domains) > 0 && item.Domains[0] != "" {
		return item.Domains[0]
	}
	return filepath.Base(item.File)
}

func certEventID(name, notAfter string) string {
	sum := sha256.Sum256([]byte(name + "\x00" + notAfter))
	return hex.EncodeToString(sum[:16])
}

type reportedCertEvent struct {
	name     string
	notAfter string
}

func (st *Store) certAlreadyInStore(item certItem) bool {
	if st == nil || st.db == nil {
		return false
	}
	name := certName(item)
	id := certEventID(name, item.NotAfter)
	var exists int
	if err := st.db.QueryRow(`SELECT 1 FROM agent_event WHERE event_id = ? LIMIT 1`, id).Scan(&exists); err == nil {
		return true
	}
	// 同时检查 Monitor 侧已经写入 agent_event 的同类证书过期事件（即便 events.jsonl 已轮转）。
	base := ""
	if item.File != "" {
		base = filepath.Base(item.File)
	}
	rows, err := st.db.Query(`SELECT summary FROM agent_event WHERE monitor_type = 'certificate_expiring' ORDER BY rowid DESC LIMIT 256`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var summary string
		if rows.Scan(&summary) != nil {
			continue
		}
		evName, ok := extractCertNameFromMessage(summary)
		if !ok {
			continue
		}
		if evName == name || (base != "" && evName == base) {
			return true
		}
	}
	return false
}

func extractCertNameFromMessage(msg string) (string, bool) {
	name, ok := strings.CutPrefix(msg, "certificate expiring: ")
	if !ok {
		return "", false
	}
	name, _, ok = strings.Cut(name, " days_left=")
	if !ok || name == "" {
		return "", false
	}
	return name, true
}

func loadReportedCertEvents(monitorDir string) []reportedCertEvent {
	path := filepath.Join(monitorDir, eventsFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var out []reportedCertEvent
	for sc.Scan() {
		ev, err := parseLine(sc.Text())
		if err != nil || ev.Type != "certificate_expiring" {
			continue
		}
		name, ok := extractCertNameFromMessage(ev.Message)
		if !ok {
			continue
		}
		out = append(out, reportedCertEvent{name: name, notAfter: ev.NotAfter})
	}
	return out
}

func matchReportedCert(reported []reportedCertEvent, item certItem) bool {
	wantName := certName(item)
	wantBase := ""
	if item.File != "" {
		wantBase = filepath.Base(item.File)
	}
	for _, ev := range reported {
		if ev.name != wantName && (wantBase == "" || ev.name != wantBase) {
			continue
		}
		if ev.notAfter == "" || ev.notAfter == item.NotAfter {
			return true
		}
		a, e1 := time.Parse(time.RFC3339, ev.notAfter)
		b, e2 := time.Parse(time.RFC3339, item.NotAfter)
		if e1 == nil && e2 == nil && a.Equal(b) {
			return true
		}
	}
	return false
}
