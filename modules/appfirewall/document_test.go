package appfirewall

import (
	"fast-https/config"
	"github.com/guardianwaf/guardianwaf"
	"strings"
	"testing"
)

func TestDocumentRecheck(t *testing.T) {
	const doc = `<script type="application/json">{}</script>`
	for _, m := range []string{"disabled", "monitor", "enforce"} {
		t.Run(m, func(t *testing.T) {
			defer ShutdownWAF()
			if err := BuildWAF(&config.Fast_Https{Waf: &config.WAFConfig{Mode: m, Detectors: config.WAFDetectorNames()}}); err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{doc, strings.Replace(doc, "{}", `{"year":2026}`, 1)} {
				for _, h2 := range []bool{false, true} {
					ev := testEvent("POST", "/metadata", s)
					ev.RR.Req.H2 = h2
					ev.RR.Req.Headers["Content-Type"] = "text/plain; charset=utf-8"
					if !Allowed(nil, ev) || ev.RR.Req.Body.String() != s {
						t.Fatal("plain text must pass unchanged")
					}
				}
			}
			if m != "enforce" {
				return
			}
			ev := testEvent("POST", "/metadata", doc)
			ev.RR.Req.Headers["Content-Type"] = "text/html"
			if Allowed(nil, ev) {
				t.Fatal("HTML must keep original decision")
			}
		})
	}
}
func TestDocumentScope(t *testing.T) {
	const doc = `<script type="application/json">{}</script>`
	f := guardianwaf.Result{TotalScore: 140, Findings: []guardianwaf.Finding{{Location: "body", Detector: "cmdi", Score: 45, Description: "Output redirection operator detected"}, {Location: "body", Detector: "xss", Score: 95, Description: "Script block detected: <script>...</script>"}}}
	for _, s := range []string{doc + "more", doc + doc, strings.Replace(doc, "{}", "{", 1), strings.Replace(doc, "{}", `{"title":"a&b"}`, 1), strings.Replace(doc, "{}", `{"x":"`+strings.Repeat("x", 4096)+`"}`, 1)} {
		r := toHTTPRequest(testEvent("POST", "/", s))
		r.Header.Set("Content-Type", "text/plain")
		if documentData(r, []byte(s), f) != nil {
			t.Error("invalid document accepted")
		}
	}
	r := toHTTPRequest(testEvent("POST", "/", doc))
	r.Header.Set("Content-Type", "text/plain")
	if documentData(r, []byte(doc), f) == nil {
		t.Fatal("fixture")
	}
	r.Header.Set("Content-Encoding", "gzip")
	if documentData(r, []byte(doc), f) != nil {
		t.Fatal("encoded body")
	}
	r.Header.Del("Content-Encoding")
	f.Findings[0].Location = "query"
	if documentData(r, []byte(doc), f) != nil {
		t.Fatal("non-body signal")
	}
	f.Findings = append(f.Findings, guardianwaf.Finding{})
	if documentData(r, []byte(doc), f) != nil {
		t.Fatal("extra signal")
	}
}
