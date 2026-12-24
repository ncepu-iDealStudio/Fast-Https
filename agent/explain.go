package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"fast-https/agent/model"
)

const explainSystem = "只重写故障说明，让管理员更容易读。必须只返回一个 JSON 对象，键为 explanation。" +
	"不要给出命令、步骤、配置修改或授权结论。"

// narrate 只用模型改写 Cause。失败、超时或改写里出现写操作时，保留规则原文。
func narrate(ctx context.Context, p model.Provider, d Diagnosis) (string, string) {
	if p == nil {
		return d.Cause, ""
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	started := time.Now()
	var attempts []model.Attempt
	provider := "unknown"
	audit := func(outcome string) string {
		raw, _ := json.Marshal(map[string]any{"attempts": attempts, "provider": provider, "purpose": "explain", "outcome": outcome, "duration_ms": time.Since(started).Milliseconds()})
		return string(raw)
	}
	// 仅允许发送内置规则摘要，原始事件、证据及标识符留在本机。
	resp, err := p.Generate(cctx, model.Request{Observe: func(a model.Attempt) { attempts = append(attempts, a); provider = a.Provider }, Purpose: "explain", System: explainSystem, User: ruleSummary(d.Classification)})
	if resp != nil && (resp.Provider == "local" || resp.Provider == "external") {
		provider = resp.Provider
	}
	if cctx.Err() != nil {
		return d.Cause, audit("timeout")
	}
	if err != nil || resp == nil {
		return d.Cause, audit("error")
	}
	var body struct {
		Explanation string `json:"explanation"`
	}
	if json.Unmarshal(resp.Content, &body) != nil || strings.TrimSpace(body.Explanation) == "" {
		return d.Cause, audit("invalid")
	}
	text := strings.TrimSpace(body.Explanation)
	if len(text) > 4096 || mutating(text) {
		return d.Cause, audit("blocked")
	}
	return text, audit("success")
}
