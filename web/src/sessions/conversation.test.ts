import { describe, expect, it } from 'vitest';

import type { CurrentRun, WireRecord } from '../api/types';
import { rec } from '../test/harness';
import { conversation, duration, outcomeLine, SUMMARIZED, type Approved, type Entry } from './conversation';
import { resultHead, toolBadge, toolLabel } from './toolCalls';

const agent = (seq: number, type: string, data: unknown, run = 'run_1') => rec(seq, type, data, { run });
const said = (seq: number, text: string, who = 'alex') => rec(seq, 'message', { text }, { actor: `human:${who}` });
const turn = (seq: number, assistantText: string, toolCalls: unknown[] = [], run = 'run_1') =>
  agent(seq, 'llm_turn', { model: 'm', inputTokens: 1, outputTokens: 1, assistantText, toolCalls }, run);
const call = (id: string, name: string, args: unknown = {}) => ({ id, name, arguments: args });
const result = (seq: number, callId: string, outcome = 'Ok', over: object = {}) => agent(seq, 'tool_result', { callId, outcome, bytes: 321, content: 'ok', ...over });
const ended = (seq: number, outcome: string, reason: string, run = 'run_1') => agent(seq, 'run_ended', { outcome, reason }, run);

const fold = (records: WireRecord[], currentRun?: Partial<CurrentRun>, followUpPending = false) =>
  conversation({
    records,
    summary: { followUpPending, ...(currentRun ? { currentRun: { id: 'run_1', state: 'Running', attempt: 1, queuedBy: 'Human', queuedAt: '', firstClaimSeq: 1, ...currentRun } } : {}) },
    me: 'alex',
  });

const kinds = (entries: Entry[]) => entries.map((e) => e.kind);
const only = <K extends Entry['kind']>(entries: Entry[], kind: K) => entries.filter((e): e is Extract<Entry, { kind: K }> => e.kind === kind);

/* sessions: the trigger that started it, then Kaddie's tool calls, folded once the run has ended. */
function checkout(): WireRecord[] {
  return [
    rec(1, 'session_started', { source: 'Trigger' }),
    rec(2, 'signal', { trigger: 'pod-restarts', object: { apiGroup: 'apps', kind: 'Deployment', namespace: 'payments', name: 'checkout' }, goal: 'Find out why.' }),
    agent(3, 'run_queued', {}),
    agent(4, 'run_claimed', {}),
    turn(5, '', [call('c1', 'get_resource', { kind: 'Pod', namespace: 'payments', name: 'checkout-c9fvh' }), call('c2', 'get_pod_logs', { namespace: 'payments', pod: 'checkout-c9fvh' })]),
    agent(6, 'tool_call', { callId: 'c1' }),
    result(7, 'c1', 'Ok', { content: 'reason: OOMKilled' }),
    result(8, 'c2'),
    turn(9, 'The pod is stopped for memory.', [call('c3', 'get_resource', { kind: 'Deployment', namespace: 'payments', name: 'checkout' })]),
    result(10, 'c3'),
    agent(11, 'case_file', { document: {} }),
    turn(12, '', [call('c4', 'propose', { requests: [{}] })]),
    result(13, 'c4'),
    agent(14, 'proposal_created', { name: 'checkout-memory' }),
    turn(15, 'Raise the limit.'),
    ended(16, 'Completed', 'Done'),
  ];
}

describe('the pull request of an approved change', () => {
  const at = (seconds: number) => new Date(Date.parse('2026-12-01T10:00:00Z') + seconds * 1000).toISOString();
  const records = [
    said(1, 'Raise the limit.'),
    agent(2, 'proposal_created', { name: 'p', uid: 'u' }),
    turn(3, '', [call('c1', 'get_resource')]),
    turn(4, 'Done.'),
    said(5, 'Thanks.'),
  ].map((r) => ({ ...r, ts: at(r.seq * 10) }));
  const drawn = (approved: Map<string, Approved>, currentRun?: CurrentRun) =>
    kinds(
      conversation({
        records,
        summary: { followUpPending: false, ...(currentRun ? { currentRun } : {}) },
        me: 'alex',
        approved,
      }),
    ).join(' ');

  it.each<[string, Approved, string]>([
    ['before the first record that is later', { uid: 'u', at: at(45) }, 'message change work kaddie pr message'],
    ['after a record of the same time', { uid: 'u', at: at(40) }, 'message change work kaddie pr message'],
    ['never above its change', { uid: 'u', at: at(0) }, 'message change pr work kaddie message'],
    ['at the end when nothing is later', { uid: 'u', at: at(99) }, 'message change work kaddie message pr'],
    ['at the end without a time', { uid: 'u', at: undefined }, 'message change work kaddie message pr'],
    ['not for another change of that name', { uid: 'other', at: at(45) }, 'message change work kaddie message'],
  ])('is drawn %s', (_, approval, order) => {
    expect(drawn(new Map([['p', approval]]))).toBe(order);
  });

  it('is drawn above the line of a run that is working', () => {
    expect(drawn(new Map([['p', { uid: 'u', at: at(99) }]]), { id: 'run_2', state: 'Running', attempt: 1, queuedBy: 'Human', queuedAt: '', firstClaimSeq: 6 })).toMatch(/pr live$/);
  });
});

describe('conversation', () => {
  it('draws the trigger, folded work, text and the change, and nothing for a run that just finished', () => {
    const entries = fold(checkout());
    expect(kinds(entries)).toEqual(['trigger', 'work', 'kaddie', 'work', 'change', 'kaddie']);
    expect(entries[0]).toMatchObject({ trigger: 'pod-restarts', object: { kind: 'Deployment', namespace: 'payments', name: 'checkout' }, goal: 'Find out why.' });
    expect(only(entries, 'work').map((w) => [w.label, w.live])).toEqual([
      ['2 tool calls', false],
      ['2 tool calls', false],
    ]);
    expect(entries[4]).toMatchObject({ name: 'checkout-memory' });
  });

  it('opens a group into its calls, each with what was sent and what came back', () => {
    const [first] = only(fold(checkout()), 'work');
    expect(first?.calls.map((c) => c.label)).toEqual(['Read Pod payments/checkout-c9fvh', 'Read the log of pod payments/checkout-c9fvh']);
    const [get] = first?.calls ?? [];
    expect(get?.name).toBe('get_resource');
    expect(JSON.parse(get?.args ?? '')).toEqual({ kind: 'Pod', namespace: 'payments', name: 'checkout-c9fvh' });
    expect(get?.result).toMatchObject({ state: 'ok', size: '321 B', output: 'reason: OOMKilled', cut: null });
  });

  it('keeps the calls of consecutive turns in one group until Kaddie says something', () => {
    const entries = fold([turn(1, '', [call('a', 'get_protections')]), turn(2, '', [call('b', 'search_tools')]), turn(3, 'Done.')]);
    expect(kinds(entries)).toEqual(['work', 'kaddie']);
    expect(only(entries, 'work')[0]?.calls).toHaveLength(2);
  });

  it('keeps a group together across a compaction that only cleared', () => {
    const entries = fold([
      turn(1, '', [call('a', 'get_protections')]),
      agent(2, 'compaction', { kind: 'Cleared' }),
      turn(3, '', [call('b', 'get_protections')]),
      agent(4, 'compaction', { kind: 'Summarized' }),
    ]);
    expect(kinds(entries)).toEqual(['work', 'summarized']);
    expect(SUMMARIZED).toBe('Kaddie summed up the conversation so far to make room. Everything above is still here for you to read.');
  });

  it('works on a window that starts in the middle: a result without its call is not drawn', () => {
    const entries = fold([result(400, 'gone'), turn(401, 'Still here.'), turn(402, '', [call('x', 'update_case_file')])]);
    expect(kinds(entries)).toEqual(['kaddie', 'work']);
    expect(only(entries, 'work')[0]?.calls[0].result).toEqual({ state: 'running' });
  });

  it('draws the run in flight: the call running, the open group, and no more than that', () => {
    const entries = fold([turn(1, '', [call('a', 'get_resource', { kind: 'Pod', name: 'w' })])], {});
    const [work] = only(entries, 'work');
    expect(work?.live).toBe(true);
    expect(toolBadge(work?.calls[0].result ?? { state: 'running' })).toBe('Running');
    expect(entries.at(-1)).toMatchObject({ kind: 'live', text: 'Kaddie is working', followUp: null });
  });

  it('says a queued run is queued, and that a message sent during a run is kept', () => {
    expect(fold([], { state: 'Queued' }).at(-1)).toMatchObject({ text: 'Queued. Kaddie starts when a runner is free.' });
    const entries = fold([said(1, 'also check the other one')], {}, true);
    expect(only(entries, 'message')).toHaveLength(1);
    expect(entries.at(-1)).toMatchObject({ followUp: 'Kaddie will read your last message when this run ends.' });
  });

  it('tells your messages from a colleague’s', () => {
    expect(only(fold([said(1, 'mine'), said(2, 'theirs', 'sam@example.com')]), 'message').map((m) => [m.sender, m.mine])).toEqual([
      ['alex', true],
      ['sam@example.com', false],
    ]);
  });

  it('counts the failed and refused calls of a group and shows why', () => {
    const calls = ['a', 'b', 'c', 'd', 'e'].map((id) => call(id, 'get_events', { kind: 'Node', name: 'n1' }));
    const entries = fold([turn(1, '', calls), ...['a', 'b', 'c', 'd'].map((id, i) => result(2 + i, id)), result(6, 'e', 'Refused', { error: 'not in the agent scope', content: undefined })]);
    const [work] = only(entries, 'work');
    expect(work?.label).toBe('5 tool calls, 1 failed or refused');
    const refused = work?.calls[4]?.result;
    expect(refused).toMatchObject({ state: 'failed', outcome: 'Refused', output: 'not in the agent scope' });
    if (refused?.state !== 'failed') throw new Error('not failed');
    expect([toolBadge(refused), resultHead(refused)]).toEqual(['Refused', 'Refused']);
  });

  it('says when a result was cut, and when it is empty', () => {
    const [work] = only(fold([turn(1, '', [call('a', 'get_protections')]), result(2, 'a', 'Ok', { content: '', bytes: 64000, truncated: true, omittedBytes: 12500 })]), 'work');
    const r = work?.calls[0].result;
    expect(r).toMatchObject({ output: '(empty)', size: '64 kB', cut: 'Cut short. 13 kB left out.' });
    if (r?.state !== 'ok') throw new Error('not ok');
    expect(resultHead(r)).toBe('Ok, 64 kB');
  });

  it('says why a run stopped, with the limit of the same run', () => {
    const entries = fold([agent(1, 'budget_hit', { budget: 'maxToolCalls', limit: 50 }), ended(2, 'Completed', 'MaxToolCalls')]);
    expect(only(entries, 'ended')[0]).toMatchObject({ outcome: 'Completed', text: 'Kaddie stopped at the limit of 50 tool calls for one run. Send a message to carry on.' });
  });

  it.each([
    ['Failed', 'ProviderError', 'This run failed: the model provider returned an error. Send a message to try again.'],
    ['Failed', 'ResumeLimit', 'This run was interrupted 3 times and was given up. Send a message to try again.'],
    ['Aborted', 'Halted', 'This run was stopped by the kill switch.'],
    ['Completed', 'MaxInputTokens', 'Kaddie stopped at the limit of input tokens for one run. Send a message to carry on.'],
    ['Failed', 'SomethingNew', 'This run ended: SomethingNew. Send a message to try again.'],
    ['Completed', 'constructor', 'This run ended: constructor. Send a message to carry on.'],
  ])('ends a %s run for %s', (outcome, reason, text) => {
    expect(only(fold([ended(1, outcome, reason)]), 'ended')[0]?.text).toBe(text);
  });

  it('ends with the time of the next check while the session waits, and says nothing else of the wait', () => {
    const records = [turn(1, 'Rolling out.', [call('w', 'wait', { minutes: 5, reason: 'the rollout' })]), result(2, 'w'), ended(3, 'Completed', 'Waiting')];
    const lastRun = { id: 'run_1', outcome: 'Completed' as const, reason: 'Waiting', endedAt: '2026-12-01T10:00:00.000Z', summary: '', wakeAt: '2026-12-01T10:05:00.000Z' };
    const entries = conversation({ records, summary: { followUpPending: false, lastRun }, me: 'alex' });
    expect(kinds(entries)).toEqual(['kaddie', 'work', 'waiting']);
    expect(entries.at(-1)).toMatchObject({ until: lastRun.wakeAt });

    const currentRun: CurrentRun = { id: 'run_2', state: 'Queued', attempt: 1, queuedBy: 'Trigger', queuedAt: '', firstClaimSeq: 0 };
    expect(kinds(conversation({ records, summary: { followUpPending: false, lastRun, currentRun }, me: 'alex' }))).toEqual(['kaddie', 'work', 'live']);
  });

  it('writes the wall clock limit, which the record gives in seconds, and does without a limit outside the window', () => {
    expect([duration(1200), duration(5400), duration(90)]).toEqual(['20m', '1h30m', '1m30s']);
    const entries = fold([agent(1, 'budget_hit', { budget: 'wallClock', limit: 1200 }), ended(2, 'Completed', 'WallClock'), ended(3, 'Completed', 'MaxTurns', 'run_2')]);
    expect(only(entries, 'ended').map((e) => e.text)).toEqual([
      'Kaddie stopped at the time limit for one run (20m). Send a message to carry on.',
      'Kaddie stopped at the limit of model turns for one run. Send a message to carry on.',
    ]);
  });

  it('draws a proposal outcome as one line naming the change', () => {
    const signal = (outcome: string) => rec(1, 'signal', { trigger: 'proposal-outcome', object: { kind: 'SREProposal', namespace: 'kaddie-system', name: 'checkout-memory' }, proposal: { type: 'Api', outcome } });
    const [applied] = only(fold([signal('Executed')]), 'outcome');
    if (!applied) throw new Error('no outcome');
    expect(applied.icon).toBe('check');
    const line = outcomeLine(applied, 'Change the memory limit of checkout');
    expect(`${line.lead}${line.change.text}${line.tail}`).toBe('Applied: “Change the memory limit of checkout”. Kaddie was told.');
    expect(outcomeLine(applied, null).change).toEqual({ code: true, text: 'checkout-memory' });
    expect(['Failed', 'PartiallyExecuted', 'Dismissed', 'Merged', 'Closed', 'PushFailed', 'RenderFailed', 'Later'].map((o) => only(fold([signal(o)]), 'outcome')[0])).toMatchObject([
      { verb: 'Failed', icon: 'bad' },
      { verb: 'Partly applied', icon: 'bad' },
      { verb: 'Dismissed', icon: 'close' },
      { verb: 'Merged', icon: 'check' },
      { verb: 'Pull request closed', icon: 'close' },
      { verb: 'Pull request not opened', icon: 'bad' },
      { verb: 'Couldn’t be rendered', icon: 'bad' },
      { verb: 'Later', icon: 'bad' },
    ]);
  });

  it('keeps a trigger fire that names no object', () => {
    expect(only(fold([rec(1, 'signal', { trigger: 'nightly', goal: 'Sweep.' })]), 'trigger')[0]).toMatchObject({ object: null, goal: 'Sweep.' });
  });

  it('ignores record types it does not draw', () => {
    expect(fold([rec(1, 'session_started', {}), agent(2, 'context_assembled', {}), agent(3, 'run_resumed', {}), agent(4, 'mystery', {}), agent(5, 'proposal_update', {})])).toEqual([]);
  });
});

const readPatch = (resource: string) => ({
  verb: 'patch',
  resource: 'clusterroles',
  name: 'kaddie-agent-read',
  body: JSON.stringify([{ op: 'add', path: '/rules/-', value: { apiGroups: ['policy'], resources: [resource], verbs: ['get', 'list', 'watch'] } }]),
});
const configPatch = (ops: unknown[]) => ({ verb: 'patch', resource: 'sreconfigs', name: 'default', body: JSON.stringify(ops) });

describe('tool call lines', () => {
  it.each([
    ['list_resources', { kind: 'storageclasses' }, 'Listed storageclasses in every namespace'],
    ['list_resources', { kind: 'pods', namespace: 'data' }, 'Listed pods in data'],
    ['get_metrics', { kind: 'Node' }, 'Read node usage'],
    ['get_metrics', { kind: 'Pod', namespace: 'orders' }, 'Read pod usage in orders'],
    ['get_topology', { namespace: 'orders' }, 'Read the workload tree of orders'],
    ['describe_type', { kind: 'Certificate' }, 'Read the schema of Certificate'],
    ['list_api_resources', {}, 'Listed the API types and which ones Kaddie can read'],
    ['propose', { requests: [{}, {}] }, 'Drafted a change with 2 requests'],
    ['propose', { requests: [readPatch('poddisruptionbudgets'), readPatch('leases')] }, 'Asked to read poddisruptionbudgets, leases'],
    ['propose', { requests: [readPatch('leases'), {}] }, 'Drafted a change with 2 requests'],
    ['propose', { requests: [configPatch([{ op: 'add', path: '/spec/repositories/-', value: { name: 'config' } }])] }, 'Drafted the registration of config'],
    [
      'propose',
      { requests: [configPatch([{ op: 'test', path: '/spec/repositories/0/name', value: 'config' }, { op: 'replace', path: '/spec/repositories/0/deployPaths', value: [] }])] },
      'Drafted the deploy paths of config',
    ],
    ['propose', { requests: [configPatch([{ op: 'replace', path: '/spec/mode', value: 'Halted' }])] }, 'Drafted a change with 1 request'],
    ['propose_read', { resource: 'poddisruptionbudgets' }, 'Asked to read poddisruptionbudgets'],
    ['get_proposal', { name: 'p-1' }, 'Read the outcome of the change p-1'],
    ['recall_records', {}, 'Read back earlier records of this session'],
    ['list_repositories', {}, 'Listed the registered repositories'],
    ['git__list_repo_files', { repository: 'config', path: 'apps/api' }, 'Listed the files under apps/api in config'],
    ['git__list_repo_files', { repository: 'config', path: '' }, 'Listed the files in config'],
    ['git__read_repo_file', { repository: 'config', path: 'apps/api/values.yaml' }, 'Read apps/api/values.yaml in config'],
    ['propose_git', { repository: 'config', edits: [{}, {}] }, 'Drafted edits to 2 files in config'],
    ['wait', { minutes: 5, reason: 'the rollout' }, 'Set a wait of 5 minutes'],
    ['wait', { reason: 'the rollout' }, 'Set a wait'],
  ])('%s reads as %j', (name, args, label) => {
    expect(toolLabel(name, args)).toBe(label);
  });

  it('shows the recorded name of an unknown tool, or of arguments that do not fit', () => {
    expect([toolLabel('grafana.query_loki_logs', {}), toolLabel('get_resource', 'not json'), toolLabel('propose', {}), toolLabel('toString', {})]).toEqual([
      'grafana.query_loki_logs',
      'get_resource',
      'propose',
      'toString',
    ]);
  });
});
