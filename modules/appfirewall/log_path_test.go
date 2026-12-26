package appfirewall

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestWAFLogPathUTF8Budget(t *testing.T) {
	const limit = 256 // includes the truncation marker
	for _, tt := range []struct{ name, raw, want string }{
		{"query only", "?note=private", "/"},
		{"CJK with query", "/文档/会议?note=private", "/文档/会议"},
		{"exact byte cap", "/" + strings.Repeat("文", 85), "/" + strings.Repeat("文", 85)},
		{"truncated mid-rune", "/" + strings.Repeat("a", 251) + "中文文件", "/" + strings.Repeat("a", 251) + "..."},
		{"per-field byte limit", "/" + strings.Repeat("a", 300), "/" + strings.Repeat("a", limit-4) + "..."},
		{"single-line fields", "/甲\u0085\u2028\u2029\t乙?token=private", "/甲    乙"},
		{"malformed UTF-8", "/文\xff件", "/文 件"},
		{"literal replacement character", "/\ufffd", "/\ufffd"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeLogPath(tt.raw); got != tt.want {
				t.Fatalf("got %q; want %q", got, tt.want)
			}
		})
	}
}

func FuzzWAFLogPathInvariants(f *testing.F) {
	for _, s := range []string{"", "/文档/会议?note=sample", "/" + strings.Repeat("文", 86)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, seed string) {
		raw, _, _ := strings.Cut(seed, "?")
		got := sanitizeLogPath(raw + "?audit=synthetic")
		if got == "" || len(got) > maxLogPathLen || !utf8.ValidString(got) || strings.ContainsRune(got, '?') {
			t.Fatalf("invalid path field %q (%d bytes)", got, len(got))
		}
		for _, r := range got {
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				t.Fatalf("line-breaking/control rune U+%04X was retained", r)
			}
		}
	})
}
