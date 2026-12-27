package agentview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	ModelProtoOpenAI          = "openai"
	ModelProtoOpenAIResponses = "openai_responses"
	ModelProtoAnthropic       = "anthropic"
	ModelProtoGemini          = "gemini"
)

// NormalizeModelProtocol 归一化协议标识；空字符串默认回退为 openai。
func NormalizeModelProtocol(p string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", ModelProtoOpenAI, "openai_chat", "openai-compatible":
		return ModelProtoOpenAI, true
	case ModelProtoOpenAIResponses, "openai-responses", "responses":
		return ModelProtoOpenAIResponses, true
	case ModelProtoAnthropic, "claude":
		return ModelProtoAnthropic, true
	case ModelProtoGemini, "google":
		return ModelProtoGemini, true
	default:
		return "", false
	}
}

// ModelEndpointInput 描述表单或 stdin 传入的临时模型连接参数（绝不通过命令行参数传递密钥）。
type ModelEndpointInput struct {
	Target   string `json:"target,omitempty"`   // "local" | "external"（当 key_mode="keep" 时回落读取已存密钥）
	Protocol string `json:"protocol,omitempty"` // openai | openai_responses | anthropic | gemini
	URL      string `json:"url,omitempty"`
	Model    string `json:"model,omitempty"`
	APIKey   string `json:"api_key,omitempty"`
	KeyMode  string `json:"key_mode,omitempty"` // "set" | "keep" | "clear"
}

// ModelSaveInput 用于通过 stdin 安全写入 agent.json（保留其他非模型字段，权限 0600 原子替换）。
type ModelSaveInput struct {
	Slot          string `json:"slot"` // "local" | "external" | "flags"
	ProviderName  string `json:"provider_name,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
	URL           string `json:"url,omitempty"`
	Model         string `json:"model,omitempty"`
	APIKey        string `json:"api_key,omitempty"`
	KeyMode       string `json:"key_mode,omitempty"` // "keep" | "set" | "clear"
	ModelAnalysis *bool  `json:"model_analysis,omitempty"`
	ModelDisabled *bool  `json:"model_disabled,omitempty"`
}

// ModelFetchResult 返回从供应商 /models 接口拉取的可用模型 ID 列表。
type ModelFetchResult struct {
	Protocol  string   `json:"protocol"`
	URL       string   `json:"url"`
	Models    []string `json:"models"`
	LatencyMS int64    `json:"latency_ms"`
}

// ModelDetectResult 返回协议探测命中的协议与可选模型列表。
type ModelDetectResult struct {
	Detected  bool     `json:"detected"`
	Protocol  string   `json:"protocol,omitempty"`
	Models    []string `json:"models,omitempty"`
	LatencyMS int64    `json:"latency_ms"`
	Error     string   `json:"error,omitempty"`
}

func validateEndpointURL(raw string) (string, error) {
	uStr := strings.TrimRight(strings.TrimSpace(raw), "/")
	if uStr == "" {
		return "", nil
	}
	u, err := url.Parse(uStr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid model URL %q (must start with http:// or https://)", raw)
	}
	return uStr, nil
}

func resolveEndpointWithSaved(configPath string, in ModelEndpointInput) (proto, baseURL, modelName, apiKey string, disabled bool, err error) {
	cfg, _, err := resolveRawModelConfig(configPath)
	if err != nil {
		return "", "", "", "", false, err
	}
	disabled = cfg.ModelDisabled
	target := in.Target
	if target != "external" {
		target = "local"
	}
	savedProto, savedURL, savedModel, savedKey := cfg.ModelProtocol, cfg.ModelURL, cfg.Model, cfg.ModelKey
	if target == "external" {
		savedProto, savedURL, savedModel, savedKey = cfg.ModelExternalProtocol, cfg.ModelExternalURL, cfg.ModelExternal, cfg.ModelExternalKey
	}
	rawProto := in.Protocol
	if strings.TrimSpace(rawProto) == "" {
		rawProto = savedProto
	}
	var ok bool
	proto, ok = NormalizeModelProtocol(rawProto)
	if !ok {
		return "", "", "", "", disabled, fmt.Errorf("unsupported protocol %q", rawProto)
	}
	rawURL := strings.TrimSpace(in.URL)
	if rawURL == "" {
		rawURL = savedURL
	}
	baseURL, err = validateEndpointURL(rawURL)
	if err != nil {
		return "", "", "", "", disabled, err
	}
	modelName = strings.TrimSpace(in.Model)
	if modelName == "" {
		modelName = savedModel
	}
	switch strings.ToLower(strings.TrimSpace(in.KeyMode)) {
	case "clear":
		apiKey = ""
	case "set":
		apiKey = strings.TrimSpace(in.APIKey)
	default:
		if strings.TrimSpace(in.APIKey) != "" {
			apiKey = strings.TrimSpace(in.APIKey)
		} else {
			apiKey = savedKey
		}
	}
	return proto, baseURL, modelName, apiKey, disabled, nil
}

// SaveModelSettings 原子更新 agent.json 中的模型段落，保留其他配置项，不暴露密钥原文。
func SaveModelSettings(configPath string, in ModelSaveInput) (ModelSettingsView, error) {
	if strings.TrimSpace(configPath) == "" {
		configPath = "agent.json"
	}
	slot := strings.ToLower(strings.TrimSpace(in.Slot))
	if slot != "local" && slot != "external" && slot != "flags" {
		return ModelSettingsView{}, fmt.Errorf("slot must be local, external, or flags")
	}

	doc := map[string]any{}
	if raw, err := os.ReadFile(configPath); err == nil {
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &doc); err != nil {
				return ModelSettingsView{}, fmt.Errorf("parse existing agent config: %w", err)
			}
		}
	} else if !os.IsNotExist(err) {
		return ModelSettingsView{}, err
	}

	if in.ModelAnalysis != nil {
		doc["model_analysis"] = *in.ModelAnalysis
	}
	if in.ModelDisabled != nil {
		doc["model_disabled"] = *in.ModelDisabled
	}

	if slot == "local" || slot == "external" {
		proto, ok := NormalizeModelProtocol(in.Protocol)
		if !ok {
			return ModelSettingsView{}, fmt.Errorf("unsupported protocol %q", in.Protocol)
		}
		cleanURL, err := validateEndpointURL(in.URL)
		if err != nil {
			return ModelSettingsView{}, err
		}
		cleanModel := strings.TrimSpace(in.Model)
		cleanName := strings.TrimSpace(in.ProviderName)
		if cleanURL != "" && cleanModel == "" {
			return ModelSettingsView{}, fmt.Errorf("model name is required when base URL is set")
		}
		prefix := "model"
		if slot == "external" {
			prefix = "model_external"
		}
		setOrDelete := func(k, v string) {
			if v == "" {
				delete(doc, k)
			} else {
				doc[k] = v
			}
		}
		if slot == "local" {
			setOrDelete("model_url", cleanURL)
			setOrDelete("model", cleanModel)
			if cleanURL == "" {
				delete(doc, "model_protocol")
				delete(doc, "model_provider_name")
			} else {
				doc["model_protocol"] = proto
				setOrDelete("model_provider_name", cleanName)
			}
		} else {
			setOrDelete("model_external_url", cleanURL)
			setOrDelete("model_external", cleanModel)
			if cleanURL == "" {
				delete(doc, "model_external_protocol")
				delete(doc, "model_external_provider_name")
			} else {
				doc["model_external_protocol"] = proto
				setOrDelete("model_external_provider_name", cleanName)
			}
		}
		keyField := prefix + "_key"
		switch strings.ToLower(strings.TrimSpace(in.KeyMode)) {
		case "clear":
			delete(doc, keyField)
		case "set":
			if k := strings.TrimSpace(in.APIKey); k != "" {
				doc[keyField] = k
			} else {
				delete(doc, keyField)
			}
		case "", "keep":
			if cleanURL == "" {
				delete(doc, keyField)
			}
		default:
			return ModelSettingsView{}, fmt.Errorf("key_mode must be keep, set, or clear")
		}
	}

	parent := filepath.Dir(configPath)
	if parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return ModelSettingsView{}, err
		}
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return ModelSettingsView{}, err
	}
	encoded = append(encoded, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d", configPath, time.Now().UnixNano())
	if err := os.WriteFile(tmp, encoded, 0o600); err != nil {
		return ModelSettingsView{}, err
	}
	if err := os.Rename(tmp, configPath); err != nil {
		_ = os.Remove(tmp)
		return ModelSettingsView{}, err
	}
	return ReadModelSettings(configPath)
}

// FetchModels 按所选协议拉取供应商模型列表（只读，不跟随重定向，最多返回 200 项）。
func FetchModels(ctx context.Context, configPath string, in ModelEndpointInput) (ModelFetchResult, error) {
	proto, baseURL, _, apiKey, _, err := resolveEndpointWithSaved(configPath, in)
	if err != nil {
		return ModelFetchResult{}, err
	}
	if baseURL == "" {
		return ModelFetchResult{}, errors.New("base URL is required")
	}
	start := time.Now()
	models, err := listModelsHTTP(ctx, proto, baseURL, apiKey, 10*time.Second)
	if err != nil {
		return ModelFetchResult{}, fmt.Errorf("%s", scrub(err.Error()))
	}
	return ModelFetchResult{
		Protocol:  proto,
		URL:       baseURL,
		Models:    models,
		LatencyMS: time.Since(start).Milliseconds(),
	}, nil
}

// DetectModelProtocol 依次试探 OpenAI 兼容、Anthropic 兼容与 Gemini 兼容的模型列表接口。
func DetectModelProtocol(ctx context.Context, configPath string, in ModelEndpointInput) (ModelDetectResult, error) {
	_, baseURL, _, apiKey, _, err := resolveEndpointWithSaved(configPath, in)
	if err != nil {
		return ModelDetectResult{}, err
	}
	if baseURL == "" {
		return ModelDetectResult{}, errors.New("base URL is required")
	}
	start := time.Now()
	order := []string{ModelProtoOpenAI, ModelProtoAnthropic, ModelProtoGemini}
	if strings.Contains(strings.ToLower(baseURL), "anthropic") {
		order = []string{ModelProtoAnthropic, ModelProtoOpenAI, ModelProtoGemini}
	} else if strings.Contains(strings.ToLower(baseURL), "googleapis") || strings.Contains(strings.ToLower(baseURL), "gemini") {
		order = []string{ModelProtoGemini, ModelProtoOpenAI, ModelProtoAnthropic}
	}
	var lastErr error
	for _, proto := range order {
		models, err := listModelsHTTP(ctx, proto, baseURL, apiKey, 4*time.Second)
		if err == nil {
			return ModelDetectResult{
				Detected:  true,
				Protocol:  proto,
				Models:    models,
				LatencyMS: time.Since(start).Milliseconds(),
			}, nil
		}
		lastErr = err
	}
	msg := "no supported protocol matched"
	if lastErr != nil {
		msg = scrub(lastErr.Error())
	}
	return ModelDetectResult{
		Detected:  false,
		LatencyMS: time.Since(start).Milliseconds(),
		Error:     msg,
	}, nil
}

// TestModelEndpoint 用固定无业务内容样例测试已保存或表单中尚未保存的模型端点。
func TestModelEndpoint(ctx context.Context, configPath string, in ModelEndpointInput, checkDisabled bool) (ModelTestResult, error) {
	proto, baseURL, modelName, apiKey, disabled, err := resolveEndpointWithSaved(configPath, in)
	if err != nil {
		return ModelTestResult{}, err
	}
	target := in.Target
	if target != "external" {
		target = "local"
	}
	res := ModelTestResult{Target: target, Protocol: proto, URL: baseURL, Model: modelName}
	if checkDisabled && disabled {
		res.Error = "model calls are disabled (model_disabled=true)"
		return res, nil
	}
	if baseURL == "" {
		res.Error = "model endpoint is not configured"
		return res, nil
	}
	if modelName == "" {
		res.Error = "model name is required"
		return res, nil
	}
	start := time.Now()
	_, callErr := callModelProtocol(ctx, proto, baseURL, modelName, apiKey,
		"Return a JSON object {\"ok\":true}. No business data is included.",
		`{"ping":"fast-https-connectivity-check"}`, 12*time.Second)
	res.LatencyMS = time.Since(start).Milliseconds()
	if callErr != nil {
		res.Error = scrub(callErr.Error())
		return res, nil
	}
	res.OK = true
	return res, nil
}

func listModelsHTTP(ctx context.Context, proto, base, apiKey string, timeout time.Duration) ([]string, error) {
	endpoint := base + "/models"
	if proto == ModelProtoAnthropic && !strings.HasSuffix(base, "/v1") {
		endpoint = base + "/v1/models"
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	switch proto {
	case ModelProtoAnthropic:
		httpReq.Header.Set("anthropic-version", "2023-06-01")
		if apiKey != "" {
			httpReq.Header.Set("x-api-key", apiKey)
		}
	case ModelProtoGemini:
		if apiKey != "" {
			httpReq.Header.Set("x-goog-api-key", apiKey)
		}
	default:
		if apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}
	client := &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, proto)
	}
	seen := map[string]struct{}{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(id), "models/"))
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok || len(out) >= 200 {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if proto == ModelProtoGemini {
		var doc struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, fmt.Errorf("invalid gemini models response")
		}
		for _, m := range doc.Models {
			add(m.Name)
		}
	} else {
		var doc struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Models []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, fmt.Errorf("invalid models list response")
		}
		for _, m := range doc.Data {
			add(m.ID)
		}
		for _, m := range doc.Models {
			if m.ID != "" {
				add(m.ID)
			} else {
				add(m.Name)
			}
		}
	}
	sort.Strings(out)
	if out == nil {
		out = []string{}
	}
	return out, nil
}

func callModelProtocol(ctx context.Context, proto, baseURL, modelName, apiKey, system, user string, timeout time.Duration) (json.RawMessage, error) {
	norm, ok := NormalizeModelProtocol(proto)
	if !ok {
		return nil, fmt.Errorf("unsupported model protocol %q", proto)
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	var endpoint string
	var payload any
	headers := map[string]string{"Content-Type": "application/json"}

	switch norm {
	case ModelProtoOpenAI:
		endpoint = base + "/chat/completions"
		p := map[string]any{
			"model":           modelName,
			"temperature":     0,
			"max_tokens":      256,
			"response_format": map[string]string{"type": "json_object"},
			"messages": []map[string]string{
				{"role": "system", "content": system},
				{"role": "user", "content": user},
			},
		}
		if strings.HasPrefix(strings.ToLower(modelName), "qwen") {
			p["chat_template_kwargs"] = map[string]bool{"enable_thinking": false}
		}
		payload = p
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}

	case ModelProtoOpenAIResponses:
		endpoint = base + "/responses"
		payload = map[string]any{
			"model":             modelName,
			"instructions":      system,
			"input":             user,
			"temperature":       0,
			"max_output_tokens": 256,
			"text":              map[string]any{"format": map[string]string{"type": "json_object"}},
		}
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}

	case ModelProtoAnthropic:
		if strings.HasSuffix(base, "/v1") {
			endpoint = base + "/messages"
		} else {
			endpoint = base + "/v1/messages"
		}
		payload = map[string]any{
			"model":       modelName,
			"max_tokens":  256,
			"temperature": 0,
			"system":      system,
			"messages":    []map[string]string{{"role": "user", "content": user}},
		}
		headers["anthropic-version"] = "2023-06-01"
		if apiKey != "" {
			headers["x-api-key"] = apiKey
		}

	case ModelProtoGemini:
		endpoint = base + "/models/" + url.PathEscape(modelName) + ":generateContent"
		payload = map[string]any{
			"systemInstruction": map[string]any{"parts": []map[string]string{{"text": system}}},
			"contents":          []map[string]any{{"role": "user", "parts": []map[string]string{{"text": user}}}},
			"generationConfig": map[string]any{
				"temperature":      0,
				"maxOutputTokens":  256,
				"responseMimeType": "application/json",
			},
		}
		if apiKey != "" {
			headers["x-goog-api-key"] = apiKey
		}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	client := &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(httpReq)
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
	text, err := extractProtocolText(norm, body)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(unwrapJSONFence(text)), nil
}

func extractProtocolText(proto string, body []byte) (string, error) {
	switch proto {
	case ModelProtoOpenAI:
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
	case ModelProtoOpenAIResponses:
		var parsed struct {
			OutputText string `json:"output_text"`
			Output     []struct {
				Content []struct {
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
		for _, o := range parsed.Output {
			for _, c := range o.Content {
				sb.WriteString(c.Text)
			}
		}
		if strings.TrimSpace(sb.String()) == "" {
			return "", fmt.Errorf("responses payload has no text")
		}
		return sb.String(), nil
	case ModelProtoAnthropic:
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
	case ModelProtoGemini:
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

func unwrapJSONFence(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}
	if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
		trimmed = trimmed[nl+1:]
	}
	if end := strings.LastIndex(trimmed, "```"); end >= 0 {
		trimmed = trimmed[:end]
	}
	return strings.TrimSpace(trimmed)
}
