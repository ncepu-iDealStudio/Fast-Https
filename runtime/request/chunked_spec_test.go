package request

import (
	"errors"
	"strings"
	"testing"
)

func TestQValueStrictRFC9110RangeAndPrecision(t *testing.T) {
	// 合法 q 值
	if q, ok := QValue("gzip;q=0.75, br;q=1.000", "gzip"); !ok || q != 0.75 {
		t.Fatalf("got (%v, %v), want (0.75, true)", q, ok)
	}
	if q, ok := QValue("gzip;q=0", "gzip"); !ok || q != 0 {
		t.Fatalf("got (%v, %v), want (0, true)", q, ok)
	}

	// 非法 q 值（超范围、负数、超过 3 位小数）必须被忽略（RT-005）
	for _, hdr := range []string{"gzip;q=5", "gzip;q=-1", "gzip;q=1.5", "gzip;q=0.1234", "gzip;q=NaN"} {
		if q, ok := QValue(hdr, "gzip"); ok {
			t.Fatalf("QValue(%q) unexpectedly accepted: q=%v", hdr, q)
		}
		if HasToken(hdr, "gzip") {
			t.Fatalf("HasToken(%q) must be false", hdr)
		}
	}
}

func TestReadChunkedTrailerValidationAndSizeBound(t *testing.T) {
	eof := func() ([]byte, error) { return nil, errors.New("eof") }

	// 1. 合法 trailer 应放行
	out, err := ReadChunked([]byte("4\r\nwiki\r\n0\r\nX-Checksum: abc123\r\n\r\n"), eof, 1024)
	if err != nil || string(out) != "wiki" {
		t.Fatalf("valid trailer failed: out=%q err=%v", string(out), err)
	}

	// 2. RT-002：禁止字段（Content-Length / Transfer-Encoding / Host）及非法字段名必须被拒绝
	badTrailers := []string{
		"0\r\nContent-Length: 5\r\n\r\n",
		"0\r\nTransfer-Encoding: chunked\r\n\r\n",
		"0\r\nHost: evil.test\r\n\r\n",
		"0\r\nBad Name: val\r\n\r\n",
		"0\r\nX-Ctrl: \x00bad\r\n\r\n",
	}
	for _, raw := range badTrailers {
		if _, err := ReadChunked([]byte(raw), eof, 1024); !errors.Is(err, ErrChunkedBody) {
			t.Fatalf("expected ErrChunkedBody for %q, got %v", raw, err)
		}
	}

	// 3. RT-003：单次大读取追加超过 maxChunkTrailerSize 必须立即拒绝
	hugeChunk := []byte("X-Big: " + strings.Repeat("a", maxChunkTrailerSize+100))
	calls := 0
	_, err = ReadChunked([]byte("0\r\n"), func() ([]byte, error) {
		calls++
		if calls == 1 {
			return hugeChunk, nil
		}
		return []byte("\r\n\r\n"), nil
	}, 1024)
	if !errors.Is(err, ErrChunkedBody) {
		t.Fatalf("expected ErrChunkedBody for oversized trailer read, got %v", err)
	}
}
