package main

import (
	"bytes"
	"encoding/json"
	"io"
	"time"
)

// 仅允许模型从当前故障类型的只读候选项中选择。返回值只保存本机词表里的文本。
type analysisChoices map[string]map[string]string

var serviceChoices = analysisChoices{
	"possible_causes": {
		"management_path":   "管理接口或采集链路异常，业务可能仍可用",
		"process_exit":      "服务进程可能已退出，仍需托管器证据",
		"resource_pressure": "资源紧张或请求阻塞可能导致响应停滞",
		"probe_config":      "业务探针的目标或响应内容可能与配置不符",
		"monitor_protocol":  "采集响应的状态、格式或版本可能异常",
		"undetermined":      "现有证据不足以定位故障原因",
	},
	"missing_evidence": {
		"manager_result":   "托管器状态及最近退出原因",
		"business_result":  "独立业务请求的结果",
		"resource_history": "资源与请求耗时的同期趋势",
		"probe_contract":   "探针预期与实际返回内容的对照",
		"snapshot_status":  "管理接口响应状态及快照格式",
	},
	"checks": {
		"check_management": "核对管理接口的响应状态、快照版本和采集时间",
		"check_business":   "对照业务访问结果与静态探针响应",
		"check_manager":    "核对托管器状态、退出记录及进程身份",
		"check_resources":  "对照同一时段的内存、活动请求和耗时分位数",
		"check_probe":      "核实探针端口、静态文件与期望正文",
	},
}
var proxyChoices = analysisChoices{
	"possible_causes": {
		"upstream_network":  "上游连接可能异常",
		"upstream_http":     "上游应用可能返回了错误响应",
		"resource_pressure": "高负载下的排队或超时可能增加",
		"undetermined":      "尚不能区分代理侧和上游侧故障",
	},
	"missing_evidence": {
		"request_trace":   "失败请求与上游响应的对应关系",
		"group_health":    "受影响代理组的独立健康记录",
		"latency_history": "故障窗口与基线的请求耗时对照",
	},
	"checks": {
		"check_upstreams": "核对受影响代理组中各节点的网络健康状态",
		"check_responses": "对照代理错误码与上游应用的响应记录",
		"check_latency":   "比较故障前后的流量、处理耗时和错误率",
	},
}
var certChoices = analysisChoices{
	"possible_causes":  {"certificate_expiry": "证书可能即将到期", "certificate_read": "证书文件可能不可读或格式异常"},
	"missing_evidence": {"chain_dates": "当前生效证书链的有效期", "read_access": "监控账户的文件读取情况"},
	"checks":           {"check_dates": "核对当前证书链的有效期和续期记录", "check_access": "核对监控账户的读取权限和证书格式"},
}

func choicesFor(class string) analysisChoices {
	switch class {
	case "http_5xx_spike":
		return proxyChoices
	case "certificate_expiring", "certificate_read_error":
		return certChoices
	case "service_unavailable", "collect_error", "unavailable_unknown", "management_unavailable", "process_missing",
		"hang_suspected", "hang_uncertain", "overload_sustained", "overload_suspected", "memory_growth", "disk_low",
		"probe_invalid", "monitor_fault", "port_unreachable", "stuck_suspected", "observing":
		return serviceChoices
	}
	return nil
}

func knownSignal(value string, allowed ...string) string {
	for _, name := range allowed {
		if value == name {
			return name
		}
	}
	return "unknown"
}

// 事件发生时与诊断复查时的读数分开。只传枚举和计数，绝不复制原始 JSON。
func analysisInput(task openTask, class string) string {
	if choicesFor(class) == nil {
		return "{}"
	}
	facts := map[string]any{"classification": class}
	at, err := time.Parse(time.RFC3339Nano, task.eventTime)
	var e incidentEvidence
	independentClass := class == "overload_sustained" || class == "disk_low" || class == "memory_growth"
	if class != "http_5xx_spike" && class != "certificate_expiring" && class != "certificate_read_error" &&
		err == nil && json.Unmarshal([]byte(task.observation), &e) == nil &&
		(independentClass || (validEventID(task.incidentID) && e.IncidentID == task.incidentID && e.evaluate(at) != nil)) &&
		len(e.History) > 0 {
		facts["intent"] = knownSignal(string(e.Intent), "running", "maintenance", "stopped")
		history := make([]map[string]string, 0, len(e.History))
		for _, sample := range e.History {
			history = append(history, map[string]string{
				"collection": knownSignal(sample.Collection, "ok", "unreachable", "bad_status", "bad_json", "invalid_sample", "unsupported_schema"),
				"process":    knownSignal(sample.Process, "alive", "absent", "stale"),
				"probe":      knownSignal(sample.Probe, "healthy", "invalid", "failed"),
			})
		}
		facts["event_history"] = history
	}
	if class == "http_5xx_spike" {
		var w errorWindow
		if json.Unmarshal([]byte(task.observation), &w) == nil && w.valid() {
			facts["event_window"] = w
		}
		if upstreams := upstreamFacts(task.context); len(upstreams) > 0 {
			counts := map[string]int{"healthy": 0, "unhealthy": 0, "unknown": 0, "http_5xx": 0, "drained": 0}
			for _, u := range upstreams {
				if u.Drained {
					counts["drained"]++
					continue
				}
				counts[interpretHealth(u.Health, u.Healthy)]++
				if u.LastHTTPStatus >= 500 && u.LastHTTPStatus < 600 {
					counts["http_5xx"]++
				}
			}
			facts["recheck_upstreams"] = counts
		}
	}
	body, _ := json.Marshal(facts)
	return string(body)
}

func analysisSystem(class string) string {
	catalog, _ := json.Marshal(choicesFor(class))
	var signals string
	switch class {
	case "http_5xx_spike":
		signals = "event_window是事发窗口总量。recheck_upstreams是复查时全局计数，不代表事发时的具体站点。healthy和unhealthy只反映网络连通性，http_5xx是最近收到应用错误响应的上游数量。"
	case "certificate_expiring", "certificate_read_error":
		signals = "仅有证书告警类别，未提供证书内容。"
	default:
		signals = "event_history按时间从早到晚。intent是服务运行意图，未知时无法排除计划停机。process为absent仅表示找不到PID文件，不证明进程异常退出。"
	}
	return "你是只读运维分析员。依据分类和已提供的脱敏信号，按相关度选可能原因、缺失证据、只读排查建议。" + signals +
		"未知读数不等于故障。只输出JSON对象，严格使用possible_causes、missing_evidence、checks三个键，各值是1到3个不重复的对应英文代码组成的数组。不要输出解释、命令、阈值或审批。可用代码及含义如下。" + string(catalog)
}

// 逐字段解析以拒绝重复键和大小写变体，避免后一个值覆盖前一个值。
func decodeAnalysis(class string, raw []byte) (string, bool) {
	choices := choicesFor(class)
	if len(raw) > 2048 || choices == nil {
		return "", false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", false
	}
	result := map[string][]string{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || choices[key] == nil || result[key] != nil {
			return "", false
		}
		var codes []string
		if dec.Decode(&codes) != nil || len(codes) < 1 || len(codes) > 3 {
			return "", false
		}
		seen := map[string]bool{}
		for _, code := range codes {
			text := choices[key][code]
			if text == "" || seen[code] {
				return "", false
			}
			seen[code] = true
			result[key] = append(result[key], text)
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || len(result) != len(choices) {
		return "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", false
	}
	data, _ := json.Marshal(result)
	return string(data), true
}
