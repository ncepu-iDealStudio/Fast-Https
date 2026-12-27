package procctl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPIDDesktopSource(t *testing.T) {
	t.Setenv("FASTHTTPS_DESKTOP_SERVER", "1")
	f := filepath.Join(t.TempDir(), "fast-https.pid")
	if err := WritePid(f); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(f)
	var m map[string]int
	if json.Unmarshal(data, &m) != nil || m["desktop"] != 1 {
		t.Fatal(string(data))
	}
	if pid, err := ReadPid(f); err != nil || pid != os.Getpid() {
		t.Fatal(pid, err)
	}
}
