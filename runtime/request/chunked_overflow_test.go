package request

import (
	"errors"
	"testing"
)

func TestReadChunkedSizeOverflow(t *testing.T) {
	// RT-001: 极大 chunk 大小（会导致 uint64->int 溢出）必须先被 ErrChunkedBody 拦截，
	// 不能在 int(n) 截断为负数后绕过 max 限制。
	_, err := ReadChunked([]byte("8000000000000000\r\n"), func() ([]byte, error) {
		return nil, errors.New("unexpected readMore")
	}, 1024)
	if !errors.Is(err, ErrChunkedBody) {
		t.Fatalf("expected ErrChunkedBody for overflowing chunk size, got %v", err)
	}

	// 累计大小超过 max 时应返回 ErrBodyTooLarge（减法比较防加法溢出）。
	_, err = ReadChunked([]byte("4\r\nabcd\r\n4\r\nefgh\r\n0\r\n\r\n"), func() ([]byte, error) {
		return nil, errors.New("unexpected readMore")
	}, 6)
	if !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("expected ErrBodyTooLarge when cumulative chunks exceed max, got %v", err)
	}
}
