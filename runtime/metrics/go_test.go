package metrics

import "testing"

func TestGoResourceSnapshot(t *testing.T) {
	g := TakeSnapshot().Go
	if g.Goroutines < 1 || g.HeapInUseBytes == 0 {
		t.Fatalf("missing runtime data: %+v", g)
	}
}
