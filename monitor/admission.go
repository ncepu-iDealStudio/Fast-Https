package main

import "encoding/json"

type Admission struct {
	Rate     int   `json:"rate"`
	Burst    int   `json:"burst"`
	Rejected int64 `json:"rejected_total"`
}

// 可选字段缺失或格式错误时省略整段，不能使原本健康的服务进入失联判断。
func parseAdmission(raw json.RawMessage) *Admission {
	var fields struct {
		Rate     *int   `json:"rate"`
		Burst    *int   `json:"burst"`
		Rejected *int64 `json:"rejected_total"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil ||
		fields.Rate == nil || *fields.Rate < 0 || fields.Burst == nil || *fields.Burst < 0 || fields.Rejected == nil || *fields.Rejected < 0 {
		return nil
	}
	return &Admission{*fields.Rate, *fields.Burst, *fields.Rejected}
}

// deriveRates 已核对进程身份。重载、运行时参数变化和计数回退后重新建立基线。
func admissionDelta(a, b Snapshot) *int64 {
	x, y := a.Admission, b.Admission
	if x == nil || y == nil || a.Server.Generation == nil || b.Server.Generation == nil ||
		*a.Server.Generation != *b.Server.Generation || x.Rate != y.Rate || x.Burst != y.Burst || y.Rejected < x.Rejected {
		return nil
	}
	return ptr(y.Rejected - x.Rejected)
}
