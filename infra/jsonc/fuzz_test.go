package jsonc

import "testing"

func FuzzStripComments(f *testing.F) {
	seeds := [][]byte{
		[]byte(`{"a": 1, /* comment */ "b": "http://example.com",}`),
		[]byte("// line comment\n{\"k\": \"v\\\"/*not comment*/\"}\n"),
		[]byte(`{"arr": [1, 2, 3,],}`),
		[]byte(`/* unterminated`),
		[]byte(`"`),
		[]byte(``),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 64*1024 {
			return
		}
		out := StripComments(src)
		if len(out) != len(src) {
			t.Fatalf("StripComments changed buffer length: got %d, want %d", len(out), len(src))
		}
		var v any
		_ = Unmarshal(src, &v)
	})
}
