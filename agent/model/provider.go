package model

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ErrUnavailable 表示没有配置可用的模型。规则诊断仍可继续。
var ErrUnavailable = errors.New("model unavailable")

// Request 是一次模型调用。模型只返回结构化文本，不得到工具。
type Request struct {
	Purpose    string
	System     string
	User       string
	JSONSchema json.RawMessage
	Observe    func(Attempt)              `json:"-"`
	Validate   func(json.RawMessage) bool `json:"-"`
}

// Response 是模型返回的 JSON 正文。不能反序列化时视为调用失败。
type Response struct {
	Provider string
	Model    string
	Content  json.RawMessage
}

// Provider 是本地或外部模型的统一接口。
type Provider interface {
	Generate(ctx context.Context, req Request) (*Response, error)
}

// Router 先试本地，失败再试外部。两者都没有时返回 ErrUnavailable。
type Router struct {
	Local    Provider
	External Provider
}

func (r Router) Generate(ctx context.Context, req Request) (*Response, error) {
	if r.Local != nil {
		local := ctx
		if deadline, ok := ctx.Deadline(); ok && r.External != nil {
			var cancel context.CancelFunc
			local, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
			defer cancel()
		}
		resp, err := tryProvider(local, r.Local, "local", req)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if r.External != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return tryProvider(ctx, r.External, "external", req)
	}
	return nil, ErrUnavailable
}

// Attempt 只包含固定字段，不把供应商的错误正文或令牌写入日志。
type Attempt struct {
	Provider   string `json:"provider"`
	Outcome    string `json:"outcome"`
	DurationMS int64  `json:"duration_ms"`
}

func tryProvider(ctx context.Context, p Provider, name string, req Request) (*Response, error) {
	started := time.Now()
	resp, err := p.Generate(ctx, req)
	outcome := "success"
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		outcome, err = "canceled", ctx.Err()
	case ctx.Err() != nil:
		outcome, err = "timeout", ctx.Err()
	case err != nil:
		outcome = "error"
	case resp == nil || !json.Valid(resp.Content):
		outcome, err = "invalid", ErrUnavailable
	case req.Validate != nil && !req.Validate(resp.Content):
		outcome, err = "invalid", ErrUnavailable
	case req.Purpose == "explain":
		var body struct {
			Explanation string `json:"explanation"`
		}
		if json.Unmarshal(resp.Content, &body) != nil || strings.TrimSpace(body.Explanation) == "" {
			outcome, err = "invalid", ErrUnavailable
		}
	}
	if req.Observe != nil {
		req.Observe(Attempt{Provider: name, Outcome: outcome, DurationMS: time.Since(started).Milliseconds()})
	}
	return resp, err
}
