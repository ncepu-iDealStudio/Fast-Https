export interface AgentSample {
  agent_status?: string;
  monitor_status?: string;
  collection?: string;
  sampled_at?: string;
  interval_ms?: number;
  triage?: { classification: string };
  recovery?: { decision?: string; reason?: string };
  process?: { cpu_cores?: number; memory_bytes?: number };
  system?: { cpu_busy_ratio?: number; memory?: { used_ratio?: number } };
  tuning?: {
    status: string;
    reason: string;
    proposal?: { target: string; scope: string; current: number; proposed: number; unit: string; risk: string; rollback: string };
  };
}

export type Field = 'cpu_cores' | 'memory_bytes' | 'cpu_busy_ratio' | 'memory_used_ratio';
export type Point = Partial<Record<Field, number>> & {
  segment: number;
  sampled_at: string;
  gap_before?: boolean;
};

export function observationState(s: AgentSample | null): string {
  if (!s || s.monitor_status === 'unknown') return 'missing';
  if (s.monitor_status === 'stale') return 'stale';
  if (s.agent_status !== 'online') return 'offline';
  const c = s.triage?.classification;
  if (c === 'planned_stop') return 'maintenance';
  const r = s.recovery;
  if (r?.reason === 'cooldown') return 'cooldown';
  if (r?.decision === 'recovered') return 'recovered';
  if (c === 'recovering' || r?.reason === 'restart_requested' || r?.reason === 'restart_claimed') return 'recovering';
  if (s.collection !== 'ok') return 'unreachable';
  if (s.tuning?.status === 'review') return 'review';
  return 'fresh';
}

// 横轴按采样顺序排列，空白和跨段不连线。
export function seriesPath(points: Point[], field: Field): string {
  const values = points.map(p => p[field]).filter((v): v is number => Number.isFinite(v));
  if (values.length < 2) return '';
  const peak = field.endsWith('_ratio') ? 1 : Math.max(...values, 0.001);
  return points.map((p, i) => {
    const v = p[field];
    if (v == null || !Number.isFinite(v)) return '';
    const prev = points[i - 1];
    const linked = prev && prev.segment === p.segment && !p.gap_before && Number.isFinite(prev[field]);
    const x = 140 * i / (points.length - 1);
    const y = 31 - (v / peak) * 28;
    return (linked ? 'L' : 'M') + x.toFixed(1) + ' ' + y.toFixed(1);
  }).join(' ');
}
