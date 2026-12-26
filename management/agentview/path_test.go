package agentview

import (
	"fast-https/config"
	"path/filepath"
	"testing"
)

func TestAgentPackageDir(t *testing.T) {
	t.Setenv(EnvDir, "")
	if got, want := ResolveDir(""), filepath.Join(config.FAST_HTTPS_STATE_DIR, "agent"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	t.Setenv(EnvDir, "env")
	if ResolveDir("") != "env" || ResolveDir("arg") != "arg" {
		t.Fatal("directory precedence")
	}
}
