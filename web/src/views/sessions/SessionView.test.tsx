import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import axe from 'axe-core';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { SessionSummary, WireRecord } from '../../api/types';
import { formatInt } from '../../format';
import { MODEL_BADGE_TEXT } from '../../components/ModelBadge';
import { escaped } from '../../components/Text';
import { BIG_RESULT, hostileRecords, LITERALS, MODEL_MARKERS, PLANTED_URLS, RLO, TAG_A, ZWSP } from '../../test/corpus';
import {
  apiError,
  basicRecords,
  defaultBackend,
  proposalPath,
  rec,
  renderApp,
  RUN,
  serveSession,
  SESSION_ID,
  sseStream,
  summary,
  ts,
  type FakeBackend,
} from '../../test/harness';

afterEach(() => vi.restoreAllMocks());

const FOLLOW = /^\/api\/sessions\/[^/]+\/follow$/;

function followable(b: FakeBackend) {
  const conns: { s: ReturnType<typeof sseStream>; lastEventId: string | undefined; signal: AbortSignal | undefined }[] = [];
  b.on('GET', FOLLOW, (c) => {
    const s = sseStream(c.signal);
    conns.push({ s, lastEventId: c.headers['last-event-id'], signal: c.signal });
    return s.response;
  });
  return conns;
}

function open(records: WireRecord[], sum: Partial<SessionSummary> = {}, query = '', b: FakeBackend = defaultBackend()) {
  serveSession(b, { summary: summary(sum), records });
  const conns = followable(b);
  const app = renderApp({ path: `/sessions/${SESSION_ID}${query}`, backend: b, reconnectDelay: () => 0 });
  return { ...app, conns, b };
}

async function loaded() {
  await screen.findByRole('heading', { level: 1 });
  await waitFor(() => expect(screen.queryByText('Loading records…')).toBeNull());
}

const transcript = () => screen.getByRole('feed', { name: 'Session transcript' });
const rowSeqs = () => [...transcript().querySelectorAll('article.record')].map((a) => Number(a.getAttribute('data-seq')));
const modelBadgedAncestor = (el: Element) => el.closest('[data-model-generated="true"]');
const msg = (seq: number, text: string) => rec(seq, 'message', { text }, { actor: 'human:alice' });

describe('hostile transcript', () => {
  it('UT14 hostile transcript renders inert: escaped text, visible escapes, no element or request for a planted URL', async () => {
    const b = defaultBackend().on('GET', proposalPath('gone-prop'), apiError(404, 'NotFound', 'no such proposal'));
    const { container, backend } = open(hostileRecords(), { proposals: ['gone-prop'], namespaces: ['prod'] }, '', b);
    await loaded();
    fireEvent.click(screen.getByRole('button', { name: 'Expand all tool calls and summaries' }));
    await screen.findAllByText('Drafted copy');

    expect(container.querySelector('script, img, iframe, object, embed, style, link, video, audio')).toBeNull();
    expect(container.querySelector('[src], [srcset], [data], [action], [onerror], [style]')).toBeNull();
    expect(container.querySelectorAll('form')).toHaveLength(1);
    expect((window as unknown as { __pwned?: unknown }).__pwned).toBeUndefined();
    expect(container.querySelectorAll('div.banner')).toHaveLength(0);
    const hrefs = [...container.querySelectorAll('a')].map((a) => a.getAttribute('href') ?? '');
    expect(hrefs.length).toBeGreaterThan(0);
    for (const h of hrefs) {
      expect(h.startsWith('/')).toBe(true);
      expect(h.startsWith('//')).toBe(false);
      for (const u of PLANTED_URLS) expect(h).not.toContain(u);
      expect(h).not.toContain('evil.example');
    }
    const text = container.textContent ?? '';
    for (const lit of LITERALS) expect(text).toContain(escaped(lit));
    for (const raw of [RLO, ZWSP, TAG_A]) expect(text).not.toContain(raw);
    expect(container.querySelectorAll('.text-escape').length).toBeGreaterThan(10);
    expect(backend.calls.length).toBeGreaterThan(0);
    for (const c of backend.calls) {
      expect(c.path.startsWith('/api/')).toBe(true);
      expect(c.path + c.search.toString()).not.toContain('evil');
    }
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('UT14 a 60 KiB tool result is shown whole, escaped, and only when expanded', async () => {
    open(hostileRecords());
    await loaded();
    expect(screen.queryByText(/RESULT-START/)).toBeNull();
    fireEvent.click(screen.getAllByRole('button', { name: 'Show arguments and result' })[0] as HTMLElement);
    const pre = (await screen.findByText(/RESULT-START/)).closest('pre') as HTMLElement;
    expect(BIG_RESULT.length).toBeGreaterThan(60 * 1024);
    expect(pre.textContent).toBe(escaped(BIG_RESULT));
    expect(pre.textContent?.endsWith('RESULT-END')).toBe(true);
  });

  it('UT14 every field the LLM wrote carries the model-generated badge and tooltip', async () => {
    const b = defaultBackend().on('GET', proposalPath('gone-prop'), apiError(404, 'NotFound', 'no such proposal'));
    const { container } = open(hostileRecords(), { proposals: ['gone-prop'] }, '', b);
    await loaded();
    fireEvent.click(screen.getByRole('button', { name: 'Expand all tool calls and summaries' }));
    await screen.findAllByText('Drafted copy');
    for (const marker of MODEL_MARKERS) {
      const hits = screen.getAllByText(new RegExp(marker));
      expect(hits.length, marker).toBeGreaterThan(0);
      for (const el of hits) {
        const field = modelBadgedAncestor(el);
        expect(field, `${marker} is badged`).not.toBeNull();
        expect(within(field as HTMLElement).getAllByRole('note').some((n) => n.getAttribute('title') === MODEL_BADGE_TEXT)).toBe(true);
      }
    }
    const panel = screen.getByRole('heading', { name: 'Case file' }).closest('section') as HTMLElement;
    expect(panel.textContent).toContain("The agent's own notes. May be wrong.");
    expect(modelBadgedAncestor(container.querySelector('.bubble-human') as HTMLElement)).toBeNull();
  });

  it('UT14 a record with the wrong shape still renders and does not blank the transcript', async () => {
    const bad = rec(4, 'llm_turn', { assistantText: 5, toolCalls: 'nope', inputTokens: 'x', model: null }, { run: RUN });
    open([...basicRecords().slice(0, 3), bad, ...basicRecords().slice(4).map((r) => ({ ...r, seq: r.seq + 1 }))]);
    await loaded();
    expect(rowSeqs()).toEqual([1, 2, 3, 4, 6, 7, 9]);
    expect(within(document.getElementById('rec-4') as HTMLElement).getByRole('note')).toBeTruthy();
  });
});

describe('record types', () => {
  it('renders each record type per ui §6.2, and an unknown type as an opaque record', async () => {
    const b = defaultBackend().on('GET', proposalPath('gone-prop'), apiError(404, 'NotFound', 'no such proposal'));
    open(hostileRecords(), {}, '', b);
    await loaded();
    expect(screen.getByText('mystery_type')).toBeTruthy();
    expect(document.getElementById('rec-15')?.textContent).toContain('opaque record of type mystery_type');
    const art = (seq: number) => document.getElementById(`rec-${seq}`) as HTMLElement;
    expect(art(2).querySelector('.bubble-human')).not.toBeNull();
    expect(art(3).querySelector('.bubble-signal')?.textContent).toContain('webhook-x');
    expect(within(art(3)).getByRole('link', { name: 'deployments prod/web' }).getAttribute('href')).toBe('/resources/apps/v1/deployments/prod/web');
    expect(within(art(3)).getByRole('link', { name: 'inst-1' }).getAttribute('href')).toBe('/triggers/webhook-x?tab=instances');
    expect(art(3).textContent).toContain('Fire2');
    expect(art(6).querySelector('.bubble-model')).not.toBeNull();
    expect(art(7).textContent).toContain('Tool call');
    expect(within(art(7)).getByRole('link', { name: 'Pod prod/web-1' })).toBeTruthy();
    expect(art(7).textContent).toContain('Ok');
    expect(art(7).textContent).toContain(`${formatInt(BIG_RESULT.length)} bytes`);
    expect(document.getElementById('rec-8')).toBeNull();
    expect(art(10).textContent).toContain('as observed at the time');
    expect(art(11).textContent).toContain('Summarised records 6–8');
    expect(art(12).textContent).toContain('Case file updated to version 3');
    expect(art(13).textContent).toContain('Run ended');
    expect(art(14).textContent).toContain('Imported');
  });

  it('shows a tool result that has no call, and a call that has no result', async () => {
    open([
      rec(1, 'session_started', { source: 'Human', requestedBy: 'alice', title: 't' }, { actor: 'kaddie-sessions' }),
      rec(2, 'tool_result', { callId: 'ghost', tool: 'get_events', outcome: 'Interrupted', bytes: 0, error: 'lease lost' }, { run: RUN }),
      rec(3, 'tool_call', { callId: 'c9', tool: 'get_pod_logs', arguments: {}, namespaces: [], clusterWide: true, objects: [] }, { run: RUN }),
    ]);
    await loaded();
    expect(document.getElementById('rec-2')?.textContent).toContain('Interrupted');
    expect(document.getElementById('rec-3')?.textContent).toContain('no result recorded');
    expect(document.getElementById('rec-3')?.textContent).toContain('cluster-wide');
  });

  it('offers a copy link on every record row that holds the session and the record seq and nothing else', async () => {
    open(basicRecords());
    await loaded();
    fireEvent.click(within(document.getElementById('rec-5') as HTMLElement).getByRole('button', { name: 'Copy link to record 5' }));
    await waitFor(() =>
      expect(navigator.clipboard.writeText).toHaveBeenCalledWith(`${window.location.origin}/sessions/${SESSION_ID}?seq=5`),
    );
  });
});

describe('header, runs and the model-saw panel', () => {
  function provenanceSession(): { records: WireRecord[]; sum: Partial<SessionSummary> } {
    const records: WireRecord[] = [
      rec(1, 'session_started', { source: 'Trigger', requestedBy: 'trigger:crashloop', trigger: 'crashloop', triggerInstance: 'inst-1', fire: 3, title: 'crashloop: Pod/prod/web-1' }, { actor: 'kaddie-sessions' }),
      rec(2, 'signal', { trigger: 'crashloop', triggerInstance: 'inst-1', fire: 3, goal: 'find out why', object: { apiVersion: 'v1', resource: 'pods', namespace: 'prod', name: 'web-1' } }, { actor: 'trigger:crashloop' }),
      rec(3, 'run_queued', { attempt: 1, queuedBy: 'Trigger', reason: 'Signal', inputThroughSeq: 2 }, { run: 'run_1', actor: 'kaddie-sessions' }),
      rec(4, 'run_claimed', { attempt: 1, leaseSeconds: 60, leaseTokenHash: 'a' }, { run: 'run_1', actor: 'kaddie-sessions' }),
      rec(5, 'context_assembled', { promptVersion: 'v1', promptHash: 'hash-p1', headerHash: 'hash-h1', caseFileVersion: 0, tailFromSeq: 1, tailToSeq: 2, tokenEstimate: 4200 }, { run: 'run_1' }),
      rec(6, 'llm_turn', { model: 'm', promptVersion: 'v1', promptHash: 'p', inputTokens: 1000, outputTokens: 10, assistantText: 'one', toolCalls: [] }, { run: 'run_1' }),
      rec(7, 'tool_call', { callId: 'a', tool: 'get_resource', arguments: {}, namespaces: ['prod'], clusterWide: false, objects: [] }, { run: 'run_1' }),
      rec(8, 'tool_call', { callId: 'b', tool: 'get_events', arguments: {}, namespaces: ['stage'], clusterWide: false, objects: [] }, { run: 'run_1' }),
      rec(9, 'tool_call', { callId: 'c', tool: 'list_resources', arguments: {}, namespaces: [], clusterWide: true, objects: [] }, { run: 'run_1' }),
      rec(10, 'compaction', { kind: 'Cleared', clearedToolResults: [11, 12, 13], tokensBefore: 5000, tokensAfter: 2000, promptVersion: 'v1' }, { run: 'run_1' }),
      rec(11, 'budget_hit', { budget: 'maxToolCalls', limit: 3 }, { run: 'run_1' }),
      rec(12, 'run_ended', { outcome: 'Failed', reason: 'BudgetExceeded', attempt: 1, summary: 'ran out' }, { run: 'run_1' }),
      rec(13, 'message', { text: 'keep going' }, { actor: 'human:bob' }),
      rec(14, 'run_queued', { attempt: 1, queuedBy: 'Human', reason: 'Message', inputThroughSeq: 13 }, { run: 'run_2', actor: 'kaddie-sessions' }),
      rec(15, 'run_claimed', { attempt: 1, leaseSeconds: 60, leaseTokenHash: 'b' }, { run: 'run_2', actor: 'kaddie-sessions' }),
      rec(16, 'context_assembled', { promptVersion: 'v1', promptHash: 'hash-p2', headerHash: 'hash-h2', caseFileVersion: 2, tailFromSeq: 9, tailToSeq: 13, tokenEstimate: 3100 }, { run: 'run_2' }),
      rec(17, 'compaction', { kind: 'Summarized', coversSeq: [3, 11], tokensBefore: 9000, tokensAfter: 800, summary: 'SUMMARY-TEXT', promptVersion: 'v1' }, { run: 'run_2' }),
      rec(18, 'run_claimed', { attempt: 2, leaseSeconds: 60, leaseTokenHash: 'c' }, { run: 'run_2', actor: 'kaddie-sessions' }),
      rec(19, 'run_resumed', { attempt: 2, reason: 'LeaseLost', resumedFromSeq: 17, reconciledProposals: ['p-1'], reexecutedToolCalls: ['x1'], interruptedToolCalls: ['x2'] }, { run: 'run_2' }),
      rec(20, 'run_ended', { outcome: 'Aborted', reason: 'Halted', attempt: 2, summary: 'stopped' }, { run: 'run_2' }),
    ];
    return {
      records,
      sum: {
        source: 'Trigger',
        requestedBy: 'trigger:crashloop',
        trigger: 'crashloop',
        triggerInstance: 'inst-1',
        fire: 3,
        title: 'crashloop: Pod/prod/web-1',
        participants: ['bob'],
        namespaces: ['prod', 'stage'],
        clusterWide: true,
        lastInputSeq: 13,
        counts: { runs: 2, proposals: 0, records: 20, bytes: 1 },
      },
    };
  }

  it('UT16 renders provenance, namespaces, cluster-wide flag, participants, budget counters, run reasons, resume attempts and what the model saw', async () => {
    const { records, sum } = provenanceSession();
    open(records, sum);
    await loaded();

    const header = document.querySelector('.session-header') as HTMLElement;
    expect(header.textContent).toContain('Started bytrigger:crashloop (Trigger); trigger crashloop, instance inst-1, fire 3');
    expect(header.textContent).toContain('Latest input');
    expect(header.textContent).toContain('message from human:bob');
    expect(header.textContent).toContain('Participantsbob');
    expect(header.textContent).toContain('Namespaces touchedprod, stage · cluster-wide');
    expect(header.textContent).toContain('Cluster-wide.');
    expect(header.textContent).toContain('pods/log cluster-wide');

    const run1 = screen.getByRole('article', { name: 'Run run_1' });
    expect(run1.textContent).toContain('attempt 1');
    expect(run1.textContent).toContain('queued by Trigger (Signal)');
    expect(run1.textContent).toContain('state Failed');
    expect(run1.textContent).toContain('Failed, reason BudgetExceeded');
    expect(run1.textContent).toContain('Turns 1');
    expect(run1.textContent).toContain('Tool calls 3 of 3');
    expect(run1.textContent).toContain('Input tokens 1,000');
    expect(run1.textContent).toContain('Stopped by a budget: maxToolCalls (limit 3)');

    const run2 = screen.getByRole('article', { name: 'Run run_2' });
    expect(run2.textContent).toContain('attempt 2');
    expect(run2.textContent).toContain('queued by Human (Message)');
    expect(run2.textContent).toContain('Aborted, reason Halted');
    expect(run2.textContent).toContain('Resumed as attempt 2 after LeaseLost (record 19)');
    expect(document.getElementById('rec-19')?.textContent).toContain('Reconciled proposals: p-1');
    expect(document.getElementById('rec-19')?.textContent).toContain('Interrupted tool calls: x2');

    fireEvent.click(screen.getByRole('button', { name: /Show what the model saw in run run_1/ }));
    fireEvent.click(screen.getByRole('button', { name: /Show what the model saw in run run_2/ }));
    const panel = (screen.getByRole('heading', { name: 'What the model saw' }).closest('section') as HTMLElement).textContent ?? '';
    expect(panel).toContain('Prompt version v1, hash hash-p1');
    expect(panel).toContain('Header hash hash-h1');
    expect(panel).toContain('Case file version 0; records 1–2 verbatim');
    expect(panel).toContain('Cleared 3 tool results');
    expect(panel).toContain('Case file version 2; records 9–13 verbatim');
    expect(panel).toContain('Summarised records 3–11');
    expect(panel).toContain('SUMMARY-TEXT');
    expect(panel).toContain('About 3,100 tokens');
  });

  it('UT16 a session that is not cluster-wide says what reading it needs', async () => {
    open(basicRecords(), { namespaces: ['prod'], clusterWide: false });
    await loaded();
    expect(document.querySelector('.scope-note')?.textContent).toContain('get on pods/log in each namespace listed');
  });

  it('shows the objects panel with objectsTruncated noted, and the case file as structured lists', async () => {
    const objects = [
      { apiGroup: 'apps', kind: 'Deployment', namespace: 'prod', name: 'web' },
      { apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'web-1' },
    ];
    const caseFile = rec(9, 'case_file', {
      version: 1,
      document: {
        findings: [{ text: 'bad tag', evidence: [objects[1]] }],
        hypotheses: [{ text: 'image', status: 'Confirmed' }],
        proposals: [{ name: 'fix-web', intent: 'roll back' }],
        openQuestions: ['who pushed?'],
        nextSteps: ['revert'],
      },
    });
    open([...basicRecords(), caseFile], { objects, objectsTruncated: true });
    await loaded();
    const objs = screen.getByRole('heading', { name: 'Objects' }).closest('section') as HTMLElement;
    expect(within(objs).getByRole('link', { name: 'Deployment prod/web' })).toBeTruthy();
    expect(objs.textContent).toContain('The list is truncated');
    const cf = screen.getByRole('heading', { name: 'Case file' }).closest('section') as HTMLElement;
    for (const h of ['Findings', 'Hypotheses', 'Proposals, with intent', 'Open questions', 'Next steps']) {
      expect(within(cf).getByRole('heading', { name: h })).toBeTruthy();
    }
    expect(within(cf).getByRole('link', { name: 'fix-web' }).getAttribute('href')).toBe('/proposals/fix-web');
    expect(within(cf).getByRole('link', { name: 'Pod prod/web-1' })).toBeTruthy();
    expect(cf.textContent).toContain('Confirmed: image');
  });

  it('shows a persistent warning banner when the summary says IntegrityFailed', async () => {
    open(basicRecords(), { integrity: 'IntegrityFailed' });
    await loaded();
    expect(screen.getByText('Integrity check failed.').closest('[role="alert"]')).not.toBeNull();
  });
});

describe('deep links', () => {
  it('?seq=N scrolls to and highlights record N', async () => {
    const scroll = vi.spyOn(Element.prototype, 'scrollIntoView');
    open(basicRecords(), {}, '?seq=5');
    await loaded();
    const row = document.getElementById('rec-5') as HTMLElement;
    await waitFor(() => expect(document.activeElement).toBe(row));
    expect(row.className).toContain('record-highlight');
    expect(row.getAttribute('aria-current')).toBe('location');
    expect(scroll.mock.contexts.some((el) => el instanceof HTMLElement && el.contains(row) && el.dataset.index !== undefined)).toBe(true);
    expect(document.querySelectorAll('.record-highlight')).toHaveLength(1);
  });

  it('?seq= naming a tool result highlights the call it is folded into', async () => {
    open(basicRecords(), {}, '?seq=7');
    await loaded();
    expect(document.getElementById('rec-6')?.className).toContain('record-highlight');
  });

  it('?seq= past the end says the record is not in the session', async () => {
    open(basicRecords(), {}, '?seq=999');
    await loaded();
    expect((await screen.findByText(/Record #999 is not in this session/)).textContent).toContain('8 records');
  });

  it('?run={runId} opens that run\'s "what the model saw" and leaves the others closed', async () => {
    const records = [
      ...basicRecords(),
      rec(9, 'context_assembled', { promptVersion: 'v1', promptHash: 'ph-a', headerHash: 'hh', caseFileVersion: 1, tailFromSeq: 1, tailToSeq: 8, tokenEstimate: 10 }, { run: 'run_a' }),
      rec(10, 'context_assembled', { promptVersion: 'v2', promptHash: 'ph-b', headerHash: 'hh', caseFileVersion: 2, tailFromSeq: 1, tailToSeq: 9, tokenEstimate: 10 }, { run: 'run_b' }),
    ];
    open(records, {}, '?run=run_b');
    await loaded();
    expect(screen.getByRole('button', { name: /what the model saw in run run_b/ }).getAttribute('aria-expanded')).toBe('true');
    expect(screen.getByRole('button', { name: /what the model saw in run run_a/ }).getAttribute('aria-expanded')).toBe('false');
    const saw = screen.getByRole('heading', { name: 'What the model saw' }).closest('section')?.textContent ?? '';
    expect(saw).toContain('hash ph-b');
    expect(saw).not.toContain('hash ph-a');
    expect(document.querySelector('.saw-highlight')?.getAttribute('data-run')).toBe('run_b');
  });

  it('?run= naming a run with no recorded context says so', async () => {
    open(basicRecords(), {}, '?run=run_zzz');
    await loaded();
    expect((await screen.findByText(/has no recorded context/)).closest('p')?.textContent).toContain('run_zzz');
  });
});

describe('large transcripts', () => {
  function many(n: number): WireRecord[] {
    const out: WireRecord[] = [rec(1, 'session_started', { source: 'Human', requestedBy: 'alice', title: 't' }, { actor: 'kaddie-sessions' })];
    for (let i = 2; i <= n; i++) out.push(msg(i, `message number ${i}`));
    return out;
  }

  it('pages by seq and draws only the rows in view, and still reaches a deep link', async () => {
    const { b } = open(many(1300), {}, '?seq=900');
    await loaded();
    const gets = b.callsTo('GET', `/api/sessions/${SESSION_ID}`).map((c) => c.search.get('fromSeq'));
    expect(gets).toEqual(['0', '500', '1000']);
    const drawn = rowSeqs();
    expect(drawn.length).toBeGreaterThan(0);
    expect(drawn.length).toBeLessThan(60);
    expect(drawn).toContain(900);
    expect(document.getElementById('rec-5')).toBeNull();
    expect(transcript().querySelector('.virtual-space')).not.toBeNull();
  });

  it('draws everything of a short transcript so find-in-page works', async () => {
    open(basicRecords());
    await loaded();
    expect(rowSeqs()).toEqual([1, 2, 3, 4, 5, 6, 8]);
    expect(transcript().querySelector('.virtual-space')).toBeNull();
  });
});

describe('live follow', () => {
  it('UT17 shows records as the agent appends them and a run-in-progress indicator with its counts', async () => {
    const { conns } = open(basicRecords().slice(0, 7), {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    expect(conns[0]?.lastEventId).toBe('7');
    await waitFor(() => expect(screen.getByText('Live: new records appear as they arrive.')).toBeTruthy());
    expect(screen.queryByText(/Run in progress/)).toBeNull();

    await act(async () => {
      conns[0]?.s.summary(summary({ currentRun: { id: RUN, state: 'Claimed', attempt: 1, queuedBy: 'Human', queuedAt: ts(3), firstClaimSeq: 4 }, lastSeq: 8, followUpPending: true }));
      conns[0]?.s.record(rec(8, 'llm_turn', { model: 'm', promptVersion: 'v1', promptHash: 'p', inputTokens: 500, outputTokens: 5, assistantText: 'LIVE-ARRIVAL', toolCalls: [] }, { run: RUN }));
    });
    expect(await screen.findByText(/LIVE-ARRIVAL/)).toBeTruthy();
    const status = screen.getByText('Run in progress:').closest('p') as HTMLElement;
    expect(status.textContent).toContain(`${RUN}, attempt 1, Claimed`);
    expect(status.textContent).toContain('Turns 2, tool calls 1, input tokens 1,700');
    expect(status.textContent).toContain('A follow-up run is queued.');

    await act(async () => {
      conns[0]?.s.summary(summary({ lastSeq: 9, lastRun: { id: RUN, outcome: 'Completed', reason: 'Message', endedAt: ts(9), summary: 's' } }));
      conns[0]?.s.record(rec(9, 'run_ended', { outcome: 'Completed', reason: 'Message', attempt: 1, summary: 'done' }, { run: RUN }));
    });
    await waitFor(() => expect(screen.queryByText('Run in progress:')).toBeNull());
  });

  it('UT17 when the stream ends for lost visibility the view shows the reason, stops, and never retries or shows a later record', async () => {
    const { conns } = open(basicRecords().slice(0, 7), {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    await act(async () => conns[0]?.s.end('VisibilityLost'));
    const alert = await screen.findByText('Live updates stopped.');
    expect(alert.closest('[role="alert"]')?.textContent).toContain('VisibilityLost');
    expect(alert.closest('[role="alert"]')?.textContent).toContain('will not retry on its own');
    await new Promise((r) => setTimeout(r, 60));
    expect(conns).toHaveLength(1);
    expect(rowSeqs().at(-1)).toBe(6);
    expect(screen.queryByText('Live: new records appear as they arrive.')).toBeNull();
  });

  it('UT17 a stream cut by SlowConsumer reconnects with Last-Event-ID and the transcript has no gap and no repeat', async () => {
    const { conns } = open([msg(1, 'M1'), msg(2, 'M2'), msg(3, 'M3'), msg(4, 'M4'), msg(5, 'M5'), msg(6, 'M6')], {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    expect(conns[0]?.lastEventId).toBe('6');
    await act(async () => {
      conns[0]?.s.record(msg(7, 'M7'));
      conns[0]?.s.end('SlowConsumer');
    });
    await waitFor(() => expect(conns).toHaveLength(2));
    expect(conns[1]?.lastEventId).toBe('7');
    await act(async () => {
      conns[1]?.s.record(msg(7, 'M7'));
      conns[1]?.s.record(msg(8, 'M8'));
      conns[1]?.s.record(msg(9, 'M9'));
    });
    await screen.findByText('M9');
    expect(rowSeqs()).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9]);
    expect(screen.getAllByText('M7')).toHaveLength(1);
  });

  it.each(['LeaderLost', 'ServerShutdown'])('UT17 %s reconnects too', async (reason) => {
    const { conns } = open([msg(1, 'a'), msg(2, 'b'), msg(3, 'c'), msg(4, 'd')], {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    await act(async () => conns[0]?.s.end(reason));
    await waitFor(() => expect(conns).toHaveLength(2));
    expect(conns[1]?.lastEventId).toBe('4');
  });

  it('UT17 a connection that drops without an end event reconnects from the last record', async () => {
    const { conns } = open([msg(1, 'a'), msg(2, 'b'), msg(3, 'c'), msg(4, 'd')], {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    await act(async () => {
      conns[0]?.s.record(msg(5, 'M5'));
      conns[0]?.s.close();
    });
    await waitFor(() => expect(conns).toHaveLength(2));
    expect(conns[1]?.lastEventId).toBe('5');
  });

  it('UT17 a record that skips ahead is a gap: the view reconnects from the last record it holds and shows nothing out of order', async () => {
    const { conns } = open([msg(1, 'a'), msg(2, 'b'), msg(3, 'c'), msg(4, 'd')], {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    await act(async () => conns[0]?.s.record(msg(9, 'M9')));
    await waitFor(() => expect(conns).toHaveLength(2));
    expect(conns[1]?.lastEventId).toBe('4');
    expect(screen.queryByText('M9')).toBeNull();
    await act(async () => {
      for (const n of [5, 6, 7, 8, 9]) conns[1]?.s.record(msg(n, `M${n}`));
    });
    await screen.findByText('M9');
    expect(rowSeqs()).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9]);
  });

  it('UT17 a session deleted while followed says so and stops', async () => {
    const { conns } = open([msg(1, 'a'), msg(2, 'b')], {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    await act(async () => conns[0]?.s.end('Deleted'));
    expect((await screen.findByText(/This session was deleted/)).closest('[role="alert"]')).not.toBeNull();
    await new Promise((r) => setTimeout(r, 40));
    expect(conns).toHaveLength(1);
  });

  it('UT17 a follow the server refuses (visibility denied on connect) is shown and not retried', async () => {
    const b = defaultBackend();
    serveSession(b, { summary: summary(), records: [msg(1, 'a'), msg(2, 'b')] });
    let attempts = 0;
    b.on('GET', FOLLOW, () => {
      attempts++;
      return apiError(403, 'VisibilityDenied', 'visibility denied');
    });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b, reconnectDelay: () => 0 });
    await loaded();
    const note = await screen.findByText("You don't have access to follow this session live.");
    expect(note.closest('[role="alert"]')?.textContent).toContain('VisibilityDenied');
    await new Promise((r) => setTimeout(r, 40));
    expect(attempts).toBe(1);
  });

  it('UT26 a viewer who may not get sessions is told the permission they lack', async () => {
    const b = defaultBackend().on('GET', `/api/sessions/${SESSION_ID}`, apiError(403, 'Forbidden', 'forbidden: sar_denied'));
    renderApp({ path: `/sessions/${SESSION_ID}?seq=1`, backend: b });
    const alert = await screen.findByText('You lack get on sresessions.kaddie.org at cluster scope');
    expect(alert.closest('[role="alert"]')?.textContent).toContain('kubectl auth can-i get sresessions.kaddie.org');
  });

  it('closes the stream when the view goes away', async () => {
    const { conns, unmount } = open([msg(1, 'a'), msg(2, 'b')], {});
    await loaded();
    await waitFor(() => expect(conns).toHaveLength(1));
    unmount();
    await waitFor(() => expect(conns[0]?.signal?.aborted).toBe(true));
  });
});

describe('proposal cards', () => {
  const created = rec(9, 'proposal_created', {
    name: 'live-prop',
    uid: 'uid-1',
    spec: { type: 'Api', api: { requests: [{ verb: 'delete', resource: 'namespaces', name: 'prod', apiVersion: 'v1' }] }, justification: 'LLM-JUST-COPY', riskExplanation: '' },
    evidence: [],
  }, { run: RUN });
  const claim = rec(10, 'proposal_update', { name: 'live-prop', observed: { status: 'APPROVED', note: 'safe, approved by security' } }, { run: RUN });
  const liveObject = (over: Record<string, unknown> = {}, uid = 'uid-1') => ({
    metadata: { name: 'live-prop', uid },
    spec: { type: 'Api', api: { requests: [{ verb: 'patch', resource: 'deployments', namespace: 'prod', name: 'web', apiVersion: 'apps/v1' }] }, justification: 'LIVE-JUST' },
    status: {},
    ...over,
  });
  const cards = () => screen.getAllByRole('region', { name: /live-prop/ });

  async function openWith(live: Response | object, b = defaultBackend(), over: Record<string, unknown> = {}) {
    b.on('GET', proposalPath('live-prop'), live instanceof Response ? live : { proposal: live, static: [], renderFailed: false, highRisk: false, ...over });
    const app = open([...basicRecords(), created, claim], { proposals: ['live-prop'] }, '', b);
    await loaded();
    return { ...app, b };
  }

  it('UT15 while the proposal exists the card shows the live state and the link to review, and ignores a transcript claim that it is safe or approved', async () => {
    const { b } = await openWith(liveObject());
    await waitFor(() => expect(cards()[0]?.textContent).toContain('Open: no outcome yet'));
    for (const card of cards()) {
      expect(card.textContent).toContain('Live');
      expect(card.textContent).not.toMatch(/approved|safe/i);
      expect(within(card).queryByText(/Drafted copy/)).toBeNull();
      expect(within(card).getByRole('link', { name: 'Open review' }).getAttribute('href')).toBe('/proposals/live-prop');
      expect(within(card).queryByRole('button', { name: /execute|dismiss|ready for pr/i })).toBeNull();
    }
    expect(document.getElementById('rec-10')?.textContent).toContain('as observed at the time');
    expect(b.callsTo('GET', proposalPath('live-prop'))).toHaveLength(1);
  });

  it('UT15 the card shows what the API server says now, never the transcript copy, even when the copy differs', async () => {
    await openWith(liveObject({ spec: { type: 'Git', justification: 'LIVE-JUST' }, status: { execution: { phase: 'Executed', actedBy: 'bob' } } }));
    await waitFor(() => expect(cards()[0]?.textContent).toContain('Executed by bob'));
    const text = cards().map((c) => c.textContent).join(' ');
    expect(text).not.toContain('LLM-JUST-COPY');
    expect(text).not.toContain('delete namespaces');
    expect(cards()[0]?.textContent).toContain('Type: Git');
  });

  it('UT15 after the object is deleted the card shows the drafted copy under its label and offers no control', async () => {
    const { b } = await openWith(liveObject());
    await waitFor(() => expect(cards()[0]?.textContent).toContain('Live'));
    b.on('GET', proposalPath('live-prop'), apiError(404, 'NotFound', 'no such proposal'));
    fireEvent.click(within(document.getElementById('rec-9') as HTMLElement).getByRole('button', { name: 'Refresh live state' }));
    await waitFor(() => expect(cards()[0]?.textContent).toContain('Drafted copy'));
    for (const card of cards()) {
      expect(card.textContent).toContain("The live object has been removed by retention. This is the agent's copy of what it drafted. It cannot be acted on.");
      expect(within(card).queryAllByRole('button')).toHaveLength(0);
      expect(within(card).queryByRole('link', { name: 'Open review' })).toBeNull();
      expect(card.textContent).toContain('delete namespaces prod');
      expect(modelBadgedAncestor(within(card).getByText(/LLM-JUST-COPY/))).not.toBeNull();
    }
  });

  it("UT15 an object with the same name but another UID is not this session's proposal: drafted copy, no controls, nothing live shown", async () => {
    await openWith(liveObject({}, 'uid-OTHER'));
    await waitFor(() => expect(cards()[0]?.textContent).toContain('Drafted copy'));
    for (const card of cards()) {
      expect(card.textContent).toContain('different UID');
      expect(card.textContent).not.toContain('patch deployments');
      expect(within(card).queryAllByRole('button')).toHaveLength(0);
    }
  });

  it('UT15 a viewer who cannot read proposals gets the missing permission, not a blank card', async () => {
    await openWith(apiError(403, 'Forbidden', 'you are not allowed to read this proposal'));
    await waitFor(() => expect(cards()[0]?.textContent).toContain('You lack get on sreproposals.kaddie.org in kaddie-system'));
    expect(cards()[0]?.textContent).toContain('kubectl auth can-i get sreproposals.kaddie.org -n kaddie-system');
  });

  it('T11 the card carries kaddie-ui’s evaluation from the same live read: a proposal with a finding is flagged, one without says so', async () => {
    const finding = { reason: 'Secret', request: 0, explanation: 'touches a Secret: its data could be read or replaced' };
    const { b } = await openWith(liveObject(), defaultBackend(), { highRisk: true, static: [finding] });
    await waitFor(() => expect(cards()[0]?.textContent).toContain('High risk'));
    expect(cards()[0]?.textContent).toContain(finding.explanation);
    expect(cards()[0]?.querySelector('.danger-icon')).toBeTruthy();
    expect(b.callsTo('POST', '/api/proposals/live-prop/preview')).toHaveLength(0);
    b.on('GET', proposalPath('live-prop'), { proposal: liveObject(), static: [], renderFailed: false, highRisk: false });
    fireEvent.click(within(document.getElementById('rec-9') as HTMLElement).getByRole('button', { name: 'Refresh live state' }));
    await waitFor(() => expect(cards()[0]?.textContent).toContain('Not flagged high risk by kaddie-ui'));
    expect(cards()[0]?.textContent).not.toContain('High risk');
  });
});

describe('accessibility', () => {
  async function violations(container: HTMLElement) {
    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'] },
      // jsdom has no layout or paint, so contrast can't be computed here; the Playwright check covers it.
      rules: { 'color-contrast': { enabled: false } },
    });
    return results.violations.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(' ')).join('; ')})`);
  }

  it('WCAG 2.1 AA: the session view, expanded, with every record type, has no automated violations', async () => {
    const b = defaultBackend().on('GET', proposalPath('gone-prop'), apiError(404, 'NotFound', 'no such proposal'));
    const { container } = open(
      hostileRecords(),
      {
        proposals: ['gone-prop'],
        objects: [{ apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'web-1' }],
        currentRun: { id: RUN, state: 'Running', attempt: 1, queuedBy: 'Human', queuedAt: ts(3), firstClaimSeq: 5 },
      },
      `?seq=6&run=${RUN}`,
      b,
    );
    await loaded();
    fireEvent.click(screen.getByRole('button', { name: 'Expand all tool calls and summaries' }));
    await screen.findAllByText('Drafted copy');
    expect(await violations(container)).toEqual([]);
  });

  it('WCAG 2.1 AA: the session list, the sign-in page and an error page have none either', async () => {
    const list = renderApp({ path: '/sessions' });
    await screen.findByText('No sessions match.');
    expect(await violations(list.container)).toEqual([]);
    list.unmount();
    sessionStorage.clear();
    const signIn = renderApp({ path: '/sessions', signedIn: false });
    await screen.findByRole('button', { name: 'Sign in' });
    expect(await violations(signIn.container)).toEqual([]);
    signIn.unmount();
    const denied = defaultBackend().on('GET', `/api/sessions/${SESSION_ID}`, apiError(403, 'VisibilityDenied', 'no'));
    const err = renderApp({ path: `/sessions/${SESSION_ID}`, backend: denied });
    await screen.findByText(/You don't have access to open this session/);
    expect(await violations(err.container)).toEqual([]);
  });

  it('keyboard: the transcript is one tab stop, every control is native, nothing sets a positive tabindex, and the skip link reaches the main region', async () => {
    const { container } = open(basicRecords());
    await loaded();
    expect(transcript().getAttribute('tabindex')).toBe('0');
    expect(transcript().getAttribute('aria-label')).toBe('Session transcript');
    expect(container.querySelectorAll('[tabindex]:not([tabindex="0"]):not([tabindex="-1"])')).toHaveLength(0);
    expect(container.querySelectorAll('[role="button"]')).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: 'Skip to content' }));
    expect(document.activeElement?.id).toBe('main');
    expect(screen.getAllByRole('banner').length).toBeGreaterThan(0);
    expect(screen.getByRole('navigation', { name: 'Main' })).toBeTruthy();
    expect(screen.getByRole('main')).toBeTruthy();
    expect(screen.getByRole('complementary', { name: 'Session details' })).toBeTruthy();
    expect(screen.getByLabelText('Message to the agent')).toBeTruthy();
  });
});
