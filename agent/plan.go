package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// Plan 是给策略引擎看的步骤列表。仅高置信度的上游操作可以进入人工审批。
type Plan struct {
	ID        string
	EventID   string
	TaskID    string
	Risk      string
	Steps     []string
	Verify    string
	OnFailure string
	Hash      string
}

const (
	planVerifyText    = "重新读取 /runtime 与 upstream 名单，不自动执行"
	planOnFailureText = "停止自动尝试并保留待审批记录"
)

// planCanon 的字段顺序就是哈希输入。不要改成 map。
type planCanon struct {
	EventID   string   `json:"event_id"`
	OnFailure string   `json:"on_failure"`
	Risk      string   `json:"risk"`
	Steps     []string `json:"steps"`
	Verify    string   `json:"verify"`
}

func hashPlan(eventID, risk, verify, onFailure string, steps []string) string {
	if steps == nil {
		steps = []string{}
	}
	raw, _ := json.Marshal(planCanon{
		EventID:   eventID,
		OnFailure: onFailure,
		Risk:      risk,
		Steps:     steps,
		Verify:    verify,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func makePlan(taskID, eventID, classification string, steps []string) Plan {
	if steps == nil {
		steps = []string{}
	}
	risk := "low"
	if classification == "unknown" || classification == "collect_error" || classification == "certificate_read_error" {
		risk = "unknown"
	}
	return Plan{
		ID:        "p_" + eventID,
		EventID:   eventID,
		TaskID:    taskID,
		Risk:      risk,
		Steps:     steps,
		Verify:    planVerifyText,
		OnFailure: planOnFailureText,
		Hash:      hashPlan(eventID, risk, planVerifyText, planOnFailureText, steps),
	}
}

type upstreamFact struct {
	LastHTTPStatus int    `json:"last_http_status,omitempty"`
	Address        string `json:"address"`
	Healthy        *bool  `json:"healthy,omitempty"`
	Health         string `json:"health"`
	Drained        bool   `json:"drained"`
	LocationIDs    []int  `json:"location_ids"`
}

// drainStep 只在一个地址 unhealthy 且其每个 location 均有明确健康、未摘除的备用时提出摘除。
func drainStep(classification, contextJSON string) []string {
	// 端口探测失败不能证明某台后端有故障。全局 5xx 也不能归因到无关站点。
	if classification != "http_5xx_spike" {
		return nil
	}
	rows := upstreamFacts(contextJSON)
	if len(rows) < 2 {
		return nil
	}
	var bad upstreamFact
	covered := map[int]bool{}
	seen := map[string]bool{}
	for _, item := range rows {
		if item.Address == "" || item.Drained {
			continue
		}
		if seen[item.Address] {
			return nil
		}
		seen[item.Address] = true
		switch interpretHealth(item.Health, item.Healthy) {
		case "healthy":
			if item.LastHTTPStatus >= 500 {
				continue
			}
			for _, id := range item.LocationIDs {
				covered[id] = true
			}
		case "unhealthy":
			if bad.Address != "" {
				return nil
			}
			bad = item
		}
	}
	if len(bad.LocationIDs) == 0 {
		return nil
	}
	for _, row := range rows {
		if row.Drained {
			continue
		}
		if len(row.LocationIDs) == 0 {
			return nil
		}
		for _, id := range row.LocationIDs {
			if !slices.Contains(bad.LocationIDs, id) {
				return nil
			}
		}
	}
	for _, id := range bad.LocationIDs {
		if !covered[id] {
			return nil
		}
	}
	return []string{"upstream drain " + bad.Address}
}

func upstreamFacts(contextJSON string) []upstreamFact {
	var doc struct {
		Runtime json.RawMessage `json:"runtime"`
	}
	if json.Unmarshal([]byte(contextJSON), &doc) != nil || len(doc.Runtime) == 0 || doc.Runtime[0] != '{' {
		return nil
	}
	var snap struct {
		Upstreams []upstreamFact `json:"upstreams"`
		Upstream  struct {
			Upstreams []upstreamFact `json:"upstreams"`
		} `json:"upstream"`
	}
	if json.Unmarshal(doc.Runtime, &snap) != nil {
		return nil
	}
	if len(snap.Upstream.Upstreams) > 0 {
		return snap.Upstream.Upstreams
	}
	return snap.Upstreams
}
