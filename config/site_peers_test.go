package config

import (
	"strings"
	"testing"
)

func TestEditPeerArray(t *testing.T) {
	raw := []byte(`{"listen":80,"server_name":"local","location":[{"type":"proxy","url":"/","proxy_pass":["http://first","http://second"]}]}`)
	old, err := ParseSiteInput(raw)
	if err != nil {
		t.Fatal(err)
	}
	after := old
	after.ServerName = "other"
	got, err := PatchSiteFile(raw, old, after)
	if err != nil || !strings.Contains(string(got), `["http://first","http://second"]`) {
		t.Fatalf("%s %v", got, err)
	}
	out, err := after.MarshalJSONFile()
	if err != nil || !strings.Contains(string(out), "http://second") {
		t.Fatalf("%s %v", out, err)
	}
}
