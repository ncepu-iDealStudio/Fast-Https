package events

import (
	"fast-https/config"
	"fast-https/core"
	"fast-https/runtime/filters"
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"fast-https/runtime/response"
	"strings"
	"testing"
)

func makeTestFilter(routes map[string]*listener.ListenCfg) *filters.Filter {
	return &filters.Filter{
		Fif: filters.FilterInterface{
			ConnFilter:      func(*core.Event) bool { return true },
			ListenFilter:    func(*core.Event) bool { return false },
			HttpParseFilter: func(*core.RRcircle) bool { return true },
			RequestFilter: func(ev *core.Event) (*listener.ListenCfg, bool) {
				pathOnly, _, _ := strings.Cut(ev.RR.Req.Path, "?")
				cfg, ok := routes[pathOnly]
				return cfg, ok
			},
		},
	}
}

func TestInternalRewriteReroutesPreservesQueryAndRerunsAuth(t *testing.T) {
	const testHandlerType = 99
	var finalPath string
	core.RegisterHandler(testHandlerType,
		func(*listener.ListenCfg, *core.Event) bool { return true },
		func(cfg *listener.ListenCfg, ev *core.Event) {
			finalPath = ev.RR.Req.Path
			ev.RR.Res.SetFirstLine(200, "OK")
			ev.RR.Res.SetBody([]byte("reached-target"))
			_ = ev.WriteResponse(nil)
		},
		func(*listener.ListenCfg, *core.Event) {},
	)

	var authCheckedPaths []string
	core.SetServices(core.Services{
		RejectAuth: func(cfg *listener.ListenCfg, ev *core.Event) bool {
			authCheckedPaths = append(authCheckedPaths, cfg.Path)
			if cfg.Path == "/admin/secret" {
				ev.RR.Res.SetFirstLine(401, "Unauthorized")
				ev.WriteResponseClose(nil)
				return true
			}
			return false
		},
	})
	t.Cleanup(func() { core.SetServices(core.Services{}) })

	fif := makeTestFilter(map[string]*listener.ListenCfg{
		"/public/go": {
			Path:        "/public/go",
			Type:        config.REWRITE,
			ReWrite:     "/target/page",
			ReWriteMode: "internal",
		},
		"/target/page": {
			Path: "/target/page",
			Type: testHandlerType,
		},
		"/public/to-admin": {
			Path:        "/public/to-admin",
			Type:        config.REWRITE,
			ReWrite:     "/admin/secret",
			ReWriteMode: "internal",
		},
		"/admin/secret": {
			Path: "/admin/secret",
			Type: testHandlerType,
		},
	})

	// 1. 正常内部改写：/public/go?k=1 -> /target/page?k=1，直接由目标 handler 返回 200（无 3xx）
	req1 := request.RequestInit(false)
	req1.Method = "GET"
	req1.Path = "/public/go?k=1"
	ev1 := core.NewEvent(nil, nil)
	ev1.RR.Req = req1
	ev1.RR.Res = response.ResponseInit()
	ev1.EventWrite = func(_ *core.Event, _ []byte) error { return nil }

	EventHandler(ev1, fif)
	if !strings.Contains(ev1.RR.Res.FirstLine, "200") || finalPath != "/target/page?k=1" {
		t.Fatalf("internal rewrite failed: status=%q finalPath=%q", ev1.RR.Res.FirstLine, finalPath)
	}

	// 2. 安全复检：/public/to-admin 内部改写到 /admin/secret 时必须触发 /admin/secret 的 Auth 校验并回 401
	authCheckedPaths = nil
	finalPath = ""
	req2 := request.RequestInit(false)
	req2.Method = "GET"
	req2.Path = "/public/to-admin"
	ev2 := core.NewEvent(nil, nil)
	ev2.RR.Req = req2
	ev2.RR.Res = response.ResponseInit()
	ev2.EventWrite = func(_ *core.Event, _ []byte) error { return nil }

	EventHandler(ev2, fif)
	if !strings.Contains(ev2.RR.Res.FirstLine, "401") {
		t.Fatalf("expected 401 after rewriting into protected /admin/secret, got %q", ev2.RR.Res.FirstLine)
	}
	if finalPath != "" {
		t.Fatalf("protected handler should not have executed, finalPath=%q", finalPath)
	}
	if len(authCheckedPaths) != 2 || authCheckedPaths[1] != "/admin/secret" {
		t.Fatalf("expected Auth checked on both /public/to-admin and /admin/secret, got %v", authCheckedPaths)
	}
}

func TestInternalRewriteLoopProtectionReturns500(t *testing.T) {
	fif := makeTestFilter(map[string]*listener.ListenCfg{
		"/a": {Path: "/a", Type: config.REWRITE, ReWrite: "/b", ReWriteMode: "internal"},
		"/b": {Path: "/b", Type: config.REWRITE, ReWrite: "/a", ReWriteMode: "internal"},
	})

	req := request.RequestInit(false)
	req.Method = "GET"
	req.Path = "/a"
	ev := core.NewEvent(nil, nil)
	ev.RR.Req = req
	ev.RR.Res = response.ResponseInit()
	ev.EventWrite = func(_ *core.Event, _ []byte) error { return nil }

	EventHandler(ev, fif)
	if !strings.Contains(ev.RR.Res.FirstLine, "500") {
		t.Fatalf("expected 500 on internal rewrite loop, got %q", ev.RR.Res.FirstLine)
	}
}
