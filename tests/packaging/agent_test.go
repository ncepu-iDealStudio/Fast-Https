package packaging

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGoreleaserShipsAgent(t *testing.T) {
	checkPackagedService(t, "agent")
}

func TestAgentUnitIsIndependentOfServer(t *testing.T) {
	unit := readPkgFile(t, "build/packaging/systemd/fast-https-agent.service")
	for _, want := range []string{
		"ExecStart=/usr/bin/fast-https-agent -config /etc/fast-https/agent.json",
		"User=fast-https-agent",
		"StateDirectory=fast-https/agent",
		"StateDirectoryMode=0700",
		"NoNewPrivileges=yes",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("Agent 单元缺少 %q", want)
		}
	}
	for _, banned := range []string{"Requires=fast-https", "BindsTo=fast-https", "PartOf=fast-https"} {
		if strings.Contains(unit, banned) {
			t.Errorf("Agent 单元不应包含 %q", banned)
		}
	}
}

func TestPackagedAgentConfigUsesFHSPaths(t *testing.T) {
	raw := readPkgFile(t, "build/packaging/agent.json")
	var cfg map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("agent.json: %v", err)
	}
	if cfg["monitor_dir"] != "/var/log/fast-https/monitor" {
		t.Errorf("monitor_dir = %v", cfg["monitor_dir"])
	}
	if cfg["state_dir"] != "/var/lib/fast-https/agent" {
		t.Errorf("state_dir = %v", cfg["state_dir"])
	}
	if cfg["fast_https_bin"] != "/usr/bin/fast-https" {
		t.Errorf("fast_https_bin = %v", cfg["fast_https_bin"])
	}
}

func TestPreremoveStopsAgent(t *testing.T) {
	code := stripComments(readPkgFile(t, "build/packaging/linux/preremove.sh"))
	agent := strings.Index(code, "systemctl stop fast-https-agent")
	mon := strings.Index(code, "systemctl stop fast-https-monitor")
	if agent < 0 || mon < 0 || agent > mon {
		t.Fatalf("agent stop %d, monitor stop %d", agent, mon)
	}
	if !strings.Contains(code, "/usr/bin/fast-https-agent") {
		t.Fatal("preremove.sh 未把 Agent 二进制算进残留进程")
	}
}

func TestPostremovePurgesAgentConfig(t *testing.T) {
	code := stripComments(readPkgFile(t, "build/packaging/linux/postremove.sh"))
	caseIdx := strings.Index(code, `case "$1" in`)
	idx := strings.Index(code, "/etc/fast-https/agent.json")
	if caseIdx < 0 || idx < caseIdx {
		t.Fatal("purge 分支应删除 /etc/fast-https/agent.json")
	}
}

func TestSpecInstallsAgent(t *testing.T) {
	spec := readPkgFile(t, "build/spec")
	for _, want := range []string{
		"go build -o fast-https-agent",
		"install -m 0755 fast-https-agent",
		"build/packaging/agent.json",
		"%{_bindir}/fast-https-agent",
		"%config(noreplace) %{_sysconfdir}/%{name}/agent.json",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("build/spec 缺少 %q", want)
		}
	}
}

func TestNSISChecksAgent(t *testing.T) {
	nsi := readPkgFile(t, "build/installer/windows/fast-https.nsi")
	if !strings.Contains(nsi, `!define AGENT_EXE "fast-https-agent.exe"`) {
		t.Fatal("未定义 AGENT_EXE")
	}
	if strings.Count(nsi, `!insertmacro RequireIdle "$INSTDIR\${AGENT_EXE}"`) != 2 {
		t.Fatal("安装和卸载都应检查本实例 Agent 文件占用")
	}
}
