package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAnalysisGenerationLimit(t *testing.T) {
	for _, tc := range []struct {
		name, purpose string
		concise       bool
	}{{"qwen4-small", "analysis", true}, {"other", "analysis", false}, {"qwen4-small", "explain", false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Max      int             `json:"max_tokens"`
				Template map[string]bool `json:"chat_template_kwargs"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if (tc.purpose == "analysis") != (body.Max == 256) {
				t.Error("unexpected token budget", body.Max)
			}
			if enabled, ok := body.Template["enable_thinking"]; ok != tc.concise || enabled {
				t.Error("unexpected template", body.Template)
			}
		}))
		_, _ = (Chat{BaseURL: srv.URL, Model: tc.name}).Generate(t.Context(), Request{Purpose: tc.purpose})
		srv.Close()
	}
}

func TestChatRejectsMissingChoice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	_, err := (Chat{BaseURL: srv.URL, Model: "m"}).Generate(context.Background(), Request{System: "s", User: "u"})
	if err == nil {
		t.Fatal("bad status was accepted")
	}
}

func TestRouterFallsBack(t *testing.T) {
	r := Router{
		Local:    stubProvider{err: ErrUnavailable},
		External: stubProvider{content: []byte(`{"explanation":"ok"}`)},
	}
	resp, err := r.Generate(context.Background(), Request{})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Content) != `{"explanation":"ok"}` {
		t.Fatalf("content = %s", resp.Content)
	}
}

type stubProvider struct {
	content []byte
	err     error
}

func (s stubProvider) Generate(ctx context.Context, req Request) (*Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &Response{Content: s.content}, nil
}

func TestExternalNeverInheritsLocalCredential(t *testing.T) {
	router := FromEnv("http://local.test", "local", "https://external.test", "backup", "internal-only").(Router)
	if router.External.(Chat).APIKey != "" {
		t.Error("local key reused at external provider")
	}
}

func TestInvalidExplanationFallsBack(t *testing.T) {
	for _, content := range []string{"broken", `{"other":"bad"}`, `{"explanation":" "}`} {
		r := Router{Local: stubProvider{content: []byte(content)}, External: stubProvider{content: []byte(`{"explanation":"ok"}`)}}
		res, err := r.Generate(context.Background(), Request{Purpose: "explain"})
		if err != nil || res == nil || string(res.Content) != `{"explanation":"ok"}` {
			t.Fatalf("failed fallback for %s", content)
		}
	}
}

func TestRouterCanceledDoesNotCallExternal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	externalCalled := false
	var outcomes []string
	r := Router{
		Local: funcProvider(func(c context.Context, req Request) (*Response, error) {
			cancel()
			return nil, context.Canceled
		}),
		External: funcProvider(func(c context.Context, req Request) (*Response, error) {
			externalCalled = true
			return &Response{Content: []byte(`{"explanation":"should-not-run"}`)}, nil
		}),
	}
	_, err := r.Generate(ctx, Request{
		Observe: func(a Attempt) { outcomes = append(outcomes, a.Provider+":"+a.Outcome) },
	})
	if err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if externalCalled {
		t.Fatal("external provider was called after parent context canceled")
	}
	if len(outcomes) != 1 || outcomes[0] != "local:canceled" {
		t.Fatalf("outcomes = %v, want [local:canceled]", outcomes)
	}
}

type funcProvider func(ctx context.Context, req Request) (*Response, error)

func (f funcProvider) Generate(ctx context.Context, req Request) (*Response, error) {
	return f(ctx, req)
}
