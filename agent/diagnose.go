package main

import (
	"encoding/json"
	"strconv"
	"time"
)

// Diagnosis 是规则诊断结果。原因引用事件原文，不调用模型。
type Diagnosis struct {
	Classification string
	Subject        string
	Cause          string
	Impact         string
	Evidence       []string
	NeedsHuman     bool
}

func diagnose(monitorType, message, startedAt, contextJSON string) Diagnosis {
	class := classify(monitorType)
	subject := "server"
	if startedAt != "" {
		subject = "server started_at=" + startedAt
	}
	cause := causeText(class, message, contextJSON)
	needs := class != "service_restarted" && class != "recovered"
	return Diagnosis{
		Classification: class,
		Subject:        subject,
		Cause:          cause,
		Impact:         impactText(class),
		Evidence:       []string{"event.message", "runtime"},
		NeedsHuman:     needs,
	}
}

func classify(monitorType string) string {
	switch monitorType {
	case "unreachable":
		return "service_unavailable"
	case "recovered":
		return "recovered"
	case "restarted":
		return "service_restarted"
	case "5xx_ratio":
		return "http_5xx_spike"
	case "port_probe":
		return "port_unreachable"
	case "stuck_suspected":
		return "stuck_suspected"
	case "collect_error":
		return "collect_error"
	case "certificate_expiring":
		return "certificate_expiring"
	case "certificate_read_error":
		return "certificate_read_error"
	case "high_load":
		return "overload_sustained"
	case "high_load_recovered", "disk_low_recovered":
		return "recovered"
	case "disk_low":
		return "disk_low"
	case "memory_growth":
		return "memory_growth"
	default:
		return "unknown"
	}
}

func ruleSummary(class string) string {
	base := map[string]string{
		"service_unavailable":    "服务快照连续采集失败。",
		"http_5xx_spike":         "最近窗口内 5xx 比例升高。",
		"port_unreachable":       "运行接口正常，但业务端口探测失败。",
		"stuck_suspected":        "活动请求长时间不降，且累计请求不再增长。",
		"service_restarted":      "进程 pid 或启动时间发生变化。",
		"collect_error":          "采集失败类别发生变化。",
		"certificate_expiring":   "证书剩余天数低于阈值。",
		"certificate_read_error": "证书文件无法读取。",
		"overload_sustained":     "资源压力与业务质量连续多个窗口同时恶化。",
		"overload_suspected":     "双通道超时但存在过载证据，已暂缓重启。",
		"hang_uncertain":         "双通道超时但系统资源证据冲突或不足，需人工核查。",
		"disk_low":               "日志或状态目录所在磁盘可用空间不足。",
		"memory_growth":          "跨越多次 GC 后进程驻留内存与堆占用持续增长。",
		"recovered":              "采集已恢复。",
		"unknown":                "事件类型没有对应的规则。",
	}
	text := base[class]
	if text == "" {
		text = base["unknown"]
	}
	return text
}
func causeText(class, message, contextJSON string) string {
	text := ruleSummary(class) + "事件说明：" + message
	if n, ok := jsonNumber(contextJSON, "responses_502_total"); ok {
		text += "。runtime.responses_502_total=" + n
	}
	if n, ok := jsonNumber(contextJSON, "responses_504_total"); ok {
		text += "。runtime.responses_504_total=" + n
	}
	return text
}

func impactText(class string) string {
	switch class {
	case "service_unavailable", "port_unreachable":
		return "业务端口可能不可用"
	case "http_5xx_spike":
		return "部分请求返回 5xx"
	case "certificate_expiring":
		return "证书到期后 TLS 握手会失败"
	case "overload_sustained", "overload_suspected":
		return "请求延迟或错误率升高，暂缓自动重启并建议限流或扩容"
	case "disk_low":
		return "磁盘写满可能导致日志和状态库写入失败，不自动删除文件"
	case "memory_growth":
		return "长期增长可能引发内存压力或 OOM，需排查缓存或泄漏"
	default:
		return "需要人工查看，本阶段不自动修改配置"
	}
}

func jsonNumber(raw, key string) (string, bool) {
	var doc struct {
		Runtime map[string]json.RawMessage `json:"runtime"`
	}
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return "", false
	}
	v, ok := doc.Runtime[key]
	var count uint64
	if !ok || string(v) == "null" || json.Unmarshal(v, &count) != nil {
		return "", false
	}
	return strconv.FormatUint(count, 10), true
}

// 新版事件自带时间对齐的证据。历史事件继续走原来的保守处理路径。
func (t openTask) triage() (Diagnosis, bool) {
	if (t.kind != "collect_error" && t.kind != "unreachable") || !validEventID(t.incidentID) {
		return Diagnosis{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, t.eventTime)
	var ev incidentEvidence
	if err != nil || json.Unmarshal([]byte(t.observation), &ev) != nil {
		return Diagnosis{}, false
	}
	d := ev.evaluate(at)
	if d == nil || ev.History[len(ev.History)-1].Collection == "ok" {
		return Diagnosis{}, false
	}
	if t.kind == "collect_error" && d.Classification != "planned_stop" {
		d.Classification = "collection_warning"
		d.Reason = "本次采集错误已记录，同一故障只在确认不可达时升级"
		d.Action = "record"
	}
	return Diagnosis{Classification: d.Classification, Subject: "incident " + t.incidentID,
		Cause: d.Reason + "。" + d.BlockedReason, Impact: impactText(d.Classification),
		Evidence: []string{"event.evidence", d.At.Format(time.RFC3339Nano), d.Action}, NeedsHuman: d.Action != "record"}, true
}
