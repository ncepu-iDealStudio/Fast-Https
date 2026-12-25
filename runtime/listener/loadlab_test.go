//go:build loadlab

package listener

import (
	"net"
	"testing"
)

func TestLoadLabOnlyBindsLoopback(t *testing.T) {
	l := Listener{Port: "0"}
	l.openListener()
	defer l.Lfd.Close()
	if addr := l.Lfd.Addr().(*net.TCPAddr); !addr.IP.IsLoopback() {
		t.Fatalf("experiment exposed on %s", addr)
	}
}
