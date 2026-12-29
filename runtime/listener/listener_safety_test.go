package listener

import (
	"slices"
	"testing"
)

func TestFindOldPortsDeduplicatesWithoutFatal(t *testing.T) {
	prev := SnapshotListeners()
	t.Cleanup(func() {
		setListeners(prev)
	})

	// RT-061: 重复端口应记录错误并去重，不应调用 Fatal 终止进程。
	setListeners([]*Listener{
		{Port: "8080"},
		{Port: "8443"},
		{Port: "8080"},
	})

	ports := FindOldPorts()
	want := []string{"8080", "8443"}
	if !slices.Equal(ports, want) {
		t.Fatalf("FindOldPorts() = %v, want %v", ports, want)
	}
}

func TestReplaceCtxCancelsPreviousContext(t *testing.T) {
	// RT-062: 重复调用 replaceCtx 时必须先取消旧上下文，防止上下文泄漏。
	l := &Listener{Port: "8080"}
	l.replaceCtx()
	firstCtx := l.Ctx
	if firstCtx == nil || l.Cancel == nil {
		t.Fatal("first replaceCtx did not initialize Ctx/Cancel")
	}

	l.replaceCtx()
	select {
	case <-firstCtx.Done():
	default:
		t.Fatal("expected previous context to be canceled when replaceCtx is called again")
	}

	if l.Ctx == firstCtx {
		t.Fatal("expected replaceCtx to install a new context")
	}
	l.Cancel()
	select {
	case <-l.Ctx.Done():
	default:
		t.Fatal("expected current context to be canceled by Cancel()")
	}
}
