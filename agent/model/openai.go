package model

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	ProtocolOpenAI          = "openai"
	ProtocolOpenAIResponses = "openai_responses"
	ProtocolAnthropic       = "anthropic"
	ProtocolGemini          = "gemini"
)

// NormalizeProtocol 归一化模型协议标识；空字符串默认回退为 openai。
func NormalizeProtocol(p string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", ProtocolOpenAI, "openai_chat", "openai-compatible":
		return ProtocolOpenAI, true
	case ProtocolOpenAIResponses, "openai-responses", "responses":
		return ProtocolOpenAIResponses, true
	case ProtocolAnthropic, "claude":
		return ProtocolAnthropic, true
	case ProtocolGemini, "google":
		return ProtocolGemini, true
	default:
		return "", false
	}
}

// Chat 调用多协议大模型接口（OpenAI 兼容 / OpenAI Responses / Anthropic 兼容 / Gemini 兼容）。不注册工具。
type Chat struct {
	BaseURL  string
	Name     string
	Model    string
	APIKey   string
	Protocol string
	HTTP     *http.Client
}

// Endpoint 描述单个主/备用模型端点的配置。
type Endpoint struct {
	BaseURL  string
	Model    string
	APIKey   string
	Protocol string
}

// AnalysisTimeout 仅适用于独立后台分析，包括备用模型在内的总预算。
const AnalysisTimeout = 90 * time.Second

func (c Chat) Generate(ctx context.Context, req Request) (*Response, error) {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" || strings.TrimSpace(c.Model) == "" {
		return nil, ErrUnavailable
	}
	proto, ok := NormalizeProtocol(c.Protocol)
	if !ok {
		return nil, fmt.Errorf("unsupported model protocol %q", c.Protocol)
	}
	timeout := 5 * time.Second
	if req.Purpose == "analysis" {
		timeout = AnalysisTimeout
	}
	httpReq, err := c.buildRequest(ctx, proto, base, req)
	if err != nil {
		return nil, err
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	safeClient := *client
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := safeClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model HTTP %d", resp.StatusCode)
	}
	text, err := extractContent(proto, body)
	if err != nil {
		return nil, err
	}
	return &Response{
		Provider: c.Name,
		Model:    c.Model,
		Content:  json.RawMessage(stripJSONFence(text)),
	}, nil
}

func (c Chat) buildRequest(ctx context.Context, proto, base string, req Request) (*http.Request, error) {
	var endpoint string
	var payload any
	headers := map[string]string{"Content-Type": "application/json"}

	switch proto {
	case ProtocolOpenAI:
		endpoint = base + "/chat/completions"
		p := map[string]any{
			"model": c.Model,
			"messages": []map[string]string{
				{"role": "system", "content": req.System},
				{"role": "user", "content": req.User},
			},
		}
		if req.Purpose == "analysis" {
			p["response_format"] = map[string]string{"type": "json_object"}
			p["temperature"] = 0
			p["max_tokens"] = 256
			// Qwen 的推理过程可能耗尽短 JSON 答案的生成预算。
			if strings.HasPrefix(strings.ToLower(c.Model), "qwen") {
				p["chat_template_kwargs"] = map[string]bool{"enable_thinking": false}
			}
		}
		payload = p
		if c.APIKey != "" {
			headers["Authorization"] = "Bearer " + c.APIKey
		}

	case ProtocolOpenAIResponses:
		endpoint = base + "/responses"
		p := map[string]any{
			"model":        c.Model,
			"instructions": req.System,
			"input":        req.User,
		}
		if req.Purpose == "analysis" {
			p["temperature"] = 0
			p["max_output_tokens"] = 256
			p["text"] = map[string]any{"format": map[string]string{"type": "json_object"}}
		}
		payload = p
		if c.APIKey != "" {
			headers["Authorization"] = "Bearer " + c.APIKey
		}

	case ProtocolAnthropic:
		if strings.HasSuffix(base, "/v1") {
			endpoint = base + "/messages"
		} else {
			endpoint = base + "/v1/messages"
		}
		maxTok := 512
		if req.Purpose == "analysis" {
			maxTok = 256
		}
		p := map[string]any{
			"model":      c.Model,
			"max_tokens": maxTok,
			"system":     req.System,
			"messages":   []map[string]string{{"role": "user", "content": req.User}},
		}
		if req.Purpose == "analysis" {
			p["temperature"] = 0
		}
		payload = p
		headers["anthropic-version"] = "2023-06-01"
		if c.APIKey != "" {
			headers["x-api-key"] = c.APIKey
		}

	case ProtocolGemini:
		modelName := strings.TrimPrefix(strings.TrimSpace(c.Model), "models/")
		endpoint = base + "/models/" + url.PathEscape(modelName) + ":generateContent"
		genCfg := map[string]any{"maxOutputTokens": 512}
		if req.Purpose == "analysis" {
			genCfg["temperature"] = 0
			genCfg["maxOutputTokens"] = 256
			genCfg["responseMimeType"] = "application/json"
		}
		payload = map[string]any{
			"systemInstruction": map[string]any{"parts": []map[string]string{{"text": req.System}}},
			"contents":          []map[string]any{{"role": "user", "parts": []map[string]string{{"text": req.User}}}},
			"generationConfig":  genCfg,
		}
		if c.APIKey != "" {
			headers["x-goog-api-key"] = c.APIKey
		}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	return httpReq, nil
}

func extractContent(proto string, body []byte) (string, error) {
	switch proto {
	case ProtocolOpenAI:
		var parsed struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Choices) == 0 {
			return "", fmt.Errorf("model response has no choices")
		}
		return parsed.Choices[0].Message.Content, nil

	case ProtocolOpenAIResponses:
		var parsed struct {
			OutputText string `json:"output_text"`
			Output     []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "", fmt.Errorf("invalid responses payload")
		}
		if strings.TrimSpace(parsed.OutputText) != "" {
			return parsed.OutputText, nil
		}
		var sb strings.Builder
		for _, item := range parsed.Output {
			if item.Type != "" && item.Type != "message" {
				continue
			}
			for _, part := range item.Content {
				if part.Type != "" && part.Type != "output_text" && part.Type != "text" {
					continue
				}
				sb.WriteString(part.Text)
			}
		}
		if strings.TrimSpace(sb.String()) == "" {
			return "", fmt.Errorf("responses payload has no text")
		}
		return sb.String(), nil

	case ProtocolAnthropic:
		var parsed struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Content) == 0 {
			return "", fmt.Errorf("anthropic response has no content")
		}
		var sb strings.Builder
		for _, c := range parsed.Content {
			if c.Type == "" || c.Type == "text" {
				sb.WriteString(c.Text)
			}
		}
		if strings.TrimSpace(sb.String()) == "" {
			return "", fmt.Errorf("anthropic response has no text")
		}
		return sb.String(), nil

	case ProtocolGemini:
		var parsed struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Candidates) == 0 {
			return "", fmt.Errorf("gemini response has no candidates")
		}
		var sb strings.Builder
		for _, p := range parsed.Candidates[0].Content.Parts {
			sb.WriteString(p.Text)
		}
		if strings.TrimSpace(sb.String()) == "" {
			return "", fmt.Errorf("gemini response has no text")
		}
		return sb.String(), nil
	}
	return "", fmt.Errorf("unsupported protocol")
}

func stripJSONFence(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}
	rest := trimmed[3:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[nl+1:]
	} else {
		rest = strings.TrimLeft(rest, " \t")
		if !strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, "[") {
			if idx := strings.IndexAny(rest, " \t{["); idx >= 0 {
				rest = rest[idx:]
			}
		}
	}
	if end := strings.LastIndex(rest, "```"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// FromConfig 按多协议端点配置组装本地优先、外部备用的路由器。都没配置时返回 nil。
func FromConfig(local, external Endpoint) Provider {
	var r Router
	if strings.TrimSpace(local.BaseURL) != "" {
		r.Local = Chat{
			BaseURL:  local.BaseURL,
			Name:     "local",
			Model:    first(local.Model, "local"),
			APIKey:   local.APIKey,
			Protocol: local.Protocol,
		}
	}
	if strings.TrimSpace(external.BaseURL) != "" {
		r.External = Chat{
			BaseURL:  external.BaseURL,
			Name:     "external",
			Model:    first(external.Model, "external"),
			APIKey:   external.APIKey,
			Protocol: external.Protocol,
		}
	}
	if r.Local == nil && r.External == nil {
		return nil
	}
	return r
}

// FromEnv 按地址组装本地优先、外部备用的路由器（默认 OpenAI 兼容协议）。都没配置时返回 nil。
func FromEnv(localURL, localModel, externalURL, externalModel, apiKey string, externalKey ...string) Provider {
	extKey := ""
	if len(externalKey) > 0 {
		extKey = externalKey[0]
	}
	return FromConfig(
		Endpoint{BaseURL: localURL, Model: localModel, APIKey: apiKey, Protocol: ProtocolOpenAI},
		Endpoint{BaseURL: externalURL, Model: externalModel, APIKey: extKey, Protocol: ProtocolOpenAI},
	)
}

func first(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
