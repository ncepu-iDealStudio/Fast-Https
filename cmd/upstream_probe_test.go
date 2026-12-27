package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpstreamProbeCLI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	out, _, code := runCLI(t, "upstream", "probe", addr, "--path", "/healthz", "--expect", "200", "--timeout-ms", "1000", "--json")
	if code != 0 {
		t.Fatalf("probe ok failed: code=%d %s", code, out)
	}
	data := decodeOneDocument(t, out)["data"].(map[string]any)
	if data["ok"] != true || data["phase"] != "ok" || data["http_status"] != float64(200) {
		t.Fatalf("unexpected probe ok data: %+v", data)
	}

	outFail, _, codeFail := runCLI(t, "upstream", "probe", addr, "--path", "/bad", "--expect", "200", "--json")
	if codeFail != 0 {
		t.Fatalf("probe fail command should return exit 0 with ok=false payload: code=%d %s", codeFail, outFail)
	}
	failData := decodeOneDocument(t, outFail)["data"].(map[string]any)
	if failData["ok"] != false || failData["phase"] != "status" || failData["http_status"] != float64(503) {
		t.Fatalf("unexpected probe fail data: %+v", failData)
	}

	if _, _, badCode := runCLI(t, "upstream", "probe", addr, "--timeout-ms", "50", "--json"); badCode != 2 {
		t.Fatalf("invalid timeout-ms should return usage error 2, got %d", badCode)
	}
}
