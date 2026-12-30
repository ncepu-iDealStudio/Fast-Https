package init

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("injected entropy failure")
}

func TestRandomSerialNumberPropagatesEntropyError(t *testing.T) {
	orig := certRandReader
	certRandReader = failingReader{}
	t.Cleanup(func() { certRandReader = orig })

	if serial, err := randomSerialNumber(); err == nil || serial != nil {
		t.Fatalf("expected error and nil serial on entropy failure, got serial=%v err=%v", serial, err)
	}
	if _, err := caTemplate([]byte{1, 2, 3}); err == nil {
		t.Fatal("caTemplate should propagate serial generation error")
	}
	if _, err := leafTemplate([]string{"localhost"}); err == nil {
		t.Fatal("leafTemplate should propagate serial generation error")
	}
}

func TestLeafTemplateNormalizesDeduplicatesAndRejectsInvalidSAN(t *testing.T) {
	tpl, err := leafTemplate([]string{"Example.COM", "example.com", " 127.0.0.1 ", "127.0.0.1", "*.api.example.com"})
	if err != nil {
		t.Fatalf("leafTemplate valid hosts failed: %v", err)
	}
	if tpl.Subject.CommonName != "example.com" {
		t.Fatalf("CommonName = %q, want example.com", tpl.Subject.CommonName)
	}
	if len(tpl.DNSNames) != 2 || tpl.DNSNames[0] != "example.com" || tpl.DNSNames[1] != "*.api.example.com" {
		t.Fatalf("DNSNames = %v, want [example.com *.api.example.com]", tpl.DNSNames)
	}
	if len(tpl.IPAddresses) != 1 || tpl.IPAddresses[0].String() != "127.0.0.1" {
		t.Fatalf("IPAddresses = %v, want [127.0.0.1]", tpl.IPAddresses)
	}

	for _, bad := range [][]string{
		{"../evil"},
		{"a/b.example.com"},
		{`a\b.example.com`},
		{"bad host"},
		{""},
	} {
		if _, err := leafTemplate(bad); err == nil {
			t.Fatalf("leafTemplate(%v) should fail", bad)
		}
	}
}

func TestNewCertRejectsPathTraversalFileStem(t *testing.T) {
	for _, host := range []string{"../escape", "sub/dir", `sub\dir`, "..", "."} {
		if err := newCert([]string{host}); err == nil {
			t.Fatalf("newCert(%q) should reject path traversal stem", host)
		}
	}
}

func TestNewRootAtomicCleanupOnCertWriteFailure(t *testing.T) {
	tmp := t.TempDir()
	keyDir := filepath.Join(tmp, "keys")
	crtDir := filepath.Join(tmp, "certs")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(crtDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 让目标 root.crt 路径变成一个目录，强制 rename 失败。
	crtTarget := filepath.Join(crtDir, "testroot.crt")
	if err := os.Mkdir(crtTarget, 0o755); err != nil {
		t.Fatal(err)
	}

	err := newRootAt(keyDir, crtDir, "testroot")
	if err == nil {
		t.Fatal("newRootAt should fail when cert target is a directory")
	}

	// 私钥必须被清理，不能留下孤立私钥。
	keyTarget := filepath.Join(keyDir, "testroot.key")
	if _, statErr := os.Stat(keyTarget); !os.IsNotExist(statErr) {
		t.Fatalf("orphan CA key %s was not cleaned up (stat err: %v)", keyTarget, statErr)
	}
}

func TestNewRootUsesSHA256TruncatedSKIDAndTightPermissions(t *testing.T) {
	tmp := t.TempDir()
	keyDir := filepath.Join(tmp, "keys")
	crtDir := filepath.Join(tmp, "certs")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(crtDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := newRootAt(keyDir, crtDir, "testroot"); err != nil {
		t.Fatalf("newRootAt failed: %v", err)
	}

	crtPath := filepath.Join(crtDir, "testroot.crt")
	keyPath := filepath.Join(keyDir, "testroot.key")

	cert, err := readCACert(crtPath)
	if err != nil {
		t.Fatalf("readCACert: %v", err)
	}
	if len(cert.SubjectKeyId) != 20 {
		t.Fatalf("SubjectKeyId length = %d, want 20 (RFC 7093 SHA-256 truncated)", len(cert.SubjectKeyId))
	}

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("CA key perm = %o, want 0600", fi.Mode().Perm())
		}
	}

	if err := verifyCAKeyMatchesCert(crtPath, keyPath); err != nil {
		t.Fatalf("verifyCAKeyMatchesCert should succeed for paired files: %v", err)
	}

	// 写入一把不匹配的私钥，验证 migrateCaKey 能发现错配。
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	otherDER, err := x509.MarshalPKCS8PrivateKey(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	otherPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: otherDER})
	if err := os.WriteFile(keyPath, otherPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrateCaKeyAt(keyDir, crtDir, "testroot"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("migrateCaKeyAt should reject mismatched existing key, got: %v", err)
	}
}
