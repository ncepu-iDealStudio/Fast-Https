package websocket

import (
	"bytes"
	"errors"
	"fast-https/core"
	"io"
	"testing"
)

type shortWriter struct {
	buf       bytes.Buffer
	maxChunk  int
	zeroWrite bool
}

func (w *shortWriter) Write(p []byte) (int, error) {
	if w.zeroWrite {
		return 0, nil
	}
	if len(p) > w.maxChunk {
		p = p[:w.maxChunk]
	}
	return w.buf.Write(p)
}

func TestWriteFullHandlesShortWrites(t *testing.T) {
	// PRX-020: 底层连接每次只写入部分字节时，writeFull 必须循环写完而不丢帧。
	sw := &shortWriter{maxChunk: 3}
	payload := []byte("websocket-frame-payload-0123456789")
	if err := core.WriteFull(sw, payload); err != nil {
		t.Fatalf("WriteFull failed: %v", err)
	}
	if !bytes.Equal(sw.buf.Bytes(), payload) {
		t.Fatalf("got %q, want %q", sw.buf.Bytes(), payload)
	}
}

func TestWriteFullErrorsOnZeroProgress(t *testing.T) {
	sw := &shortWriter{zeroWrite: true}
	err := core.WriteFull(sw, []byte("abc"))
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("expected io.ErrShortWrite, got %v", err)
	}
}
