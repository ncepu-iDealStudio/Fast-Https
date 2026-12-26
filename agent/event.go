package main

import "encoding/json"

// lineEvent 是 events.jsonl 里 Agent 需要的字段。其余键忽略。
type lineEvent struct {
	Evidence   json.RawMessage `json:"evidence,omitempty"`
	Time       string          `json:"time"`
	Type       string          `json:"type"`
	Severity   string          `json:"severity"`
	Message    string          `json:"message"`
	NotAfter   string          `json:"not_after,omitempty"`
	IncidentID string          `json:"incident_id,omitempty"`
	EventID    string          `json:"event_id"`
	Snapshot   *lineSnapshot   `json:"snapshot"`
}

type lineSnapshot struct {
	PID               int             `json:"pid"`
	StartedAt         string          `json:"started_at"`
	RequestsDelta     json.RawMessage `json:"requests_delta,omitempty"`
	Responses5xxDelta json.RawMessage `json:"responses_5xx_delta,omitempty"`
}

type errorWindow struct {
	Requests     uint64 `json:"requests"`
	Responses5xx uint64 `json:"responses_5xx"`
}

// 可选的窗口统计解析失败时仍接收原事件。
func (ev lineEvent) observationJSON() string {
	if ev.Type == "5xx_ratio" && ev.Snapshot != nil && len(ev.Evidence) == 0 {
		var w errorWindow
		if json.Unmarshal(ev.Snapshot.RequestsDelta, &w.Requests) == nil && json.Unmarshal(ev.Snapshot.Responses5xxDelta, &w.Responses5xx) == nil && w.valid() {
			raw, _ := json.Marshal(w)
			return string(raw)
		}
	}
	return string(ev.Evidence)
}

func (w errorWindow) valid() bool { return w.Responses5xx > 0 && w.Responses5xx <= w.Requests }

func parseLine(raw string) (lineEvent, error) {
	var ev lineEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return lineEvent{}, err
	}
	return ev, nil
}
