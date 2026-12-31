package model

import (
	"strings"
	"sync"
	"testing"
)

func sampleConfig(wafMode string) *Fast_Https {
	return &Fast_Https{
		LogRoot:     "/var/log/fast-https",
		DefaultType: "application/octet-stream",
		BlackList:   []string{"192.0.2.20", "192.0.2.10"},
		Waf: &WAFConfig{
			Mode:           wafMode,
			BlockThreshold: 50,
			LogThreshold:   25,
			Detectors:      []string{"xss", "sqli", "cmdi"},
		},
		Acme: &AcmeConfig{
			Enabled: true,
			Email:   "admin-secret@example.test",
			CAs: []ACMECA{
				{
					Name:       "zerossl",
					Directory:  "https://acme.zerossl.com/v2/DV90",
					EABKid:     "TOP_SECRET_EAB_KID_12345",
					EABHmacKey: "TOP_SECRET_HMAC_KEY_98765",
				},
			},
		},
		Servers: []Server{
			{
				Listen:            "443 ssl h2",
				ServerName:        "app.example.test",
				SSLCertificate:    "/etc/fast-https/certs/private-app.crt",
				SSLCertificateKey: "/etc/fast-https/certs/private-app.key",
				Path: []Path{
					{
						PathName: "^/api/",
						PathType: PROXY_HTTP,
						ProxyData: "http://127.0.0.1:8080",
						ProxySetHeader: []Header{
							{HeaderKey: "X-Custom-Env", HeaderValue: "prod"},
							{HeaderKey: "Authorization", HeaderValue: "Bearer SUPER_SECRET_TOKEN"},
							{HeaderKey: "X-API-Key", HeaderValue: "KEY_SECRET_XYZ"},
						},
						AppFireWall:  []string{"cmdi", "sqli"},
						AllowMethods: []string{"post", "get"},
						Auth: PathAuth{
							AuthType: "basic",
							User:     "ops-admin",
							Pswd:     "SUPER_SECRET_PASSWORD_999",
							Realm:    "Restricted",
						},
					},
				},
			},
		},
	}
}

func TestEffectiveConfigSHA256StabilityAndSensitivity(t *testing.T) {
	cfgA := sampleConfig("monitor")
	digestA1 := EffectiveConfigSHA256(cfgA)
	digestA2 := EffectiveConfigSHA256(cfgA)
	if len(digestA1) != 64 || digestA1 != digestA2 {
		t.Fatalf("摘要应为稳定 64 位十六进制串，得到 %q / %q", digestA1, digestA2)
	}

	// 集合字段顺序不同但语义等价时，摘要应保持一致
	cfgReordered := sampleConfig("monitor")
	cfgReordered.BlackList = []string{"192.0.2.10", "192.0.2.20"}
	cfgReordered.Waf.Detectors = []string{"cmdi", "sqli", "xss"}
	cfgReordered.Servers[0].Path[0].AppFireWall = []string{"sqli", "cmdi"}
	cfgReordered.Servers[0].Path[0].AllowMethods = []string{"GET", "POST"}
	if got := EffectiveConfigSHA256(cfgReordered); got != digestA1 {
		t.Fatalf("语义等价配置摘要应一致：got=%s want=%s", got, digestA1)
	}

	// 有效安全策略变更必须导致摘要变化
	cfgB := sampleConfig("enforce")
	digestB := EffectiveConfigSHA256(cfgB)
	if digestB == digestA1 {
		t.Fatalf("WAF 模式从 monitor 改为 enforce 后摘要必须变化：%s", digestB)
	}

	// 恢复原有效配置后摘要精确还原
	cfgRestored := sampleConfig("monitor")
	if got := EffectiveConfigSHA256(cfgRestored); got != digestA1 {
		t.Fatalf("恢复原有效配置后摘要未还原：got=%s want=%s", got, digestA1)
	}
}

func TestCanonicalRedactedConfigExcludesSecrets(t *testing.T) {
	cfg := sampleConfig("enforce")
	rawBytes, err := CanonicalRedactedConfig(cfg)
	if err != nil {
		t.Fatalf("CanonicalRedactedConfig 失败: %v", err)
	}
	raw := string(rawBytes)

	forbidden := []string{
		"SUPER_SECRET_PASSWORD_999",
		"ops-admin",
		"TOP_SECRET_EAB_KID_12345",
		"TOP_SECRET_HMAC_KEY_98765",
		"admin-secret@example.test",
		"SUPER_SECRET_TOKEN",
		"KEY_SECRET_XYZ",
		"private-app.key",
		"private-app.crt",
	}
	for _, secret := range forbidden {
		if strings.Contains(raw, secret) {
			t.Fatalf("脱敏配置规范化输出中泄露了敏感内容 %q", secret)
		}
	}
	if !strings.Contains(raw, "[REDACTED]") {
		t.Fatalf("敏感代理请求头应以 [REDACTED] 脱敏占位")
	}

	// 仅修改被排除的敏感口令不影响脱敏配置摘要（明确文档化的脱敏边界）
	cfg2 := sampleConfig("enforce")
	cfg2.Servers[0].Path[0].Auth.Pswd = "DIFFERENT_SECRET_PASSWORD"
	if EffectiveConfigSHA256(cfg) != EffectiveConfigSHA256(cfg2) {
		t.Fatalf("敏感密码字段已排除出摘要，变更密码不应改变脱敏摘要")
	}
}

func TestEffectiveConfigSHA256ConcurrentReads(t *testing.T) {
	cfg := sampleConfig("enforce")
	want := EffectiveConfigSHA256(cfg)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if got := EffectiveConfigSHA256(cfg); got != want {
					t.Errorf("并发计算摘要不一致：got=%s want=%s", got, want)
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkEffectiveConfigSHA256(b *testing.B) {
	cfg := sampleConfig("enforce")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = EffectiveConfigSHA256(cfg)
	}
}
