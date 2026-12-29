// Command wafhealth reads a saved Fast-Https /runtime snapshot. It never
// accesses the network, edits configuration or repeats arbitrary input fields.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

const maxSnapshotBytes = 1 << 20

type snapshot struct {
	Schema string `json:"schema_version"`
	WAF    *struct {
		Quota     *uint64 `json:"log_quota_suppressed_total"`
		Capacity  *uint64 `json:"log_capacity_suppressed_total"`
		Enabled   *bool   `json:"enabled"`
		Mode      string  `json:"mode"`
		Inspected *uint64 `json:"inspected_total"`
		Blocked   *uint64 `json:"blocked_total"`
		Monitored *uint64 `json:"monitored_total"`
		Excluded  *uint64 `json:"exclusions_count"`
	} `json:"waf"`
}

type report struct {
	Schema    string   `json:"report_version"`
	Status    string   `json:"status"`
	Mode      string   `json:"mode,omitempty"`
	Inspected *uint64  `json:"inspected_total,omitempty"`
	Blocked   *uint64  `json:"blocked_total,omitempty"`
	Monitored *uint64  `json:"monitored_total,omitempty"`
	Excluded  *uint64  `json:"exclusions_count,omitempty"`
	Quota     *uint64  `json:"log_quota_suppressed_total,omitempty"`
	Capacity  *uint64  `json:"log_capacity_suppressed_total,omitempty"`
	Notes     []string `json:"notes"`
}

func generate(in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(in, maxSnapshotBytes+1))
	if err != nil {
		return errors.New("cannot read runtime snapshot")
	}
	if len(data) > maxSnapshotBytes {
		return errors.New("runtime snapshot exceeds 1 MiB")
	}
	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return errors.New("invalid runtime snapshot JSON")
	}
	if snap.Schema != "1" {
		return errors.New("unsupported runtime snapshot schema")
	}
	result := report{Schema: "1", Status: "unknown", Notes: []string{"point_in_time_not_a_coverage_claim"}}
	if w := snap.WAF; w == nil || w.Enabled == nil {
		result.Notes = append(result.Notes, "waf_state_missing")
	} else {
		switch {
		case !*w.Enabled && w.Mode == "disabled":
			result.Mode, result.Status = "disabled", "disabled"
		case *w.Enabled && w.Mode == "monitor":
			result.Mode, result.Status = "monitor", "observe_only"
			result.Notes = append(result.Notes, "monitor_does_not_block")
		case *w.Enabled && w.Mode == "enforce":
			result.Mode, result.Status = "enforce", "enforcing"
		default:
			result.Notes = append(result.Notes, "waf_state_inconsistent")
		}
		result.Inspected, result.Blocked, result.Monitored, result.Excluded = w.Inspected, w.Blocked, w.Monitored, w.Excluded
		result.Quota = w.Quota
		result.Capacity = w.Capacity
		if w.Inspected == nil {
			result.Notes = append(result.Notes, "inspection_counter_missing")
		} else if *w.Inspected == 0 {
			result.Notes = append(result.Notes, "no_observed_inspections")
		}
		if w.Excluded != nil && *w.Excluded > 0 {
			result.Notes = append(result.Notes, "review_configured_exclusions")
		}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "--request-id" {
		if err := findEvent(os.Stdin, os.Stdout, os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, "wafhealth:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: wafhealth < runtime.json OR wafhealth --request-id ID < safe.log")
		os.Exit(2)
	}
	if err := generate(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "wafhealth:", err)
		os.Exit(1)
	}
}
