package validate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateLocationProxyOptions(t *testing.T) {
	writeMain := func(t *testing.T, locJSON string) string {
		t.Helper()
		dir := t.TempDir()
		rootDir := filepath.Join(dir, "www")
		if err := os.MkdirAll(rootDir, 0o755); err != nil {
			t.Fatal(err)
		}
		locJSON = strings.ReplaceAll(locJSON, "__ROOT__", strings.ReplaceAll(rootDir, `\`, `\\`))
		cfgPath := filepath.Join(dir, "fast-https.json")
		raw := `{
  "http": {
    "server": [
      {
        "listen": 18080,
        "server_name": "proxy.test",
        "location": [` + locJSON + `]
      }
    ]
  }
}`
		if err := os.WriteFile(cfgPath, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}

	t.Run("accepts valid proxy timeouts and buffering false", func(t *testing.T) {
		p := writeMain(t, `{
  "url": "/events",
  "type": "proxy",
  "proxy_pass": "http://127.0.0.1:9000",
  "proxy_connect_timeout": 5,
  "proxy_send_timeout": 30,
  "proxy_read_timeout": 120,
  "proxy_buffering": false
}`)
		if err := ValidateConfigFile(p); err != nil {
			t.Fatalf("ValidateConfigFile failed: %v", err)
		}
	})

	cases := []struct {
		name string
		loc  string
		want string
	}{
		{
			name: "negative connect timeout",
			loc:  `{"url":"/","type":"proxy","proxy_pass":"http://127.0.0.1:9000","proxy_connect_timeout":-1}`,
			want: "proxy_connect_timeout must be >= 0",
		},
		{
			name: "negative read timeout",
			loc:  `{"url":"/","type":"proxy","proxy_pass":"http://127.0.0.1:9000","proxy_read_timeout":-5}`,
			want: "proxy_read_timeout must be >= 0",
		},
		{
			name: "negative send timeout",
			loc:  `{"url":"/","type":"proxy","proxy_pass":"http://127.0.0.1:9000","proxy_send_timeout":-2}`,
			want: "proxy_send_timeout must be >= 0",
		},
		{
			name: "read timeout on local location",
			loc:  `{"url":"/","type":"local","root":"__ROOT__","proxy_read_timeout":60}`,
			want: `proxy_read_timeout is only valid for type "proxy"`,
		},
		{
			name: "proxy buffering on local location",
			loc:  `{"url":"/","type":"local","root":"__ROOT__","proxy_buffering":false}`,
			want: `proxy_buffering is only valid for type "proxy"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeMain(t, tc.loc)
			err := ValidateConfigFile(p)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}
