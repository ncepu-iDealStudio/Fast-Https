package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestEventSummary(t *testing.T) {
	const row = `{"kind":"safe","request_id":"abc","reject_reason":"waf","event_type":"waf_log","action":"document_rechecked","blocked":false,"detectors":"xss,private","score":140,"path":"/private"}`
	var b bytes.Buffer
	if err := findEvent(strings.NewReader(row), &b, "abc"); err != nil || strings.Contains(b.String(), "private") || !strings.Contains(b.String(), "audit_allowed") || !strings.Contains(b.String(), `"document_rechecked":true`) {
		t.Fatal(b.String(), err)
	}
	for _, bad := range []string{"", row + "\n" + row, row + "\n!", strings.Repeat(" ", 65537), strings.Replace(row, "abc", "abc1", 1)} {
		b.Reset()
		if findEvent(strings.NewReader(bad), &b, "abc") == nil || b.Len() != 0 {
			t.Fatal("ambiguous, oversized or missing record")
		}
	}
	for _, reason := range []string{"body_too_large", "location_limit"} {
		b.Reset()
		if err := findEvent(strings.NewReader(strings.Replace(row, `"waf"`, `"`+reason+`"`, 1)), &b, "abc"); err != nil || !strings.Contains(b.String(), "pre_waf:") {
			t.Fatal(reason)
		}
	}
}
