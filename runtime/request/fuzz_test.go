package request

import (
	"errors"
	"strings"
	"testing"
)

func FuzzParseHeader(f *testing.F) {
	seeds := [][]byte{
		[]byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"),
		[]byte("\r\n\r\nPOST /upload HTTP/1.1\r\nHost: a\r\nContent-Length: 4\r\n\r\nbody"),
		[]byte("POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\nContent-Length: 0\r\n\r\n"),
		[]byte("GET http://example.com/a/../b?q=1 HTTP/1.1\r\nHost: example.com\r\n\r\n"),
		[]byte("OPTIONS * HTTP/1.1\r\nHost: example.com\r\n\r\n"),
		[]byte("GET / HTTP/1.1\r\nBad Header : val\r\n\r\n"),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			return
		}
		req := RequestInit(false)
		_ = req.ParseHeader(data)
	})
}

func FuzzReadChunked(f *testing.F) {
	seeds := [][]byte{
		[]byte("4\r\nWiki\r\n5\r\npedia\r\n0\r\n\r\n"),
		[]byte("0\r\nX-Trailer: ok\r\n\r\n"),
		[]byte("8000000000000000\r\n"),
		[]byte("ffffffffffffffff\r\n"),
		[]byte("3;ext=1\r\nabc\r\n0\r\n\r\n"),
		[]byte("nothex\r\n"),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			return
		}
		const maxLen = 4096
		out, err := ReadChunked(data, func() ([]byte, error) {
			return nil, errors.New("eof")
		}, maxLen)
		if err == nil && len(out) > maxLen {
			t.Fatalf("decoded length %d exceeded max %d", len(out), maxLen)
		}
	})
}

func FuzzNormalizePath(f *testing.F) {
	seeds := []string{
		"/",
		"/a/b/../c?k=v",
		"/%2e%2e/etc/passwd",
		"/%252fadmin",
		"/a\\b",
		"http://example.com/public/../admin?x=1",
		"*",
		"",
		strings.Repeat("/a", 5000),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, target string) {
		if len(target) > 16*1024 {
			return
		}
		got, ok := NormalizePath(target)
		if !ok {
			return
		}
		pathOnly, _, _ := strings.Cut(got, "?")
		if strings.Contains(pathOnly, "\\") {
			t.Fatalf("normalized path %q still contains backslash", got)
		}
		if pathOnly != "*" && !strings.HasPrefix(pathOnly, "/") {
			t.Fatalf("normalized path %q neither * nor starts with /", got)
		}
	})
}
