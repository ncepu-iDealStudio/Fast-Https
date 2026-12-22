package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestCAPEM(t *testing.T, dir, name string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Upstream CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create ca cert: %v", err)
	}
	p := filepath.Join(dir, name)
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatalf("write ca pem: %v", err)
	}
	return p
}

func writeMinimalMainConfig(t *testing.T, dir, siteJSON string) string {
	t.Helper()
	confDir := filepath.Join(dir, "conf.d")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatalf("mkdir conf.d: %v", err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "site.json"), []byte(siteJSON), 0o600); err != nil {
		t.Fatalf("write site.json: %v", err)
	}
	mainPath := filepath.Join(dir, "fast-https.json")
	mainJSON := `{
  "http": {
    "include": ["` + filepath.ToSlash(confDir) + `"]
  }
}`
	if err := os.WriteFile(mainPath, []byte(mainJSON), 0o600); err != nil {
		t.Fatalf("write main config: %v", err)
	}
	return mainPath
}

func TestValidateProxySSL_ValidCA(t *testing.T) {
	dir := t.TempDir()
	caPath := writeTestCAPEM(t, dir, "upstream-ca.pem")
	site := `{
  "listen": [8080],
  "server_name": "shop.example.com",
  "location": [
    {
      "url": "/api",
      "type": "proxy",
      "proxy_pass": "https://10.0.0.5:9443",
      "proxy_ssl": {
        "ca": "` + filepath.ToSlash(caPath) + `",
        "server_name": "backend.internal"
      }
    }
  ]
}`
	cfgPath := writeMinimalMainConfig(t, dir, site)
	if err := ValidateConfigFile(cfgPath); err != nil {
		t.Fatalf("expected valid config, got error: %v", err)
	}
}

func TestValidateProxySSL_MissingCA(t *testing.T) {
	dir := t.TempDir()
	site := `{
  "listen": [8080],
  "server_name": "shop.example.com",
  "location": [
    {
      "url": "/api",
      "type": "proxy",
      "proxy_pass": "https://10.0.0.5:9443",
      "proxy_ssl": {
        "ca": "` + filepath.ToSlash(filepath.Join(dir, "missing.pem")) + `"
      }
    }
  ]
}`
	cfgPath := writeMinimalMainConfig(t, dir, site)
	err := ValidateConfigFile(cfgPath)
	if err == nil || !strings.Contains(err.Error(), "proxy_ssl.ca not found") {
		t.Fatalf("expected missing ca error, got: %v", err)
	}
}

func TestValidateProxySSL_InvalidPEM(t *testing.T) {
	dir := t.TempDir()
	badCA := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(badCA, []byte("not a valid pem"), 0o600); err != nil {
		t.Fatalf("write bad pem: %v", err)
	}
	site := `{
  "listen": [8080],
  "server_name": "shop.example.com",
  "location": [
    {
      "url": "/api",
      "type": "proxy",
      "proxy_pass": "https://10.0.0.5:9443",
      "proxy_ssl": {
        "ca": "` + filepath.ToSlash(badCA) + `"
      }
    }
  ]
}`
	cfgPath := writeMinimalMainConfig(t, dir, site)
	err := ValidateConfigFile(cfgPath)
	if err == nil || !strings.Contains(err.Error(), "no valid PEM certificate") {
		t.Fatalf("expected invalid PEM error, got: %v", err)
	}
}

func TestValidateProxySSL_RejectedForHTTPProxy(t *testing.T) {
	dir := t.TempDir()
	site := `{
  "listen": [8080],
  "server_name": "shop.example.com",
  "location": [
    {
      "url": "/api",
      "type": "proxy",
      "proxy_pass": "http://10.0.0.5:8080",
      "proxy_ssl": {
        "server_name": "backend.internal"
      }
    }
  ]
}`
	cfgPath := writeMinimalMainConfig(t, dir, site)
	err := ValidateConfigFile(cfgPath)
	if err == nil || !strings.Contains(err.Error(), "only valid for https:// proxy_pass") {
		t.Fatalf("expected non-https rejection, got: %v", err)
	}
}
