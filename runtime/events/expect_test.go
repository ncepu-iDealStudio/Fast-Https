package events

import (
	"fast-https/core"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExpectUnknownTokenRejectedWith417(t *testing.T) {
	// H1: Expect 同时包含 100-continue 与未知 expectation 时必须返回 417（RT-020）。
	req := request.RequestInit(false)
	req.Protocol = "HTTP/1.1"
	req.Headers["Expect"] = "100-continue, x-custom-ext"
	ev := core.NewEvent(nil, nil)
	ev.RR.Req = req
	ev.RR.Res = response.ResponseInit()
	ev.EventWrite = func(_ *core.Event, _ []byte) error { return nil }

	if handleExpectation(ev) {
		t.Fatal("H1 handleExpectation must reject mixed unknown Expect token")
	}
	if !strings.Contains(ev.RR.Res.FirstLine, "417") {
		t.Fatalf("expected 417 response, got %q", ev.RR.Res.FirstLine)
	}

	// H2: 同理，混合未知 token 必须回 417。
	rec := httptest.NewRecorder()
	h2Req := httptest.NewRequest(http.MethodPost, "/upload", nil)
	h2Req.Header.Set("Expect", "100-continue, unknown-expect")
	if h2ExpectationOK(rec, h2Req) {
		t.Fatal("H2 h2ExpectationOK must reject mixed unknown Expect token")
	}
	if rec.Code != http.StatusExpectationFailed {
		t.Fatalf("expected 417 on H2, got %d", rec.Code)
	}
}
