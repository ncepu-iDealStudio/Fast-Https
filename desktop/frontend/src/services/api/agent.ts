import { service } from './base';

export type AgentAction = 'inspect' | 'preview' | 'enable' | 'start' | 'stop' | 'restart' | 'save';

export interface AgentPanel {
  Server: string; Monitor: string; Agent: string; Problem: string;
  Base: string; MonitorDir: string; StateDir: string; Revision: string;
  ServerPID: number; AgentPID: number; MonitorPID: number;
  IntervalMS: number; EffectiveMS: number; NextMS: number; StorageBytes: number;
  Auto: boolean; NextAuto: boolean; Ready: boolean; Verified: boolean; Configured: boolean;
  Model: boolean; Alerts: boolean; Recovery: boolean;
  LastSample: string; LastCollect: string; Heartbeat: string; Collection: string;
}

export function agentControl(action: AgentAction, seconds = 0, auto = false, revision = '') {
  return service.AgentControl(action, seconds, auto, revision);
}
