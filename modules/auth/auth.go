// Package auth 校验按 location 配置的 HTTP Basic 认证凭据。
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fast-https/core"
	"fast-https/runtime/listener"
	"fast-https/runtime/response"
	"fast-https/infra/logging"
	"strings"
)

func AuthHandler(cfg *listener.ListenCfg, ev *core.Event) bool {
	if !AuthExists(cfg) {
		return true
	}
	// 配置校验已经拒绝写不全的凭据，这里再兜一层：空口令等于没有口令，
	// "Basic Og=="（即 ":"）不能被当成合法登录。
	if strings.TrimSpace(cfg.Auth.User) == "" || cfg.Auth.Pswd == "" {
		unauthorized(cfg, ev)
		return false
	}
	username, pswd, ok := parseBasicAuth(ev.RR.Req.GetAuthorization())
	if !ok || !credentialsMatch(cfg, username, pswd) {
		unauthorized(cfg, ev)
		return false
	}
	return true
}

// parseBasicAuth 解析 "Basic base64(user:pswd)"。
// 任何格式问题都返回 ok=false：此前对畸形 Authorization 头直接取
// result[1] 或 Split(":")[1] 会越界 panic，单个请求即可打死进程。
func parseBasicAuth(basic string) (string, string, bool) {
	if basic == "" {
		return "", "", false
	}
	fields := strings.Fields(basic)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Basic") {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		logging.PrintWarn(err.Error())
		return "", "", false
	}
	i := strings.Index(string(decoded), ":")
	if i < 0 {
		return "", "", false
	}
	return string(decoded[:i]), string(decoded[i+1:]), true
}

// credentialsMatch 对用户名和密码先哈希定长再按位与常数时间比较，
// 消除长度差异和短路 && 带来的计时侧信道。
func credentialsMatch(cfg *listener.ListenCfg, username, pswd string) bool {
	u1 := sha256.Sum256([]byte(username))
	u2 := sha256.Sum256([]byte(cfg.Auth.User))
	p1 := sha256.Sum256([]byte(pswd))
	p2 := sha256.Sum256([]byte(cfg.Auth.Pswd))
	return (subtle.ConstantTimeCompare(u1[:], u2[:]) & subtle.ConstantTimeCompare(p1[:], p2[:])) == 1
}

func unauthorized(cfg *listener.ListenCfg, ev *core.Event) {
	res := response.ResponseInit()
	res.SetFirstLine(401, "Authorization Required")
	res.SetHeader("WWW-Authenticate", "Basic realm=\""+realmOf(cfg)+"\"")
	res.SetHeader("Content-Length", "0")
	ev.RR.Res = res
	ev.WriteResponseClose(nil)
}

// realmOf 决定 401 响应里的 realm：配置了 auth.realm 就用它，否则用站点名，
// 最后兜底成固定串。RFC 7235 规定 Basic 的 realm 必填，不能为空串。
func realmOf(cfg *listener.ListenCfg) string {
	if realm := strings.TrimSpace(cfg.Auth.Realm); realm != "" {
		return realm
	}
	if serverName := strings.TrimSpace(cfg.ServerName); serverName != "" {
		return serverName
	}
	return "Fast-Https"
}

func AuthExists(cfg *listener.ListenCfg) bool {
	return cfg.Auth.AuthType != ""
}
