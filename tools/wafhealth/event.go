package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fast-https/config"
	"io"
	"strings"
)

// Output is intentionally not a projection of the raw log. Emit only fixed
// vocabulary and numbers. An absent ID is not evidence a request passed.
type eventSummary struct {
	Decision  string   `json:"decision"`
	Score     int      `json:"score"`
	Detectors []string `json:"detectors"`
	Rechecked bool     `json:"document_rechecked"`
	Previous  uint64   `json:"suppressed_prev_sec"`
}

func findEvent(in io.Reader, out io.Writer, id string) error {
	if len(id) == 0 || len(id) > 128 || strings.TrimSpace(id) != id {
		return errors.New("invalid request id")
	}
	const limit = 16 << 20
	reader := &io.LimitedReader{R: in, N: limit + 1}
	scan := bufio.NewScanner(reader)
	var result *eventSummary
	for scan.Scan() {
		if len(strings.TrimSpace(scan.Text())) == 0 {
			continue
		}
		var e struct {
			ID        string `json:"request_id"`
			Kind      string `json:"kind"`
			Type      string `json:"event_type"`
			Reason    string `json:"reject_reason"`
			Action    string `json:"action"`
			Detectors string `json:"detectors"`
			Score     int    `json:"score"`
			Blocked   *bool  `json:"blocked"`
			Previous  uint64 `json:"suppressed_prev_sec"`
		}
		if json.Unmarshal(scan.Bytes(), &e) != nil {
			return errors.New("invalid security JSONL")
		}
		if e.ID != id || e.Kind != "safe" {
			continue
		}
		if result != nil {
			return errors.New("ambiguous request id")
		}
		result = &eventSummary{Decision: "unknown"}
		if e.Reason != "waf" {
			switch e.Reason {
			case "body_too_large", "header_too_large", "location_limit", "rate_limit", "blacklist":
				result.Decision = "pre_waf:" + e.Reason
			}
			continue
		}
		if e.Blocked == nil {
			continue
		}
		switch {
		case e.Type == "waf_block" && *e.Blocked:
			result.Decision = "blocked"
		case e.Type == "waf_monitor" && !*e.Blocked:
			result.Decision = "monitored"
		case e.Type == "waf_log" && !*e.Blocked:
			result.Decision = "audit_allowed"
		default:
			continue
		}
		result.Score = e.Score
		result.Previous = e.Previous
		result.Rechecked = e.Action == "document_rechecked" && !*e.Blocked
		for _, name := range config.WAFDetectorNames() {
			if strings.Contains(","+e.Detectors+",", ","+name+",") {
				result.Detectors = append(result.Detectors, name)
			}
		}
	}
	if scan.Err() != nil || reader.N == 0 {
		return errors.New("unreadable log or size limit exceeded")
	}
	if result == nil {
		return errors.New("no matching security event")
	}
	return json.NewEncoder(out).Encode(result)
}
