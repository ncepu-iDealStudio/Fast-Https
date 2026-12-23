package cmd

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentTaskAnalysisReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.db")
	writeAgentFixture(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	get := func(flags ...string) string {
		out, _, code := runCLI(t, append([]string{"agent", "task", "get", "t1", "--state-dir", dir}, flags...)...)
		if code != 0 {
			t.Fatal(code, out)
		}
		return out
	}
	if strings.Contains(get("--json"), "analysis") {
		t.Fatal("legacy database")
	}
	if _, err = db.Exec(`CREATE TABLE agent_analysis(task_id TEXT PRIMARY KEY,status TEXT,result_json TEXT);
 INSERT INTO agent_analysis VALUES('t1','success','{"possible_causes":["上游异常"],"missing_evidence":["请求链路"],"checks":["核查上游"],"token":"private-key"}')`); err != nil {
		t.Fatal(err)
	}
	out := get("--json")
	for _, value := range []string{"analysis", "possible_causes", "missing_evidence", "checks", "上游异常", "http_5xx_spike", "WAITING_APPROVAL"} {
		if !strings.Contains(out, value) {
			t.Error(value, out)
		}
	}
	if strings.Contains(out, "private-key") {
		t.Error(out)
	}
	if out = get(); !strings.Contains(out, "可能原因") || !strings.Contains(out, "核查上游") || !strings.Contains(out, "请求链路") {
		t.Fatal(out)
	}
	if _, err = db.Exec("UPDATE agent_analysis SET status='timeout',result_json=NULL"); err != nil {
		t.Fatal(err)
	}
	if out = get("--json"); !strings.Contains(out, "timeout") || !strings.Contains(out, "http_5xx_spike") {
		t.Fatal(out)
	}
}
