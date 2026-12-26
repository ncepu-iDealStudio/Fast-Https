import {test} from 'node:test';
import assert from 'node:assert/strict';
import { seriesPath, observationState } from '../src/views/monitor/composables/agentResources.ts';

test('split lines on gaps, instance changes and missing readings, preserve zero', () => {
  const points = [
    {segment:1, cpu_cores:0}, {segment:1, cpu_cores:1},
    {segment:1, gap_before:true, cpu_cores:1}, {segment:2, cpu_cores:2},
    {segment:2}, {segment:2, cpu_cores:1}
  ];
  const d = seriesPath(points, 'cpu_cores');
  assert.equal(d.match(/M/g)?.length,4);
  assert.equal(d.match(/L/g)?.length,1);
  assert.doesNotMatch(d, /NaN|Infinity/);
  assert.equal(seriesPath([{}], 'cpu_cores'), '');
});

test('separate missing, maintenance, stale, cooling down and confirmed recovery', () => {
  const fresh = {agent_status:'online',monitor_status:'fresh',collection:'ok'};
  assert.equal(observationState(null),'missing');
  assert.equal(observationState({...fresh,monitor_status:'stale'}),'stale');
  assert.equal(observationState({...fresh,triage:{classification:'planned_stop'}}),'maintenance');
  assert.equal(observationState({...fresh,recovery:{reason:'cooldown'}}),'cooldown');
  assert.equal(observationState({...fresh,triage:{classification:'recovering'}}),'recovering');
  assert.equal(observationState({...fresh,recovery:{decision:'recovered'}}),'recovered');
});
