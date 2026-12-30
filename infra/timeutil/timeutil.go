// Package timeutil 解析 nginx 风格的时长字符串。
//
// 该包只依赖标准库，属于基础设施层，不允许引入配置或业务包。
package timeutil

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var durationPattern = regexp.MustCompile(`^(?:([0-9]+)d)?(?:([0-9]+)h)?(?:([0-9]+)m)?(?:([0-9]+)s)?$`)

// ParseDuration 将 "1d20h30m10s" 形式的时长字符串解析为秒数，格式非法或溢出时返回明确错误（RT-100）。
func ParseDuration(timeStr string) (int, error) {
	trimmed := strings.TrimSpace(timeStr)
	if trimmed == "" {
		return 0, errors.New("empty duration string")
	}
	unitSeconds := [...]int64{86400, 3600, 60, 1}
	matches := durationPattern.FindStringSubmatch(trimmed)
	if len(matches) == 0 {
		return 0, fmt.Errorf("invalid duration %q (expected e.g. 1d2h30m10s)", timeStr)
	}
	var total int64
	matchedAny := false
	for i := 1; i < len(matches); i++ {
		if matches[i] == "" {
			continue
		}
		matchedAny = true
		val, err := strconv.ParseInt(matches[i], 10, 64)
		if err != nil || val < 0 {
			return 0, fmt.Errorf("invalid duration component %q in %q", matches[i], timeStr)
		}
		unit := unitSeconds[i-1]
		if val > math.MaxInt64/unit || total > math.MaxInt64-val*unit {
			return 0, fmt.Errorf("duration overflow: %q", timeStr)
		}
		total += val * unit
	}
	if !matchedAny || total > math.MaxInt {
		return 0, fmt.Errorf("invalid duration %q", timeStr)
	}
	return int(total), nil
}

// ParseTime 将 "1d20h30m10s" 形式的时长字符串转换为秒数；非法格式返回 0。
func ParseTime(timeStr string) int {
	sec, err := ParseDuration(timeStr)
	if err != nil {
		return 0
	}
	return sec
}
