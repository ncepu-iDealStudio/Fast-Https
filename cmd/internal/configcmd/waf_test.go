package configcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigWAFDryRunAndShow(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "fast-https.json")
	raw := `{
  // 主配置注释保留
  "http": {
    "server": [
      {
        "listen": "80",
        "server_name": "a.local",
        "location": [{ "url": "/", "type": "local", "root": "httpdoc" }]
      }
    ]
  }
}
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	// dry-run 写入模式、阈值和检测器
	cmd := newConfigWAFCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{
		"--config", cfgPath,
		"--mode", "monitor",
		"--block-threshold", "60",
		"--log-threshold", "20",
		"--detectors", "sqli,xss,ssti",
		"--dry-run",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	got := out.String()
	for _, want := range []string{`"mode": "monitor"`, `"block_threshold": 60`, `"log_threshold": 20`, `"ssti"`, `// 主配置注释保留`} {
		if !strings.Contains(got, want) {
			t.Errorf("dry-run output missing %s:\n%s", want, got)
		}
	}

	// 非法阈值必须拒绝
	badCmd := newConfigWAFCmd()
	badCmd.SetOut(&bytes.Buffer{})
	badCmd.SetArgs([]string{
		"--config", cfgPath,
		"--block-threshold", "30",
		"--log-threshold", "40",
		"--dry-run",
	})
	if err := badCmd.Execute(); err == nil {
		t.Fatal("expected validation error when log_threshold >= block_threshold")
	}

	// show 未配置
	showCmd := newConfigWAFCmd()
	var showOut bytes.Buffer
	showCmd.SetOut(&showOut)
	showCmd.SetArgs([]string{"show", "--config", cfgPath})
	if err := showCmd.Execute(); err != nil {
		t.Fatalf("show failed: %v", err)
	}
	if !strings.Contains(showOut.String(), "waf 未配置") {
		t.Errorf("unexpected show output: %s", showOut.String())
	}
}
