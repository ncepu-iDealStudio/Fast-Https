package listener

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fast-https/runtime/metrics"
)

func TestBusinessByteCounters(t *testing.T) {
	l, err := tryListenTcp("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	client, err := net.DialTimeout("tcp", l.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	start := metrics.TakeSnapshot().Traffic
	if _, err := client.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(c, io.LimitReader(strings.NewReader("test"), 4)); err != nil {
		t.Fatal(err)
	}
	end := metrics.TakeSnapshot().Traffic
	if end.InBytes-start.InBytes != 3 || end.OutBytes-start.OutBytes != 6 {
		t.Fatalf("before=%+v after=%+v", start, end)
	}
}

func TestStreamingBytesBeforeEOF(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	reader, writer := io.Pipe()
	defer writer.Close()
	defer reader.Close()
	c := &trafficConn{server}
	start := metrics.TakeSnapshot().Traffic.OutBytes
	done := make(chan error, 1)
	go func() { _, err := io.Copy(c, reader); done <- err }()
	go func() { _, _ = writer.Write([]byte("abc")) }()
	client.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.ReadFull(client, make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(300 * time.Millisecond)
	for metrics.TakeSnapshot().Traffic.OutBytes-start < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if metrics.TakeSnapshot().Traffic.OutBytes-start != 3 {
		t.Error("stream invisible until EOF")
	}
	writer.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTrafficFileRange(t *testing.T) {
	const size = 600000
	path := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(path, make([]byte, size+100), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	server.SetWriteDeadline(time.Now().Add(3 * time.Second))
	r := &io.LimitedReader{R: f, N: size}
	c := &trafficConn{server}
	start := metrics.TakeSnapshot().Traffic.OutBytes
	done := make(chan error, 1)
	go func() { _, err := io.CopyN(io.Discard, client, size); done <- err }()
	n, err := io.Copy(c, r)
	if err != nil || n != size || r.N != 0 {
		t.Fatalf("n=%d remaining=%d err=%v", n, r.N, err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if sent := metrics.TakeSnapshot().Traffic.OutBytes - start; sent != size {
		t.Fatalf("counted %d", sent)
	}
	if pos, err := f.Seek(0, io.SeekCurrent); err != nil || pos != size {
		t.Fatalf("file position=%d err=%v", pos, err)
	}
}

func TestTrafficPartialWrite(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	c := &trafficConn{server}
	start := metrics.TakeSnapshot().Traffic.OutBytes
	go func() { client.Read(make([]byte, 2)); client.Close() }()
	n, err := c.Write([]byte("1234"))
	if err == nil || n != 2 || metrics.TakeSnapshot().Traffic.OutBytes-start != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
