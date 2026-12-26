package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAlertConfigAndSignature(t *testing.T) {
	if s, err := newAlertSink(defaultConfig()); s != nil || err != nil {
		t.Fatal("must default off")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "robot.json")
	conf := filepath.Join(dir, "agent.json")
	raw, _ := json.Marshal(map[string]string{"alert_channel": "feishu", "alert_credentials_file": key})
	if err := os.WriteFile(conf, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"http://open.feishu.cn/open-apis/bot/v2/hook/private", "https://open.feishu.cn.evil.invalid/open-apis/bot/v2/hook/private", "https://open.feishu.cn@localhost/private", "https://open.feishu.cn/open-apis/bot/v2/hook/../private", "https://open.feishu.cn/open-apis/bot/v2/hook/private?x=abc", "https://open.feishu.cn/open-apis/bot/v2/hook/private"} {
		data, _ := json.Marshal(map[string]string{"webhook": url, "secret": "demo"})
		if err := os.WriteFile(key, data, 0600); err != nil {
			t.Fatal(err)
		}
		sink, err := newAlertSink(cfg)
		if url != "https://open.feishu.cn/open-apis/bot/v2/hook/private" {
			if err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "demo") {
				t.Fatal("invalid endpoint or credential leakage")
			}
			continue
		}
		if err != nil || sink == nil || sink.channel != "feishu" || strings.Contains(sink.target, "private") {
			t.Fatal("invalid sink")
		}
		var body map[string]any
		if json.Unmarshal(sink.payload("hello", time.Unix(1599360473, 0)), &body) != nil || body["timestamp"] != "1599360473" || body["msg_type"] != "text" || body["sign"] != "l1N0gAcBjdwBvGm1xMjOF0XSyaLRpR7tuO5dHfhAYc8=" {
			t.Fatal("signature mismatch")
		}
	}
}

func TestAlertHTTPOutcomes(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{200, `{"code":0}`, "sent"}, {200, `{"code":19021}`, "failed"}, {200, `{"StatusCode":0}`, "unknown"},
		{200, `{"code":null}`, "unknown"}, {200, "not-json", "unknown"}, {302, "", "failed"}, {429, "", "retry"}, {503, "", "unknown"}, {504, "", "unknown"}, {403, "", "failed"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/alerts" || r.Method != "POST" {
				t.Error("redirect followed")
			}
			w.Header().Set("Location", "/not-allowed")
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		sink := localSink(t, srv)
		status, _ := sink.send(context.Background(), "id", "text")
		srv.Close()
		if status != tc.want {
			t.Errorf("%d %s -> %s", tc.status, tc.body, status)
		}
	}
}

func TestAlertUncertainAndOffline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		fmt.Fprint(w, `{"code":0}`)
	}))
	defer srv.Close()
	sink := localSink(t, srv)
	sink.client.Timeout = 80 * time.Millisecond
	now := time.Now()
	dir := t.TempDir()
	st := mustStore(t, dir)
	st.alertTarget = sink.target
	insertAlertEvent(t, st, alertEvent("unreachable", incidentA, "running", now), now)
	deliver(t, st, sink, now)
	st.Close()
	srv.Close()
	st = mustStore(t, dir)
	defer st.Close()
	st.alertTarget = sink.target
	insertAlertEvent(t, st, alertEvent("unreachable", incidentB, "running", now), now)
	for _, seconds := range []int{3, 9, 40, 161, 300} {
		deliver(t, st, sink, now.Add(time.Duration(seconds)*time.Second))
	}
	alertStates(t, st, "initial/unknown,initial/failed")
	var attempts int
	if err := st.db.QueryRow("SELECT sum(attempts) FROM agent_alert").Scan(&attempts); err != nil || attempts != 5 {
		t.Fatal(attempts, err)
	}
}
