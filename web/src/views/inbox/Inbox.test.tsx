import { act, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { SessionSummary } from '../../api/types';
import { apiError, defaultBackend, kubeForbidden, renderApp, sreConfig, SRECONFIG_PATH, summary, type FakeBackend } from '../../test/harness';
import { proposal, riskyView, startedProposal, view, HIGH_RISK_REASONS } from '../proposals/fixtures';

const agoIso = (ms: number) => new Date(Date.now() - ms).toISOString();
const HOUR = 3600_000;

const TRIGGERS = '/api/k8s/apis/kaddie.org/v1alpha1/sretriggers';

const finding = summary({
  id: 'ses_trig',
  title: 'crashloop investigation',
  source: 'Trigger',
  trigger: 'crashloop',
  requestedBy: 'trigger:crashloop',
  lastActivityAt: agoIso(HOUR),
  objects: [{ apiGroup: 'apps', kind: 'Deployment', namespace: 'prod', name: 'web' }],
  proposals: ['scale-web'],
  lastRun: { id: 'r1', outcome: 'Completed', reason: 'Done', endedAt: agoIso(HOUR), summary: 'web ran out of memory' },
});
const oldFinding = summary({
  id: 'ses_old',
  source: 'Trigger',
  trigger: 'crashloop',
  lastRun: { id: 'r0', outcome: 'Completed', reason: 'Done', endedAt: agoIso(30 * HOUR), summary: 'ancient' },
});
const mine = summary({ id: 'ses_mine', title: 'my question', requestedBy: 'alice', currentRun: { id: 'r2', state: 'Running', attempt: 1, queuedBy: 'Human', queuedAt: agoIso(1000), firstClaimSeq: 3 } });
const stopped = summary({
  id: 'ses_stopped',
  title: 'out of context',
  requestedBy: 'bob',
  lastRun: { id: 'r3', outcome: 'Failed', reason: 'ContextExhausted', endedAt: agoIso(2 * HOUR), summary: 'x' },
});

const open = view(proposal({ name: 'scale-web', created: agoIso(5 * 60_000) }));
const risky = riskyView(proposal({ name: 'risky-one', created: agoIso(2 * HOUR) }), HIGH_RISK_REASONS);
const done = view(proposal({ name: 'done-one', status: { execution: { phase: 'Executed' } } }));
const gitApproved = view(
  proposal({ name: 'git-one', created: agoIso(60_000), spec: { type: 'Git', git: { repository: 'infra', baseSHA: 'a'.repeat(40), edits: [{ path: 'apps/web.yaml', operation: 'patch' }] } }, status: { render: { phase: 'Rendered' }, approval: { phase: 'ReadyForPR' } } }),
);

function backend(over: { sessions?: SessionSummary[]; items?: ReturnType<typeof view>[] } = {}): FakeBackend {
  const all = over.sessions ?? [finding, oldFinding, mine, stopped];
  return defaultBackend()
    .on('GET', '/api/sessions', (c) => {
      const src = c.search.get('source');
      const by = c.search.get('requestedBy');
      return { sessions: all.filter((s) => (!src || s.source === src) && (!by || s.requestedBy === by)) };
    })
    .on('GET', '/api/proposals', { items: over.items ?? [open, risky, done, gitApproved] })
    .on('GET', TRIGGERS, { items: [{ metadata: { name: 'crashloop' }, spec: { watch: {} } }, { metadata: { name: 'daily-digest' }, spec: { schedule: { cron: '0 8 * * *' } } }] });
}

const section = (name: string) => screen.getByRole('region', { name });

afterEach(() => vi.useRealTimers());

describe('attention inbox (T10.3, UT20 SPA side)', () => {
  it('a started proposal’s row says how far it got', async () => {
    renderApp({ backend: backend({ items: [view(startedProposal())] }) });
    await waitFor(() => expect(section('Proposals waiting for you').textContent).toContain('Waiting for you: 1 of 2 applied'));
  });

  it('shows each item type in its section', async () => {
    renderApp({ backend: backend() });
    const waiting = await waitFor(() => {
      const s = section('Proposals waiting for you');
      within(s).getByRole('link', { name: 'scale-web' });
      return s;
    });
    expect(within(waiting).getByRole('link', { name: 'risky-one' })).toBeTruthy();
    expect(within(waiting).queryByRole('link', { name: 'done-one' })).toBeNull();
    const names = within(waiting).getAllByRole('link').map((a) => a.textContent);
    expect(names.indexOf('git-one')).toBeLessThan(names.indexOf('scale-web'));
    expect(names.indexOf('scale-web')).toBeLessThan(names.indexOf('risky-one'));
    expect(within(waiting).getByText('Waiting for kaddie-git-writer')).toBeTruthy();
    expect(within(waiting).getAllByRole('link', { name: 'ses_01HABC' })[0]?.getAttribute('href')).toBe('/sessions/ses_01HABC');

    const findings = await screen.findByRole('region', { name: 'New findings' });
    await within(findings).findByText('web ran out of memory');
    expect(within(findings).getByText('Findings from the last 24 hours.')).toBeTruthy();
    expect(within(findings).getByText(/Model-generated/)).toBeTruthy();
    expect(within(findings).getByRole('link', { name: 'Deployment prod/web' })).toBeTruthy();
    expect(within(findings).getByRole('link', { name: 'scale-web' }).getAttribute('href')).toBe('/proposals/scale-web');
    expect(within(findings).queryByText('ancient')).toBeNull();

    const mineSec = await screen.findByRole('region', { name: 'Your sessions' });
    await within(mineSec).findByText('my question');
    expect(within(mineSec).getByText('Running, attempt 1')).toBeTruthy();
    expect(within(mineSec).queryByText('out of context')).toBeNull();

    const stoppedSec = await screen.findByRole('region', { name: 'Stopped runs' });
    await within(stoppedSec).findByText('out of context');
    expect(within(stoppedSec).getByText(/Failed \(ContextExhausted\)/)).toBeTruthy();
  });

  it('flags every high-risk proposal with icon, label and reason, and keeps the count', async () => {
    renderApp({ backend: backend() });
    const hr = await screen.findByRole('region', { name: 'High-risk proposals, last 24 hours' });
    await within(hr).findByRole('link', { name: 'risky-one' });
    expect(within(hr).getByText(/High-risk proposals in the last 24 hours/).textContent).toContain('1');
    expect(within(hr).getByText('High risk')).toBeTruthy();
    expect(hr.querySelector('svg.danger-icon')).not.toBeNull();
    for (const r of HIGH_RISK_REASONS) expect(within(hr).getByText(r.explanation)).toBeTruthy();
    expect(within(hr).getByRole('link', { name: 'Policy: WorkloadField' }).getAttribute('href')).toBe('/policy/WorkloadField');

    const waiting = section('Proposals waiting for you');
    expect(within(waiting).getByText(/High-risk proposals waiting/).textContent).toContain('1');
    const flag = waiting.querySelector('.high-risk-inline');
    expect(flag?.querySelector('svg.danger-icon')).not.toBeNull();
    expect(within(flag as HTMLElement).getByText('High risk')).toBeTruthy();
    expect(within(flag as HTMLElement).getAllByRole('listitem')).toHaveLength(1);
  });

  it('never renders a control that acts', async () => {
    renderApp({ backend: backend() });
    await within(await screen.findByRole('region', { name: 'Stopped runs' })).findByText('out of context');
    const main = document.querySelector('.view') as HTMLElement;
    const buttons = within(main).queryAllByRole('button').map((b) => b.textContent);
    expect(buttons.every((t) => t === 'Enable notifications')).toBe(true);
    expect(within(main).queryByRole('button', { name: /execute|dismiss|approve|mark seen/i })).toBeNull();
  });

  it('pins a scheduled trigger that ran today above the others', async () => {
    const digest = summary({ id: 'ses_digest', source: 'Trigger', trigger: 'daily-digest', title: 'digest', lastRun: { id: 'd', outcome: 'Completed', reason: 'Done', endedAt: agoIso(2 * 60_000), summary: 'all quiet' } });
    const older = { ...finding, lastRun: { ...finding.lastRun!, endedAt: agoIso(60_000 * 1) } };
    renderApp({ backend: backend({ sessions: [older, digest] }) });
    const s = await screen.findByRole('region', { name: 'New findings' });
    await within(s).findByText('all quiet');
    const heads = within(s).getAllByRole('heading', { level: 3 }).map((h) => h.textContent);
    expect(heads[0]).toContain('daily-digest');
    expect(heads[0]).toContain('Scheduled');
    expect(heads[1]).toContain('crashloop');
  });

  it('puts the count of waiting proposals and findings in the tab title', async () => {
    renderApp({ backend: backend() });
    // scale-web, risky-one, git-one waiting; one finding
    await waitFor(() => expect(document.title).toBe('(4) Inbox · Kaddie'));
  });

  it('shows the system banner only when the system is not Enabled or triggers are paused', async () => {
    const b = backend().on('GET', SRECONFIG_PATH, sreConfig('ExecutionPaused', { reason: 'maintenance', changedBy: 'carol', triggersPaused: true }));
    renderApp({ backend: b });
    const sys = await screen.findByRole('region', { name: 'System' });
    expect(sys.textContent).toContain('ExecutionPaused');
    expect(sys.textContent).toContain('maintenance');
    expect(sys.textContent).toContain('carol');
    expect(sys.textContent).toContain('Triggers are paused');
  });

  it('has no system section when Enabled', async () => {
    renderApp({ backend: backend() });
    await within(await screen.findByRole('region', { name: 'Stopped runs' })).findByText('out of context');
    expect(screen.queryByRole('region', { name: 'System' })).toBeNull();
  });

  it('a 403 in one section does not blank the others', async () => {
    const b = backend().on('GET', '/api/proposals', () => apiError(403, 'Forbidden', 'no'));
    renderApp({ backend: b });
    const w = await screen.findByRole('region', { name: 'Proposals waiting for you' });
    await within(w).findByText(/You lack list on sreproposals\.kaddie\.org/);
    await within(await screen.findByRole('region', { name: 'Stopped runs' })).findByText('out of context');
    const f = screen.getByRole('region', { name: 'New findings' });
    await within(f).findByText('web ran out of memory');
  });

  it('renders silently without pinning when the viewer cannot read triggers', async () => {
    const b = backend().on('GET', TRIGGERS, () => kubeForbidden('list', 'sretriggers', 'kaddie.org'));
    renderApp({ backend: b });
    const f = await screen.findByRole('region', { name: 'New findings' });
    await within(f).findByText('web ran out of memory');
    expect(within(f).queryByRole('alert')).toBeNull();
  });

  it('polls at inboxRefreshSeconds', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const b = backend().on('GET', '/api/config', { issuer: 'https://issuer.test', clientID: 'k', scopes: ['openid'], authorizationEndpoint: 'https://issuer.test/a', endSession: true, inboxRefreshSeconds: 5, maxConcurrentPreviews: 8, clientErrorReporting: false, proposalExpirySeconds: 0, agentReadOwnership: 'Chart', version: 't' });
    renderApp({ backend: b });
    // The first poll set is complete once the viewer's own sessions were asked for (the username arrives after sign-in).
    await waitFor(() => expect(b.callsTo('GET', '/api/sessions').some((c) => c.search.get('requestedBy') === 'alice')).toBe(true));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    const before = b.callsTo('GET', '/api/proposals').length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_000);
    });
    expect(b.callsTo('GET', '/api/proposals').length).toBe(before);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });
    expect(b.callsTo('GET', '/api/proposals').length).toBe(before + 1);
    expect(b.callsTo('GET', '/api/sessions').some((c) => c.search.get('source') === 'Trigger')).toBe(true);
    expect(b.callsTo('GET', '/api/sessions').some((c) => c.search.get('requestedBy') === 'alice')).toBe(true);
  });

  it('reads up to five pages of proposals and says so, next to every count, when more exist', async () => {
    const b = backend().on('GET', '/api/proposals', (c) => {
      const page = Number(c.search.get('continue') ?? '0');
      return { items: [view(proposal({ name: `p${page}`, created: agoIso(60_000) }))], continue: `${page + 1}` };
    });
    renderApp({ backend: b });
    const w = await screen.findByRole('region', { name: 'Proposals waiting for you' });
    await within(w).findByRole('link', { name: 'p4' });
    expect(b.callsTo('GET', '/api/proposals').some((c) => c.search.get('continue') === '4')).toBe(true);
    expect(b.callsTo('GET', '/api/proposals').some((c) => c.search.get('continue') === '5')).toBe(false);
    expect(within(w).getByRole('note').textContent).toContain('more than 5 proposals');
    expect(within(w).getByText(/High-risk proposals waiting/).textContent).toContain('partial');
    const hr = screen.getByRole('region', { name: 'High-risk proposals, last 24 hours' });
    expect(within(hr).getByRole('note')).toBeTruthy();
    expect(within(hr).getByText(/High-risk proposals in the last 24 hours/).textContent).toContain('partial');
  });

  it('says a session list is partial when its pages ran out', async () => {
    const b = backend().on('GET', '/api/sessions', (c) => {
      const page = Number(c.search.get('pageToken') ?? '0');
      return { sessions: [summary({ id: `ses_${page}` })], nextPageToken: `${page + 1}` };
    });
    renderApp({ backend: b });
    const s = await screen.findByRole('region', { name: 'Stopped runs' });
    await within(s).findByRole('note');
    expect(within(s).getByRole('note').textContent).toContain('more than 5 sessions');
  });

  it('does not start a poll while the previous one is still running', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let release: (() => void) | undefined;
    const gate = new Promise<void>((r) => (release = r));
    const b = backend()
      .on('GET', '/api/config', { issuer: 'https://issuer.test', clientID: 'k', scopes: ['openid'], authorizationEndpoint: 'https://issuer.test/a', endSession: true, inboxRefreshSeconds: 5, maxConcurrentPreviews: 8, clientErrorReporting: false, proposalExpirySeconds: 0, agentReadOwnership: 'Chart', version: 't' })
      .on('GET', '/api/proposals', async () => {
        await gate;
        return { items: [open] };
      });
    renderApp({ backend: b });
    // The poll that matters is the one started once the username is known.
    await waitFor(() => expect(b.callsTo('GET', '/api/sessions').some((c) => c.search.get('requestedBy') === 'alice')).toBe(true));
    const started = b.callsTo('GET', '/api/proposals').length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(16_000);
    });
    expect(b.callsTo('GET', '/api/proposals')).toHaveLength(started);
    release?.();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(6_000);
    });
    expect(b.callsTo('GET', '/api/proposals').length).toBeGreaterThan(started);
  });

  it('keeps browser storage untouched', async () => {
    const set = vi.spyOn(Storage.prototype, 'setItem');
    renderApp({ backend: backend() });
    await within(await screen.findByRole('region', { name: 'Stopped runs' })).findByText('out of context');
    expect(set.mock.calls.filter(([k]) => /inbox|seen|pin/i.test(String(k)))).toHaveLength(0);
    set.mockRestore();
  });
});
