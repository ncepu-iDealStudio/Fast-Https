package cmd

import (
	"path/filepath"
	"testing"

	"fast-https/management/rtclient"
	"fast-https/modules/proxy"
)

func TestDrainStillAllowedRequiresBackupPerLocation(t *testing.T) {
	groups := [][]string{{"a", "b"}, {"a", "c"}, {"d"}}
	rows := []rtclient.UpstreamAddrInfo{
		{Address: "a", Health: "unhealthy"}, {Address: "b", Health: "healthy"},
		{Address: "c", Health: "unknown"}, {Address: "d", Health: "healthy"},
	}
	if err := drainStillAllowed(groups, nil, rows, "a"); err == nil {
		t.Fatal("unrelated healthy peer counted as backup")
	}
	rows[2].Health = "healthy"
	if err := drainStillAllowed(groups, nil, rows, "a"); err != nil {
		t.Fatal(err)
	}
	if err := drainStillAllowed(groups, []string{"c"}, rows, "a"); err == nil {
		t.Fatal("locally drained peer counted as backup")
	}
	rows[2].Drained = true
	if err := drainStillAllowed(groups, nil, rows, "a"); err == nil {
		t.Fatal("runtime-drained peer counted as backup")
	}
}

func TestDrainRechecksBackupAtWriteAndVerification(t *testing.T) {
	dir := t.TempDir()
	cfg := writeProxyConfig(t, dir)
	t.Setenv("FASTHTTPS_UPSTREAM_DRAIN_FILE", filepath.Join(dir, "drained.json"))
	const target = "10.0.0.1:8080"
	serveApproveRuntime(t, twoUpstreamRuntime("unhealthy", "healthy"))
	if err := recheckDrain("drain", target, cfg); err != nil {
		t.Fatal(err)
	}
	serveApproveRuntime(t, twoUpstreamRuntime("unhealthy", "unknown"))
	if err := applyApprovedDrain("drain", target, cfg); err == nil || len(proxy.DrainedList()) != 0 {
		t.Fatalf("wrote drain without healthy backup: err=%v list=%v", err, proxy.DrainedList())
	}
	if err := proxy.SaveDrained([]string{target}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := verifyDrainEffect("drain", target, cfg); err == nil {
		t.Fatal("verified drain without a healthy backup")
	}
}

func TestOldHealthyFalseDoesNotAllowDrain(t *testing.T) {
	no := false
	yes := true
	rows := []rtclient.UpstreamAddrInfo{
		{Address: "10.0.0.1:8080", Healthy: &no},
		{Address: "10.0.0.2:8080", Healthy: &yes},
	}
	if err := drainStillAllowed([][]string{{rows[0].Address, rows[1].Address}}, nil, rows, rows[0].Address); err == nil {
		t.Fatal("old healthy=false was treated as a drain candidate")
	}
}
