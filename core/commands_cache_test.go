package core

import (
	"fast-https/runtime/listener"
	"fast-https/runtime/request"
	"testing"
)

func TestGetCommandParsedStrCachesReplacerAndGuardsNil(t *testing.T) {
	// RT-028: nil Event 不应 panic
	var nilEv *Event
	if got := nilEv.GetCommandParsedStr("$host/a"); got != "$host/a" {
		t.Fatalf("nil Event GetCommandParsedStr = %q, want unchanged", got)
	}

	// RT-027: DefaultParseCommandHandler 应预建并缓存 replacer
	req := request.RequestInit(false)
	req.Method = "GET"
	req.Path = "/hello"
	req.Headers["Host"] = "example.test"
	ev := NewEvent(nil, nil)
	ev.RR.Req = req
	DefaultParseCommandHandler(&listener.ListenCfg{ProxyAddr: "127.0.0.1:8080"}, ev)

	if ev.RR.CircleCommandVal.replacer == nil {
		t.Fatal("expected DefaultParseCommandHandler to cache strings.Replacer")
	}
	if got := ev.GetCommandParsedStr("$host$request_uri"); got != "example.test/hello" {
		t.Fatalf("got %q, want example.test/hello", got)
	}
}
