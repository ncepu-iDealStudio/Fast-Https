package siteops

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"fast-https/config"
)

func TestSiteAddTLSWritesDefaultCertPathsWhenMissing(t *testing.T) {
	live, doc, eng, _ := writeLive(t, "live.example")

	res, err := Run(context.Background(), eng, RunInput{
		LiveMain:  live,
		RequestID: "tls-default-cert",
		Command:   "site.add",
		Summary:   "add tls site without pre-existing cert",
		Args:      map[string]string{"domain": "localhost"},
		Mutate: func(_ string, dirs []string) error {
			_, err := Add(dirs, AddInput{
				Domain:  "localhost",
				Root:    doc,
				Listens: []string{"28443 ssl"},
				TLS:     true,
			})
			return err
		},
	})
	if err != nil {
		t.Fatalf("site add --tls failed: %v", err)
	}
	if res.Diff.Identical {
		t.Fatalf("expected diff for newly added TLS site")
	}

	raw, err := os.ReadFile(filepath.Join(filepath.Dir(live), "conf.d", "localhost.json"))
	if err != nil {
		t.Fatalf("read generated site json: %v", err)
	}
	var got struct {
		SSLCertificate    string `json:"ssl_certificate"`
		SSLCertificateKey string `json:"ssl_certificate_key"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal site json: %v", err)
	}

	wantCert := filepath.Join(config.CERT_DIR, "localhost.pem")
	wantKey := filepath.Join(config.CERT_DIR, "localhost-key.pem")
	if got.SSLCertificate != wantCert {
		t.Fatalf("expected ssl_certificate %q, got %q", wantCert, got.SSLCertificate)
	}
	if got.SSLCertificateKey != wantKey {
		t.Fatalf("expected ssl_certificate_key %q, got %q", wantKey, got.SSLCertificateKey)
	}
}
