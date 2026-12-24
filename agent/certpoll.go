package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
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
		if certAlreadyReported(monitorDir, item) {
			continue
		}
		id := certEventID(name, item.NotAfter)
		ev := lineEvent{
			NotAfter: item.NotAfter,
			Time:     now.UTC().Format(time.RFC3339Nano),
			Type:     "certificate_expiring",
			Severity: "warning",
			Message:  "certificate expiring: " + name + " days_left=" + itoa(*item.DaysLeft),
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

func certAlreadyReported(monitorDir string, item certItem) bool {
	path := filepath.Join(monitorDir, eventsFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		ev, err := parseLine(line)
		if err != nil || ev.Type != "certificate_expiring" {
			continue
		}
		name, ok := strings.CutPrefix(ev.Message, "certificate expiring: ")
		if !ok {
			continue
		}
		name, _, ok = strings.Cut(name, " days_left=")
		if !ok || name == "" || (name != certName(item) && (item.File == "" || name != filepath.Base(item.File))) {
			continue
		}
		if ev.NotAfter == "" || ev.NotAfter == item.NotAfter {
			return true
		}
		a, e1 := time.Parse(time.RFC3339, ev.NotAfter)
		b, e2 := time.Parse(time.RFC3339, item.NotAfter)
		if e1 == nil && e2 == nil && a.Equal(b) {
			return true
		}
	}
	return false
}

func itoa(n int) string {
	return strings.TrimPrefix(strings.ReplaceAll(jsonNumberText(n), " ", ""), "")
}

func jsonNumberText(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
