package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// Config 是 Agent 自己的配置，不读站点 fast-https.json。
// 优先级：命令行 > 配置文件 > 环境变量 > 默认值。
type Config struct {
	configPath                string
	desktopSession            bool
	AlertChannel              string `json:"alert_channel"`
	AlertLocalPort            int    `json:"alert_local_port"`
	AlertCredentialsFile      string `json:"alert_credentials_file"`
	alerts                    *alertSink
	ManagerScope              string `json:"manager_scope"`
	AutoRestartHang           bool   `json:"auto_restart_hang"`
	AllowManualAdjustment     bool   `json:"allow_manual_adjustment"`
	PermissionPreset          string `json:"permission_preset"`
	EmergencyPaused           bool   `json:"emergency_paused"`
	AutoRateLimit             bool   `json:"auto_rate_limit"`
	AutoRevokeRateLimit       bool   `json:"auto_revoke_rate_limit"`
	AutoAdjustmentDryRun      *bool  `json:"auto_adjustment_dry_run,omitempty"`
	AutoRateMin               int    `json:"auto_rate_min,omitempty"`
	AutoRateMax               int    `json:"auto_rate_max,omitempty"`
	AutoMaxDurationSecs       int    `json:"auto_max_duration_seconds,omitempty"`
	AutoCooldownSecs          int    `json:"auto_cooldown_seconds,omitempty"`
	AutoMaxExecPerHour        int    `json:"auto_max_executions_per_hour,omitempty"`
	HealthPort                int    `json:"health_port"`
	ApprovalTTLSeconds        int    `json:"approval_ttl_seconds"`
	MonitorDir                string `json:"monitor_dir"`
	StateDir                  string `json:"state_dir"`
	PidFile                   string `json:"pid_file"`
	FastHTTPSBin              string `json:"fast_https_bin"`
	RuntimeURL                string `json:"runtime_url"`
	CertWarnDays              int    `json:"cert_warn_days"`
	ModelURL                  string `json:"model_url"`
	ModelProtocol             string `json:"model_protocol"`
	ModelProviderName         string `json:"model_provider_name"`
	ModelAnalysis             bool   `json:"model_analysis"`
	ModelDisabled             bool   `json:"model_disabled"`
	Model                     string `json:"model"`
	ModelExternalURL          string `json:"model_external_url"`
	ModelExternalProtocol     string `json:"model_external_protocol"`
	ModelExternalProviderName string `json:"model_external_provider_name"`
	ModelExternal             string `json:"model_external"`
	ModelExternalKey          string `json:"model_external_key"`
	ModelKey                  string `json:"model_key"`
}

func defaultConfig() Config {
	return Config{
		ManagerScope:       "system",
		ApprovalTTLSeconds: 1800,
		MonitorDir:         "logs/monitor",
		StateDir:           "state/agent",
		FastHTTPSBin:       "fast-https",
		RuntimeURL:         "http://127.0.0.1:9088/runtime",
		CertWarnDays:       defaultCertWarnDays,
		Model:              "local",
		ModelExternal:      "external",
	}
}

// LoadConfig 读取 agent.json。文件不存在时按环境变量和默认值运行。
func LoadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	applyEnv(&cfg)
	if strings.TrimSpace(path) != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				return Config{}, fmt.Errorf("read agent config %s: %w", path, err)
			}
		} else {
			var file Config
			if err := json.Unmarshal(raw, &file); err != nil {
				return Config{}, fmt.Errorf("parse agent config %s: %w", path, err)
			}
			mergeConfig(&cfg, file)
		}
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_MONITOR_DIR")); v != "" {
		cfg.MonitorDir = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_DIR")); v != "" {
		cfg.StateDir = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_BIN")); v != "" {
		cfg.FastHTTPSBin = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_PID_FILE")); v != "" {
		cfg.PidFile = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_RUNTIME_URL")); v != "" {
		cfg.RuntimeURL = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_URL")); v != "" {
		cfg.ModelURL = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_PROTOCOL")); v != "" {
		cfg.ModelProtocol = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL")); v != "" {
		cfg.Model = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_EXTERNAL_URL")); v != "" {
		cfg.ModelExternalURL = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_EXTERNAL_PROTOCOL")); v != "" {
		cfg.ModelExternalProtocol = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_EXTERNAL")); v != "" {
		cfg.ModelExternal = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_EXTERNAL_KEY")); v != "" {
		cfg.ModelExternalKey = v
	}
	if v := strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_KEY")); v != "" {
		cfg.ModelKey = v
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_MODEL_DISABLED"))); v == "1" || v == "true" {
		cfg.ModelDisabled = true
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_ALLOW_MANUAL_ADJUSTMENT"))); v == "1" || v == "true" {
		cfg.AllowManualAdjustment = true
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FASTHTTPS_AGENT_EMERGENCY_PAUSED"))); v == "1" || v == "true" {
		cfg.EmergencyPaused = true
	}
}

func mergeConfig(cfg *Config, file Config) {
	cfg.AutoRestartHang = file.AutoRestartHang
	if file.AllowManualAdjustment {
		cfg.AllowManualAdjustment = true
	}
	if strings.TrimSpace(file.PermissionPreset) != "" {
		cfg.PermissionPreset = strings.TrimSpace(file.PermissionPreset)
	}
	if file.EmergencyPaused {
		cfg.EmergencyPaused = true
	}
	cfg.AutoRateLimit = file.AutoRateLimit
	cfg.AutoRevokeRateLimit = file.AutoRevokeRateLimit
	if file.AutoAdjustmentDryRun != nil {
		v := *file.AutoAdjustmentDryRun
		cfg.AutoAdjustmentDryRun = &v
	}
	if file.AutoRateMin > 0 {
		cfg.AutoRateMin = file.AutoRateMin
	}
	if file.AutoRateMax > 0 {
		cfg.AutoRateMax = file.AutoRateMax
	}
	if file.AutoMaxDurationSecs > 0 {
		cfg.AutoMaxDurationSecs = file.AutoMaxDurationSecs
	}
	if file.AutoCooldownSecs > 0 {
		cfg.AutoCooldownSecs = file.AutoCooldownSecs
	}
	if file.AutoMaxExecPerHour > 0 {
		cfg.AutoMaxExecPerHour = file.AutoMaxExecPerHour
	}
	cfg.HealthPort = file.HealthPort
	cfg.ModelAnalysis = file.ModelAnalysis
	if file.ModelDisabled {
		cfg.ModelDisabled = true
	}
	cfg.AlertChannel = file.AlertChannel
	cfg.AlertLocalPort = file.AlertLocalPort
	cfg.AlertCredentialsFile = file.AlertCredentialsFile
	if file.ManagerScope != "" {
		cfg.ManagerScope = file.ManagerScope
	}
	if v := strings.TrimSpace(file.MonitorDir); v != "" {
		cfg.MonitorDir = v
	}
	if v := strings.TrimSpace(file.StateDir); v != "" {
		cfg.StateDir = v
	}
	if v := strings.TrimSpace(file.FastHTTPSBin); v != "" {
		cfg.FastHTTPSBin = v
	}
	if v := strings.TrimSpace(file.PidFile); v != "" {
		cfg.PidFile = v
	}
	if v := strings.TrimSpace(file.RuntimeURL); v != "" {
		cfg.RuntimeURL = v
	}
	if file.ApprovalTTLSeconds != 0 {
		cfg.ApprovalTTLSeconds = file.ApprovalTTLSeconds
	}
	if file.CertWarnDays != 0 {
		cfg.CertWarnDays = file.CertWarnDays
	}
	if v := strings.TrimSpace(file.ModelURL); v != "" {
		cfg.ModelURL = v
	}
	if v := strings.TrimSpace(file.ModelProtocol); v != "" {
		cfg.ModelProtocol = v
	}
	if v := strings.TrimSpace(file.ModelProviderName); v != "" {
		cfg.ModelProviderName = v
	}
	if v := strings.TrimSpace(file.Model); v != "" {
		cfg.Model = v
	}
	if v := strings.TrimSpace(file.ModelExternalURL); v != "" {
		cfg.ModelExternalURL = v
	}
	if v := strings.TrimSpace(file.ModelExternalProtocol); v != "" {
		cfg.ModelExternalProtocol = v
	}
	if v := strings.TrimSpace(file.ModelExternalProviderName); v != "" {
		cfg.ModelExternalProviderName = v
	}
	if v := strings.TrimSpace(file.ModelExternal); v != "" {
		cfg.ModelExternal = v
	}
	if v := strings.TrimSpace(file.ModelExternalKey); v != "" {
		cfg.ModelExternalKey = v
	}
	if v := strings.TrimSpace(file.ModelKey); v != "" {
		cfg.ModelKey = v
	}
}

func (c Config) Validate() error {
	if c.AutoRestartHang && (c.HealthPort < 1 || c.HealthPort > 65535 || c.HealthPort == 9088 || c.HealthPort == 9089 ||
		c.RuntimeURL != localRuntime || strings.TrimSpace(c.FastHTTPSBin) == "") {
		return fmt.Errorf("auto_restart_hang requires an independent health_port, local runtime on 9088 and fast_https_bin")
	}
	if c.ManagerScope != "system" && c.ManagerScope != "user" {
		return fmt.Errorf("manager_scope must be system or user")
	}
	if strings.TrimSpace(c.MonitorDir) == "" || strings.TrimSpace(c.StateDir) == "" {
		return fmt.Errorf("monitor_dir and state_dir must not be empty")
	}
	if c.ApprovalTTLSeconds < 0 || int64(c.ApprovalTTLSeconds) > int64((1<<63-1)/time.Second) {
		return fmt.Errorf("approval_ttl_seconds is outside the supported duration range")
	}
	if c.CertWarnDays < 1 {
		return fmt.Errorf("cert_warn_days must be at least 1")
	}
	u, err := url.Parse(c.RuntimeURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid runtime_url %q", c.RuntimeURL)
	}
	return nil
}

// 仅刷新自动化权限。目录、托管对象、模型和通知通道仍由进程启动参数决定。
func (cfg Config) automationConfig() (Config, error) {
	if cfg.configPath == "" {
		return cfg, nil
	}
	fresh, err := LoadConfig(cfg.configPath)
	if err != nil {
		return Config{}, err
	}
	if !cfg.desktopSession && cfg.RuntimeURL == localRuntime {
		cfg.AutoRestartHang, cfg.HealthPort = fresh.AutoRestartHang, fresh.HealthPort
	}
	cfg.EmergencyPaused = fresh.EmergencyPaused
	if !cfg.desktopSession {
		cfg.AutoRateLimit, cfg.AutoRevokeRateLimit = fresh.AutoRateLimit, fresh.AutoRevokeRateLimit
	} else {
		cfg.AutoRateLimit, cfg.AutoRevokeRateLimit = false, false
		cfg.AllowManualAdjustment = false
	}
	cfg.AutoRateMin, cfg.AutoRateMax = fresh.AutoRateMin, fresh.AutoRateMax
	cfg.AutoMaxDurationSecs, cfg.AutoCooldownSecs, cfg.AutoMaxExecPerHour = fresh.AutoMaxDurationSecs, fresh.AutoCooldownSecs, fresh.AutoMaxExecPerHour
	return cfg, nil
}
