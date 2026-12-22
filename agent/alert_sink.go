package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"
)

type alertSink struct {
	channel, target  string
	endpoint, secret string
	client           *http.Client
	ingested         chan struct{}
}

var feishuHook = regexp.MustCompile(`^https://open\.feishu\.cn/open-apis/bot/v2/hook/[A-Za-z0-9_-]{1,160}$`)

// 凭据只由通知端读取。不将 URL、原始错误或响应内容写入状态库。
func newAlertSink(cfg Config) (*alertSink, error) {
	s := &alertSink{channel: cfg.AlertChannel, ingested: make(chan struct{}, 1)}
	switch cfg.AlertChannel {
	case "", "off":
		return nil, nil
	case "local":
		if cfg.AlertLocalPort < 1 || cfg.AlertLocalPort > 65535 {
			return nil, errors.New("invalid alert_local_port")
		}
		s.endpoint = fmt.Sprintf("http://127.0.0.1:%d/alerts", cfg.AlertLocalPort)
	case "feishu":
		var key struct {
			Webhook string `json:"webhook"`
			Secret  string `json:"secret"`
		}
		info, err := os.Stat(cfg.AlertCredentialsFile)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
			return nil, errors.New("invalid alert credentials file")
		}
		raw, err := os.ReadFile(cfg.AlertCredentialsFile)
		if err != nil || json.Unmarshal(raw, &key) != nil || !feishuHook.MatchString(key.Webhook) {
			return nil, errors.New("invalid Feishu credentials")
		}
		s.endpoint, s.secret = key.Webhook, key.Secret
	default:
		return nil, errors.New("unsupported alert_channel")
	}
	// 切换测试群后，旧目的地的待发记录不能转投新群。
	s.target = fmt.Sprintf("%x", sha256.Sum256([]byte(s.endpoint)))
	s.client = &http.Client{Timeout: 3 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16384},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return s, nil
}

func (s *alertSink) payload(text string, now time.Time) []byte {
	doc := map[string]any{"msg_type": "text", "content": map[string]string{"text": text}}
	if s.secret != "" {
		timestamp := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(timestamp+"\n"+s.secret))
		doc["timestamp"] = timestamp
		doc["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	data, _ := json.Marshal(doc)
	return data
}

func (s *alertSink) send(ctx context.Context, id, text string) (status, reason string) {
	// 未获得连接时可以安全重试。取得连接后超时或断线，无法证明对端未接收。
	var connected atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, s.endpoint, bytes.NewReader(s.payload(text, time.Now())))
	if err != nil {
		return "failed", "request"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Alert-ID", id)
	resp, err := s.client.Do(req)
	if err != nil {
		if connected.Load() {
			return "unknown", "no_ack"
		}
		return "retry", "connect"
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		return "retry", "http_busy"
	}
	// 网关返回 5xx 时，机器人可能已经处理了 POST。
	if resp.StatusCode >= 500 {
		return "unknown", "gateway"
	}
	if resp.StatusCode != http.StatusOK {
		return "failed", "http_rejected"
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	var reply struct {
		Code *int `json:"code"`
	}
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &reply) != nil || reply.Code == nil {
		return "unknown", "invalid_ack"
	}
	switch *reply.Code {
	case 0:
		return "sent", "accepted"
	case 11232:
		return "retry", "throttled"
	default:
		return "failed", "robot_rejected"
	}
}
