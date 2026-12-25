package main

import (
	"math"
	"testing"
)

func TestCompareReportsThresholds(t *testing.T) {
	baseline := report{Results: []result{
		{Scenario: "static", QPS: 100, BinaryBytes: 1000},
		{Scenario: "proxy", QPS: 200, BinaryBytes: 1000},
		{Scenario: "mixed", QPS: 300, BinaryBytes: 1000},
	}}
	candidate := report{Results: []result{
		{Scenario: "static", QPS: 103, BinaryBytes: 1050},
		{Scenario: "proxy", QPS: 206, BinaryBytes: 1050},
		{Scenario: "mixed", QPS: 309, BinaryBytes: 1050},
	}}
	cmp, err := compareReports(baseline, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if !cmp.RecommendPGO {
		t.Fatalf("收益 3%% 且体积增幅 5%% 应建议采用：%+v", cmp)
	}
	if math.Abs(cmp.QPSGainPercent-3) > 0.000001 {
		t.Fatalf("QPS 收益 = %f, want 3", cmp.QPSGainPercent)
	}
	if math.Abs(cmp.BinaryGrowthPercent-5) > 0.000001 {
		t.Fatalf("体积增幅 = %f, want 5", cmp.BinaryGrowthPercent)
	}

	candidate.Results[0].QPS = 102.9
	cmp, err = compareReports(baseline, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if cmp.RecommendPGO {
		t.Fatal("几何平均收益低于 3% 时不应建议采用")
	}
}

func TestCompareReportsRejectsRequestErrors(t *testing.T) {
	baseline := report{Results: []result{{Scenario: "static", QPS: 100, BinaryBytes: 1000}}}
	candidate := report{Results: []result{{Scenario: "static", QPS: 110, BinaryBytes: 1000, Errors: 1}}}
	if _, err := compareReports(baseline, candidate); err == nil {
		t.Fatal("含请求错误的报告不能用于 PGO 结论")
	}
}

func TestScenarioPath(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		id       uint64
		want     string
	}{
		{scenario: "static", id: 1, want: "/index.html"},
		{scenario: "proxy", id: 1, want: "/api/health"},
		{scenario: "mixed", id: 1, want: "/api/health"},
		{scenario: "mixed", id: 2, want: "/index.html"},
	} {
		got, err := scenarioPath(tc.scenario, tc.id)
		if err != nil || got != tc.want {
			t.Fatalf("scenarioPath(%q, %d) = %q, %v; want %q", tc.scenario, tc.id, got, err, tc.want)
		}
	}
	if _, err := scenarioPath("unknown", 1); err == nil {
		t.Fatal("未知场景必须报错")
	}
}
