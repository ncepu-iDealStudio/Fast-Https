/**
 * 9D 历史趋势分析与模型隐私纯逻辑（不依赖 Vue/DOM，直接在 Node 24 下单元测试）。
 */

export type ReportPreset = '1h' | '6h' | 'today' | '7d';
export type BaselineMode = 'auto' | 'last_week' | 'previous' | 'none';
export type ReportSection = 'traffic' | 'latency' | 'errors' | 'resources' | 'incidents';

export interface PeriodStats {
  since: string;
  until: string;
  samples: number;
  runtime_samples: number;
  gaps: number;
  instance_switches: number;
  coverage_ratio: number;
  qps_mean?: number;
  qps_peak?: number;
  p95_max_ms?: number;
  http_5xx_ratio?: number;
  in_bytes_per_second_mean?: number;
  out_bytes_per_second_mean?: number;
  host_cpu_mean?: number;
  host_mem_mean?: number;
  proc_cpu_mean?: number;
  proc_rss_max?: number;
}

export interface PeriodDeltas {
  qps_delta_ratio?: number;
  p95_delta_ms?: number;
  error_delta_points?: number;
  cpu_delta_points?: number;
}

export interface TrendReport {
  report_id: string;
  request_hash: string;
  created_at: string;
  status: string;
  granularity: string;
  site?: string;
  incident_id?: string;
  timezone?: string;
  baseline_mode: string;
  comparable: boolean;
  incomparable_reason?: string;
  current: PeriodStats;
  baseline?: PeriodStats;
  deltas?: PeriodDeltas;
  rule_findings: {
    classification: string;
    onset_at?: string;
    summary: string;
    reasons: string[];
    missing_evidence: string[];
    checks: string[];
  };
  model_result: {
    status: string;
    provider?: string;
    model?: string;
    possible_causes?: string[];
    missing_evidence?: string[];
    checks?: string[];
    divergence?: string;
  };
  outbound_preview: {
    relative_window: string;
    site_alias?: string;
    included_sections: string[];
    pseudonym_map?: Record<string, string>;
    payload: Record<string, unknown>;
  };
}

export interface ReportSummary {
  report_id: string;
  created_at: string;
  since_at: string;
  until_at: string;
  granularity: string;
  site?: string;
  incident_id?: string;
  status: string;
  model_status: string;
  classification?: string;
}

export type ModelProtocol = 'openai' | 'openai_responses' | 'anthropic' | 'gemini';

export interface ModelSettingsView {
  config_path?: string;
  config_source: string;
  model_disabled: boolean;
  model_analysis: boolean;
  explain_still_active: boolean;
  local_provider_name?: string;
  local_protocol?: ModelProtocol | string;
  local_url?: string;
  local_model?: string;
  local_key_source: string;
  external_provider_name?: string;
  external_protocol?: ModelProtocol | string;
  external_url?: string;
  external_model?: string;
  external_key_source: string;
}

export interface ModelTestResult {
  target: string;
  protocol?: string;
  url?: string;
  model?: string;
  ok: boolean;
  latency_ms: number;
  error?: string;
}

export interface ModelFetchResult {
  protocol: string;
  url: string;
  models: string[];
  latency_ms: number;
}

export interface ModelDetectResult {
  detected: boolean;
  protocol?: ModelProtocol | string;
  models?: string[];
  latency_ms: number;
  error?: string;
}

export interface ProviderPreset {
  id: string;
  name: string;
  protocol: ModelProtocol;
  baseUrl: string;
  sampleModel: string;
}

export const MODEL_PROTOCOLS: readonly { id: ModelProtocol; labelKey: string }[] = [
  { id: 'openai', labelKey: 'agent.model.proto.openai' },
  { id: 'openai_responses', labelKey: 'agent.model.proto.openai_responses' },
  { id: 'anthropic', labelKey: 'agent.model.proto.anthropic' },
  { id: 'gemini', labelKey: 'agent.model.proto.gemini' },
];

export const PROVIDER_PRESETS: readonly ProviderPreset[] = [
  { id: 'ollama', name: 'Ollama', protocol: 'openai', baseUrl: 'http://127.0.0.1:11434/v1', sampleModel: 'qwen2.5:7b' },
  { id: 'lmstudio', name: 'LM Studio', protocol: 'openai', baseUrl: 'http://127.0.0.1:1234/v1', sampleModel: 'local-model' },
  { id: 'openai', name: 'OpenAI', protocol: 'openai_responses', baseUrl: 'https://api.openai.com/v1', sampleModel: 'gpt-5-mini' },
  { id: 'anthropic', name: 'Anthropic', protocol: 'anthropic', baseUrl: 'https://api.anthropic.com/v1', sampleModel: 'claude-sonnet-4-5' },
  { id: 'gemini', name: 'Gemini', protocol: 'gemini', baseUrl: 'https://generativelanguage.googleapis.com/v1beta', sampleModel: 'gemini-2.5-flash' },
  { id: 'deepseek', name: 'DeepSeek', protocol: 'openai', baseUrl: 'https://api.deepseek.com/v1', sampleModel: 'deepseek-chat' },
  { id: 'dashscope', name: 'Qwen (DashScope)', protocol: 'openai', baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1', sampleModel: 'qwen-plus' },
];

export interface ReportRequestOpts {
  stateDir: string;
  preset: ReportPreset;
  baseline: BaselineMode;
  site?: string;
  incidentId?: string;
  sections: readonly ReportSection[];
  timezone?: string;
  preview?: boolean;
  useModel?: boolean;
}

/** 构造 `fast-https agent reports create` 参数：
 * - 单站点报告自动剔除 `resources`（禁止将整机 CPU/内存归因到单一站点）；
 * - 预览模式下绝不传入 `--use-model`。
 */
export function buildReportArgs(opts: ReportRequestOpts): string[] {
  const args = [
    'agent', 'reports', 'create',
    '--state-dir', opts.stateDir,
    '--preset', opts.preset,
    '--baseline', opts.baseline,
  ];
  const site = (opts.site ?? '').trim();
  if (site) args.push('--site', site);
  const inc = (opts.incidentId ?? '').trim();
  if (inc) args.push('--incident-id', inc);
  if (opts.timezone) args.push('--timezone', opts.timezone);
  const filteredSections = opts.sections.filter((s) => !(site && s === 'resources'));
  if (filteredSections.length > 0) {
    args.push('--sections', filteredSections.join(','));
  }
  if (opts.preview) {
    args.push('--preview');
  } else if (opts.useModel) {
    args.push('--use-model');
  }
  return args;
}

export function formatSignedPct(ratio?: number): string {
  if (ratio == null || !Number.isFinite(ratio)) return '—';
  const v = ratio * 100;
  const sign = v > 0 ? '+' : '';
  return `${sign}${v.toFixed(1)}%`;
}

export function formatSignedMs(ms?: number): string {
  if (ms == null || !Number.isFinite(ms)) return '—';
  const sign = ms > 0 ? '+' : '';
  return `${sign}${ms.toFixed(0)} ms`;
}

/** 客户端防泄露复核：检查外发预览 JSON 是否意外包含真实站点域名或事故 ID。 */
export function hasOutboundLeak(payload: Record<string, unknown>, forbidden: readonly string[]): boolean {
  const raw = JSON.stringify(payload).toLowerCase();
  for (const token of forbidden) {
    const clean = token.trim().toLowerCase();
    if (clean.length >= 3 && raw.includes(clean)) return true;
  }
  return false;
}
