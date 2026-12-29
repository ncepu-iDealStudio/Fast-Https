package agentview

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelSavePreservesOtherFieldsAndKeyModes(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(cfgPath, []byte(`{"monitor_dir":"logs/m","alert_channel":"feishu"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	on := true
	view, err := SaveModelSettings(cfgPath, ModelSaveInput{
		Slot:          "local",
		ProviderName:  "My Relay",
		Protocol:      "anthropic",
		URL:           "https://relay.example/v1",
		Model:         "claude-sonnet-4",
		APIKey:        "sk-ant-secret",
		KeyMode:       "set",
		ModelAnalysis: &on,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.LocalProtocol != "anthropic" || view.LocalProviderName != "My Relay" || view.LocalKeySource != "file" || !view.ModelAnalysis {
		t.Fatalf("unexpected saved view: %+v", view)
	}
	// 原有非模型字段必须保留
	raw, _ := os.ReadFile(cfgPath)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["monitor_dir"] != "logs/m" || doc["alert_channel"] != "feishu" || doc["model_key"] != "sk-ant-secret" {
		t.Fatalf("unexpected saved json: %+v", doc)
	}

	// key_mode=keep 更新模型名时不得丢弃原密钥
	view2, err := SaveModelSettings(cfgPath, ModelSaveInput{
		Slot:     "local",
		Protocol: "anthropic",
		URL:      "https://relay.example/v1",
		Model:    "claude-haiku-4",
		KeyMode:  "keep",
	})
	if err != nil || view2.LocalKeySource != "file" || view2.LocalModel != "claude-haiku-4" {
		t.Fatalf("keep key failed: view=%+v err=%v", view2, err)
	}

	// key_mode=clear 删除文件内密钥
	view3, err := SaveModelSettings(cfgPath, ModelSaveInput{
		Slot:     "local",
		Protocol: "anthropic",
		URL:      "https://relay.example/v1",
		Model:    "claude-haiku-4",
		KeyMode:  "clear",
	})
	if err != nil || view3.LocalKeySource != "none" {
		t.Fatalf("clear key failed: view=%+v err=%v", view3, err)
	}
}

func TestFetchDetectAndTestMultiProtocol(t *testing.T) {
	// 1. OpenAI + Responses
	srvOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5"},{"id":"qwen2.5-7b"}]}`))
		case "/responses":
			_, _ = w.Write([]byte(`{"output_text":"{\"ok\":true}"}`))
		case "/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"ok\":true}"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvOpenAI.Close()

	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	fetched, err := FetchModels(t.Context(), cfgPath, ModelEndpointInput{
		Protocol: ModelProtoOpenAI, URL: srvOpenAI.URL, APIKey: "sk-1", KeyMode: "set",
	})
	if err != nil || len(fetched.Models) != 2 || fetched.Models[0] != "gpt-5" {
		t.Fatalf("openai fetch failed: %+v err=%v", fetched, err)
	}
	testedResp, err := TestModelEndpoint(t.Context(), cfgPath, ModelEndpointInput{
		Protocol: ModelProtoOpenAIResponses, URL: srvOpenAI.URL, Model: "gpt-5", APIKey: "sk-1", KeyMode: "set",
	}, false)
	if err != nil || !testedResp.OK {
		t.Fatalf("openai_responses test failed: %+v err=%v", testedResp, err)
	}

	// 2. Anthropic 自动协议检测 + 连通测试
	srvAnt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("anthropic-version") == "" || r.Header.Get("x-api-key") != "sk-ant" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4"}]}`))
			return
		}
		if r.URL.Path == "/v1/messages" {
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"ok\":true}"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srvAnt.Close()

	detAnt, err := DetectModelProtocol(t.Context(), cfgPath, ModelEndpointInput{URL: srvAnt.URL, APIKey: "sk-ant", KeyMode: "set"})
	if err != nil || !detAnt.Detected || detAnt.Protocol != ModelProtoAnthropic || len(detAnt.Models) != 1 {
		t.Fatalf("detect anthropic failed: %+v err=%v", detAnt, err)
	}
	testAnt, err := TestModelEndpoint(t.Context(), cfgPath, ModelEndpointInput{
		Protocol: ModelProtoAnthropic, URL: srvAnt.URL, Model: "claude-sonnet-4", APIKey: "sk-ant", KeyMode: "set",
	}, false)
	if err != nil || !testAnt.OK {
		t.Fatalf("test anthropic failed: %+v err=%v", testAnt, err)
	}

	// 3. Gemini 模型拉取（去除 models/ 前缀）+ 连通测试
	srvGem := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "sk-gem" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path == "/models" {
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"}]}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, ":generateContent") {
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"ok\":true}"}]}}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srvGem.Close()

	detGem, err := DetectModelProtocol(t.Context(), cfgPath, ModelEndpointInput{URL: srvGem.URL, APIKey: "sk-gem", KeyMode: "set"})
	if err != nil || !detGem.Detected || detGem.Protocol != ModelProtoGemini || detGem.Models[0] != "gemini-2.5-flash" {
		t.Fatalf("detect gemini failed: %+v err=%v", detGem, err)
	}
	testGem, err := TestModelEndpoint(t.Context(), cfgPath, ModelEndpointInput{
		Protocol: ModelProtoGemini, URL: srvGem.URL, Model: "gemini-2.5-flash", APIKey: "sk-gem", KeyMode: "set",
	}, false)
	if err != nil || !testGem.OK {
		t.Fatalf("test gemini failed: %+v err=%v", testGem, err)
	}
}
