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

func TestMultiProtocolAdapters(t *testing.T) {
	t.Run("openai_responses", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer sk-resp" {
				t.Fatalf("unexpected request: path=%s auth=%s", r.URL.Path, r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"output_text":"{\"explanation\":\"responses ok\"}"}`))
		}))
		defer srv.Close()
		res, err := (Chat{BaseURL: srv.URL, Name: "local", Model: "gpt-5", APIKey: "sk-resp", Protocol: ProtocolOpenAIResponses}).
			Generate(t.Context(), Request{Purpose: "analysis", System: "sys", User: "usr"})
		if err != nil || string(res.Content) != `{"explanation":"responses ok"}` {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-ant" || r.Header.Get("anthropic-version") == "" {
				t.Fatalf("unexpected request: path=%s key=%s", r.URL.Path, r.Header.Get("x-api-key"))
			}
			_, _ = w.Write([]byte("{\"content\":[{\"type\":\"text\",\"text\":\"```json\\n{\\\"ok\\\":true}\\n```\"}]}"))
		}))
		defer srv.Close()
		res, err := (Chat{BaseURL: srv.URL, Name: "external", Model: "claude-sonnet-4", APIKey: "sk-ant", Protocol: ProtocolAnthropic}).
			Generate(t.Context(), Request{Purpose: "analysis", System: "sys", User: "usr"})
		if err != nil || string(res.Content) != `{"ok":true}` {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})

	t.Run("gemini", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/models/gemini-2.5-flash:generateContent" || r.Header.Get("x-goog-api-key") != "sk-gem" {
				t.Fatalf("unexpected request: path=%s key=%s", r.URL.Path, r.Header.Get("x-goog-api-key"))
			}
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"ok\":true}"}]}}]}`))
		}))
		defer srv.Close()
		res, err := (Chat{BaseURL: srv.URL, Name: "external", Model: "gemini-2.5-flash", APIKey: "sk-gem", Protocol: ProtocolGemini}).
			Generate(t.Context(), Request{Purpose: "analysis", System: "sys", User: "usr"})
		if err != nil || string(res.Content) != `{"ok":true}` {
			t.Fatalf("res=%+v err=%v", res, err)
		}
	})
}

type funcProvider func(ctx context.Context, req Request) (*Response, error)

func (f funcProvider) Generate(ctx context.Context, req Request) (*Response, error) {
	return f(ctx, req)
}
