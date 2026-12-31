import { describe, expect, it } from 'vitest';

import type { SessionSummary } from '../api/types';
import { rec, summary } from '../test/harness';
import { deletion, details, NO_CASE_FILE } from './details';
import { serverFilters, sessionHeader, sessionList, type ListInput } from './list';

const NOW = new Date(2026, 11, 26, 14, 20).getTime();
const ago = (minutes: number) => new Date(NOW - minutes * 60_000).toISOString();

const session = (id: string, minutes: number, over: Partial<SessionSummary> = {}): SessionSummary =>
  summary({ id, title: id, createdAt: ago(minutes + 2), lastActivityAt: ago(minutes), source: 'Trigger', trigger: 'pod-restarts', namespaces: ['payments'], ...over });

const mine = { source: 'Human', requestedBy: 'alex' } as const;

const sessions = [
  session('old', 11_590),
  session('checkout', 6, { proposals: ['checkout-memory'] }),
  session('kafka slower to restart', 203, { ...mine, namespaces: ['data'], lastRun: { id: 'r', outcome: 'Failed', reason: 'ProviderError', endedAt: ago(203), summary: '' } }),
  session('archive', 3, { currentRun: { id: 'r', state: 'Running', attempt: 1, queuedBy: 'Trigger', queuedAt: ago(3), firstClaimSeq: 1 } }),
  session('requests', 1295, { ...mine, namespaces: [] }),
  session('fraud', 105, { source: 'Human', requestedBy: 'sam@example.com' }),
];

const list = (over: Partial<ListInput> = {}) =>
  sessionList({ sessions, more: false, filter: 'all', namespaces: [], query: '', me: 'alex', openChanges: new Map([['checkout-memory', 'api']]), now: NOW, ...over });
const ids = (l: ReturnType<typeof list>) => l.groups.flatMap((g) => g.rows.map((r) => r.id));
const rowOf = (l: ReturnType<typeof list>, id: string) => l.groups.flatMap((g) => g.rows).find((r) => r.id === id);

describe('the list of sessions', () => {
  it('lists every session by day, newest activity first, and says when that is all', () => {
    const l = list();
    expect(l.groups.map((g) => g.day)).toEqual(['Today', 'Yesterday', 'Earlier']);
    expect(ids(l)).toEqual(['archive', 'checkout', 'fraud', 'kafka slower to restart', 'requests', 'old']);
    expect(l).toMatchObject({ scope: null, empty: null, end: 'That’s every session you can see.' });
    expect(list({ more: true }).end).toBeNull();
  });

  it('says who started each one, when, and how it is doing', () => {
    const l = list();
    expect(rowOf(l, 'checkout')).toMatchObject({ startedBy: { kind: 'trigger' }, time: { text: '6 min ago' }, run: null, toReview: '1 change to review' });
    expect(rowOf(l, 'archive')).toMatchObject({ run: 'Working' });
    expect(rowOf(l, 'kafka slower to restart')).toMatchObject({ startedBy: { kind: 'person', name: 'You' }, time: { text: '3 hours ago' }, run: 'Run failed' });
    expect(rowOf(l, 'fraud')).toMatchObject({ startedBy: { name: 'sam@example.com' } });
    expect(rowOf(l, 'requests')?.time.text).toBe('16:45');
    expect(rowOf(l, 'old')?.time.text).toMatch(/^Fri,? 18 Dec, 13:10$/);
  });

  it('says a queued run is queued and an aborted one stopped', () => {
    const l = list({
      sessions: [
        session('q', 1, { currentRun: { id: 'r', state: 'Queued', attempt: 1, queuedBy: 'Human', queuedAt: ago(1), firstClaimSeq: 0 } }),
        session('a', 2, { lastRun: { id: 'r', outcome: 'Aborted', reason: 'Halted', endedAt: ago(2), summary: '' } }),
      ],
    });
    expect(l.groups[0]?.rows.map((r) => r.run)).toEqual(['Queued', 'Stopped']);
  });

  it('keeps under Yours what you started and under Triggers what a trigger started', () => {
    expect(ids(list({ filter: 'mine' }))).toEqual(['kafka slower to restart', 'requests']);
    expect(ids(list({ filter: 'trig' }))).toEqual(['archive', 'checkout', 'old']);
    expect(serverFilters('all', 'alex')).toEqual({});
    expect(serverFilters('mine', 'alex')).toEqual({ source: 'Human', requestedBy: 'alex' });
    expect(serverFilters('trig', 'alex')).toEqual({ source: 'Trigger' });
  });

  it('narrows by title, whatever its case, and says when nothing matches', () => {
    expect(ids(list({ query: ' KAFKA SLOWER ' }))).toEqual(['kafka slower to restart']);
    expect(list({ query: 'zzz' }).empty).toBe('No session has “zzz” in its title.');
    /* With pages still unread, no session is said to be missing: one of them may hold it. */
    expect(list({ query: 'zzz', more: true }).empty).toBeNull();
    expect(list({ namespaces: ['no-such-namespace'], more: true }).empty).toBeNull();
    expect(list({ sessions: [], filter: 'mine' }).empty).toBe('You haven’t started a session yet.');
    expect(list({ sessions: [] }).empty).toBe('No sessions here yet.');
  });

  it('follows the namespace choice, and says so', () => {
    const l = list({ namespaces: ['payments'] });
    /* A session that touched no namespace always stays. */
    expect(ids(l)).toEqual(['archive', 'checkout', 'fraud', 'requests', 'old']);
    expect(l.scope).toEqual({ kind: 'names', names: ['payments'] });
    expect(list({ namespaces: ['payments', 'data', 'orders'] }).scope).toEqual({ kind: 'count', text: 'Only 3 namespaces' });
  });
});

describe('the header of a session', () => {
  it('names the trigger or the person, and when', () => {
    expect(sessionHeader(session('pod-restarts: Deployment/payments/checkout', 10), 'alex', NOW)).toMatchObject({
      title: 'pod-restarts: Deployment/payments/checkout',
      startedBy: { kind: 'trigger', trigger: 'pod-restarts' },
      created: { text: '12 min ago' },
    });
    expect(sessionHeader(session('s', 105, { source: 'Human', requestedBy: 'sam@example.com' }), 'alex', NOW).startedBy).toEqual({ kind: 'person', name: 'sam@example.com' });
    expect(sessionHeader(session('s', 0, mine), 'alex', NOW)).toMatchObject({ startedBy: { name: 'you' }, created: { text: '2 min ago' } });
    expect(sessionHeader(session('s', 11_590), 'alex', NOW).created?.text).toMatch(/^Fri,? 18 Dec,? (at )?13:08$/);
  });
});

describe('Details', () => {
  const records = [
    rec(1, 'message', { text: 'why' }, { actor: 'human:alex' }),
    rec(2, 'llm_turn', { model: 'claude-a', inputTokens: 6000, outputTokens: 100, toolCalls: [] }),
    rec(3, 'tool_call', { callId: 'a' }),
    rec(4, 'case_file', { document: { findings: [{ text: 'old' }] } }),
    rec(5, 'case_file', {
      document: {
        findings: [{ text: 'OOMKilled 6 times' }],
        hypotheses: [
          { text: 'memory', status: 'Confirmed' },
          { text: 'bad image', status: 'Rejected' },
          { text: 'dns', status: 'Open' },
        ],
        openQuestions: ['why now?'],
        nextSteps: ['watch it'],
      },
    }),
    rec(6, 'message', { text: 'and?' }, { actor: 'human:sam@example.com' }),
    rec(7, 'llm_turn', { model: 'claude-b', inputTokens: 7000, outputTokens: 50, toolCalls: [] }),
  ];
  const s = summary({
    counts: { runs: 2, proposals: 1, records: 40, bytes: 0 },
    proposals: ['checkout-memory'],
    objects: Array.from({ length: 15 }, (_, i) => ({ apiGroup: '', kind: 'Pod', namespace: 'p', name: `pod-${i}` })),
  });

  it('shows the newest case file, the objects read and what was used', () => {
    const d = details(records, s, 'alex');
    expect(d.caseFile).toMatchObject({ findings: ['OOMKilled 6 times'], openQuestions: ['why now?'], nextSteps: ['watch it'] });
    expect(d.caseFile?.hypotheses.map((h) => [h.word, h.icon])).toEqual([
      ['Confirmed', 'check'],
      ['Ruled out', 'close'],
      ['Open', 'question'],
    ]);
    expect(d.changes).toEqual(['checkout-memory']);
    expect(d.objects).toHaveLength(12);
    expect(d.moreObjects).toBe('And 3 more');
    expect(Object.fromEntries(d.usage.map((u) => [u.label, u.value]))).toEqual({
      People: 'you, sam@example.com',
      Runs: '2',
      'Model turns': '2',
      'Tool calls': '1',
      'Tokens read': '13,000',
      'Tokens written': '150',
      Model: 'claude-b',
      Records: '40',
    });
  });

  it('says there may be more still when the server cut the list of objects', () => {
    const objects = Array.from({ length: 200 }, (_, i) => ({ apiGroup: '', kind: 'Pod', namespace: 'p', name: `pod-${i}` }));
    expect(details([], summary({ objects }), 'alex').moreObjects).toBe('And 188 more');
    expect(details([], summary({ objects, objectsTruncated: true }), 'alex').moreObjects).toBe('And at least 189 more');
  });

  it('says so when Kaddie wrote no case file and nobody wrote', () => {
    const d = details([], summary({ objects: [] }), 'alex');
    expect(d.caseFile).toBeNull();
    expect(NO_CASE_FILE).toBe('Kaddie has not written a case file in this session.');
    expect(d.moreObjects).toBeNull();
    expect(d.usage.filter((u) => u.label === 'People' || u.label === 'Model').map((u) => u.value)).toEqual(['Nobody has written here', 'None yet']);
  });

  it('holds a delete back while a change is open', () => {
    expect(deletion([])).toEqual({ allowed: true, why: null });
    expect(deletion(['api'])).toEqual({ allowed: false, why: 'Apply or dismiss its open change first.' });
    expect(deletion(['api', 'review']).why).toBe('Apply or dismiss its open changes first.');
    expect(deletion(['rendering', 'review']).why).toBe('Dismiss its open changes first.');
    expect(deletion(['open', 'review']).why).toBe('Dismiss its open change first.');
  });
});
