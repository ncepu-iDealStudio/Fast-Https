package core

import (
	"fast-https/runtime/listener"
	"sort"
	"strings"
)

func DefaultParseCommandHandler(cfg *listener.ListenCfg, ev *Event) {
	ip := ClientIP(ev)
	// 与转发阶段共用同一套策略，避免 $proxy_add_x_forwarded_for 与
	// 实际发出的 X-Forwarded-For 语义漂移。解析阶段读的是原始请求头，
	// ChangeHead 的改写不会造成重复追加。
	xForWardFor := forwardedForChain(cfg, ev, false)

	ev.RR.CircleCommandVal.Map = map[string]string{
		"request_method":            ev.RR.Req.Method,
		"request_uri":               ev.RR.Req.Path,
		"host":                      ev.RR.Req.GetHost(),
		"proxy_host":                cfg.ProxyAddr,
		"remote_addr":               ip,
		"proxy_add_x_forwarded_for": xForWardFor,
	}
	ev.RR.CircleCommandVal.replacer = buildCommandReplacer(ev.RR.CircleCommandVal.Map)
}

func buildCommandReplacer(vars map[string]string) *strings.Replacer {
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	oldnew := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		oldnew = append(oldnew, "$"+k, vars[k])
	}
	return strings.NewReplacer(oldnew...)
}

func (ev *Event) GetCommandParsedStr(inputString string) string {
	if ev == nil || !strings.Contains(inputString, "$") || len(ev.RR.CircleCommandVal.Map) == 0 {
		return inputString
	}
	// 按变量名长度降序构造 Replacer：单遍扫描输入串，已替换出的变量值
	// （如 $request_uri 或 $host 中夹带的 "$proxy_host"）不会被二次展开，
	// 且结果完全确定，不受 map 随机遍历顺序影响。
	// DefaultParseCommandHandler 初始化时已缓存 replacer，避免同请求多字段重复排序与分配（RT-027）。
	if ev.RR.CircleCommandVal.replacer != nil {
		return ev.RR.CircleCommandVal.replacer.Replace(inputString)
	}
	return buildCommandReplacer(ev.RR.CircleCommandVal.Map).Replace(inputString)
}
