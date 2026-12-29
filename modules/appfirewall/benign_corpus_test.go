package appfirewall

import (
	"bytes"
	"mime/multipart"
	"testing"

	"fast-https/config"
)

// In-memory synthetic corpus exercises WAF policy decisions, not socket parsing
// or the WebSocket upgrade itself. No customer request material is used.
func TestWAFBenignCorpus(t *testing.T) {
	var upload bytes.Buffer
	form := multipart.NewWriter(&upload)
	part, err := form.CreateFormFile("document", "agenda.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("Meeting agenda")); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, method, uri, mime, body string
		h1Only                        bool
	}{
		{"Chinese JSON", "POST", "/api/notes", "application/json", `{"title":"项目组会","body":"周五下午见"}`, false},
		{"HTML form", "POST", "/account/preferences", "application/x-www-form-urlencoded", "locale=zh-CN&theme=light", false},
		{"Rich text", "POST", "/editor", "text/html", "<p>Agenda <strong>updated</strong>.</p>", false},
		{"Markdown", "POST", "/docs", "text/markdown", "## Agenda\n\n- Review milestones\n- Confirm date", false},
		{"URL query", "GET", "/catalog?q=%E6%8A%A5%E5%91%8A&page=2", "", "", false},
		{"API read", "GET", "/api/v1/items/42", "", "", false},
		{"Multipart upload", "POST", "/uploads", form.FormDataContentType(), upload.String(), false},
		{"Webhook", "POST", "/webhooks/items", "application/json", `{"event":"item.updated","id":"a13"}`, false},
		{"WebSocket handshake representation", "GET", "/chat", "", "", true},
	}
	for _, mode := range []string{"disabled", "monitor", "enforce"} {
		t.Run(mode, func(t *testing.T) {
			defer ShutdownWAF()
			ResetStatsForTest()
			if err := BuildWAF(&config.Fast_Https{Waf: &config.WAFConfig{
				Mode: mode, Detectors: config.WAFDetectorNames(),
			}}); err != nil {
				t.Fatal(err)
			}
			for _, h2 := range []bool{false, true} {
				proto := "H1"
				if h2 {
					proto = "H2"
				}
				for _, tc := range cases {
					if h2 && tc.h1Only {
						continue
					}
					t.Run(proto+"/"+tc.name, func(t *testing.T) {
						ev := testEvent(tc.method, tc.uri, tc.body)
						ev.RR.Req.H2 = h2
						if tc.mime != "" {
							ev.RR.Req.Headers["Content-Type"] = tc.mime
						}
						if tc.h1Only {
							ev.RR.Req.Headers["Upgrade"] = "websocket"
							ev.RR.Req.Headers["Connection"] = "Upgrade"
							ev.RR.Req.Headers["Sec-WebSocket-Version"] = "13"
							ev.RR.Req.Headers["Sec-WebSocket-Key"] = "dGhlIHNhbXBsZSBub25jZQ=="
						}
						if !Allowed(nil, ev) {
							t.Error("unexpected block of benign request")
						}
						if ev.RR.Req.Path != tc.uri || ev.RR.Req.Method != tc.method || ev.RR.Req.Body.String() != tc.body {
							t.Error("WAF changed the business request")
						}
					})
				}
			}
			s, _ := Snapshot()
			t.Logf("cases=%d inspected=%d blocked=%d monitored=%d logged=%d hits=%v",
				2*len(cases)-1, s.InspectedTotal, s.BlockedTotal, s.MonitoredTotal, s.LoggedTotal, s.ByDetector)
			want := uint64(2*len(cases) - 1)
			if mode == "disabled" {
				want = 0
			}
			if s.InspectedTotal != want || s.BlockedTotal != 0 {
				t.Errorf("inspected=%d blocked=%d; want %d/0", s.InspectedTotal, s.BlockedTotal, want)
			}
		})
	}
}
