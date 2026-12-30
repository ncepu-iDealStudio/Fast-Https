// Package auth 校验按 location 配置的 HTTP Basic 认证凭据。
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fast-https/core"
	"fast-https/infra/logging"
	"fast-https/runtime/listener"
	"fast-https/runtime/response"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// maxBasicAuthHeaderBytes 限制单条 Authorization 请求头允许解析的最大字节数，
// 防止未认证请求利用超大头部触发无界切分、base64 解码内存分配与哈希放大。
const maxBasicAuthHeaderBytes = 4096

// minBasicAuthTokenBytes 是最短合法 Basic base64 凭据（":" -> "Og=="）的长度。
const minBasicAuthTokenBytes = 4

func AuthHandler(cfg *listener.ListenCfg, ev *core.Event) bool {
	if !AuthExists(cfg) {
		return true
	}
	if ev == nil || ev.RR.Req == nil {
		if ev != nil {
			unauthorized(cfg, ev)
		}
		return false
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
// 任何长度超限、截断或格式问题都直接返回 ok=false，防止越界 panic 或内存放大。
func parseBasicAuth(basic string) (string, string, bool) {
	if basic == "" || len(basic) > maxBasicAuthHeaderBytes {
		return "", "", false
	}
	fields := strings.Fields(basic)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Basic") {
		return "", "", false
	}
	token := fields[1]
	if len(token) < minBasicAuthTokenBytes || len(token)%4 != 0 {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(token)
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

// HashPassword 使用 bcrypt 生成可安全落盘的 Basic Auth 口令哈希（SAFE-014）。
func HashPassword(plain string) (string, error) {
	hashed, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hashed), nil
}

func isBcryptHash(stored string) bool {
	return strings.HasPrefix(stored, "$2a$") || strings.HasPrefix(stored, "$2b$") || strings.HasPrefix(stored, "$2y$")
}

// credentialsMatch 对用户名和密码执行常数时间校验，消除长度差异和短路 && 带来的计时侧信道。
// 密码支持 bcrypt 哈希（$2a$/$2b$/$2y$）与兼容旧配置的明文口令。
func credentialsMatch(cfg *listener.ListenCfg, username, pswd string) bool {
	u1 := sha256.Sum256([]byte(username))
	u2 := sha256.Sum256([]byte(cfg.Auth.User))
	userOK := subtle.ConstantTimeCompare(u1[:], u2[:])

	if isBcryptHash(cfg.Auth.Pswd) {
		// 无论用户名是否匹配都执行 bcrypt 校验，防止通过响应耗时枚举合法用户名。
		passOK := 0
		if bcrypt.CompareHashAndPassword([]byte(cfg.Auth.Pswd), []byte(pswd)) == nil {
			passOK = 1
		}
		return (userOK & passOK) == 1
	}

	p1 := sha256.Sum256([]byte(pswd))
	p2 := sha256.Sum256([]byte(cfg.Auth.Pswd))
	return (userOK & subtle.ConstantTimeCompare(p1[:], p2[:])) == 1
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
