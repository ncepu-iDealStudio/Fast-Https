package metrics

import (
	"encoding/json"
	"sync"
	"testing"
)

func TestSnapshotIncludesConfigSHA256AndRetainsOnFailure(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)

	const digestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const digestB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	SetConfigSHA256(digestA)
	MarkRunning()

	snapA := TakeSnapshot()
	if snapA.Server.ConfigSHA256 != digestA {
		t.Fatalf("初始快照 config_sha256=%q，期望 %q", snapA.Server.ConfigSHA256, digestA)
	}

	// 验证 JSON 序列化字段名与 schema_version 兼容
	raw, err := json.Marshal(snapA)
	if err != nil {
		t.Fatalf("序列化快照失败: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("反序列化快照失败: %v", err)
	}
	if decoded["schema_version"] != SchemaVersion {
		t.Fatalf("schema_version 变更破坏兼容: %v", decoded["schema_version"])
	}
	srvObj, ok := decoded["server"].(map[string]any)
	if !ok || srvObj["config_sha256"] != digestA {
		t.Fatalf("JSON server.config_sha256 异常: %v", decoded["server"])
	}

	// 合法更新：摘要与 generation 同步变化
	SetConfigSHA256(digestB)
	NoteReloadSuccess()
	snapB := TakeSnapshot()
	if snapB.Server.ConfigGeneration != 1 || snapB.Server.ConfigSHA256 != digestB {
		t.Fatalf("合法更新后快照不一致: gen=%d sha=%q", snapB.Server.ConfigGeneration, snapB.Server.ConfigSHA256)
	}

	// 重载失败：只记失败次数，保留旧摘要 digestB
	NoteReloadFailure()
	snapC := TakeSnapshot()
	if snapC.Server.ReloadFailedTotal != 1 || snapC.Server.ConfigSHA256 != digestB {
		t.Fatalf("重载失败后未保留旧摘要: fail=%d sha=%q", snapC.Server.ReloadFailedTotal, snapC.Server.ConfigSHA256)
	}

	// 并发读写快照竞态检测
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if id%2 == 0 {
					SetConfigSHA256(digestA)
				} else {
					_ = TakeSnapshot().Server.ConfigSHA256
				}
			}
		}(i)
	}
	wg.Wait()
}
