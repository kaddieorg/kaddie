import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { SessionSummary, WireRecord } from '../../api/types';
import { apiError, defaultBackend, obj as objRef, rec, renderApp, serveSession, SESSION_ID, sseStream, summary, ts, type FakeBackend } from '../../test/harness';

const WEB = objRef('Deployment', 'prod', 'web', 'apps');
const DB = objRef('StatefulSet', 'prod', 'db', 'apps');

function s(id: string, over: Partial<SessionSummary>): SessionSummary {
  return summary({ id, objects: [WEB], ...over });
}

function backend(sessions: SessionSummary[], config: object = {}): FakeBackend {
  const b = defaultBackend();
  b.on('GET', '/api/sessions', { sessions });
  b.on('GET', '/api/config', {
    issuer: 'https://issuer.test', clientID: 'kaddie-ui', scopes: ['openid'], authorizationEndpoint: 'https://issuer.test/authorize', endSession: true,
    inboxRefreshSeconds: 30, maxConcurrentPreviews: 8, clientErrorReporting: false, proposalExpirySeconds: 0, agentReadOwnership: 'Chart', version: 'test', ...config,
  });
  return b;
}

const SESSIONS = [
  s('ses_1', { createdAt: ts(0), lastActivityAt: ts(10), trigger: 'crashloop', source: 'Trigger', proposals: ['prop-1'], lastRun: { id: 'r1', outcome: 'Completed', reason: 'Message', endedAt: ts(9), summary: 'First look.' } }),
  s('ses_2', { createdAt: ts(100), lastActivityAt: ts(110), trigger: 'crashloop', source: 'Trigger', lastRun: { id: 'r2', outcome: 'Completed', reason: 'Message', endedAt: ts(109), summary: 'Latest look.' } }),
  s('ses_3', { createdAt: ts(200), lastActivityAt: ts(210), source: 'Human', namespaces: ['prod', 'stage'] }),
  s('ses_4', { createdAt: ts(300), lastActivityAt: ts(310), source: 'Human', objects: [DB], objectsTruncated: true }),
];

const row = (label: RegExp | string) => screen.getByRole('row', { name: label });

describe('recurrence view', () => {
  it('groups sessions by object with counts, first and last, proposals and the latest run', async () => {
    const b = backend(SESSIONS);
    b.on('GET', '/api/proposals/prop-1', { proposal: { metadata: { name: 'prop-1', uid: 'u' }, spec: {}, status: { execution: { phase: 'Executed' } } }, static: [], renderFailed: false, highRisk: false });
    renderApp({ path: '/recurrence', backend: b });
    const web = await screen.findByRole('row', { name: /deployments prod\/web|Deployment prod\/web/ });
    const r = within(web);
    expect(r.getByText('3')).toBeTruthy();
    expect(r.getByText(/crashloop: 2/)).toBeTruthy();
    expect(r.getByText(/Human: 1, Trigger: 2|Trigger: 2, Human: 1/)).toBeTruthy();
    expect(r.getByText('Latest look.')).toBeTruthy();
    expect(r.getByText('Model-generated')).toBeTruthy();
    await r.findByText(/prop-1/);
    await waitFor(() => expect(within(web).getByText(/Executed/)).toBeTruthy());
    expect(b.callsTo('GET', '/api/sessions')[0]!.search.get('from')).toBeTruthy();
  });

  it('says it is display only and sends nothing to the agent', async () => {
    renderApp({ path: '/recurrence', backend: backend(SESSIONS) });
    expect(await screen.findByText(/display only/i)).toBeTruthy();
    expect(screen.getByText(/sent to the agent/)).toBeTruthy();
  });

  it('keeps only objects over the threshold with the recurring filter', async () => {
    renderApp({ path: '/recurrence?recurring=1', backend: backend(SESSIONS) });
    await screen.findByText(/Deployment prod\/web/);
    expect(screen.queryByText(/StatefulSet prod\/db/)).toBeNull();
  });

  it('takes the threshold from the public config', async () => {
    renderApp({ path: '/recurrence?recurring=1', backend: backend(SESSIONS, { recurrenceThreshold: 3 }) });
    await waitFor(() => expect(screen.getByText(/more than 3 sessions/)).toBeTruthy());
    await screen.findByText(/No sessions match/);
    expect(screen.queryByText(/Deployment prod\/web/)).toBeNull();
  });

  it('flags groups with truncated summaries as possibly under-counted', async () => {
    renderApp({ path: '/recurrence', backend: backend(SESSIONS) });
    const db = await screen.findByRole('row', { name: /StatefulSet prod\/db/ });
    expect(within(db).getByText(/Possibly under-counted/)).toBeTruthy();
    expect(within(row(/Deployment prod\/web/)).queryByText(/Possibly under-counted/)).toBeNull();
    expect(screen.getByText(/possibly\s+under-counted/)).toBeTruthy();
  });

  it('groups by trigger and by namespace', async () => {
    renderApp({ path: '/recurrence?group=trigger', backend: backend(SESSIONS) });
    const t = await screen.findByRole('row', { name: /^crashloop/ });
    expect(within(t).getByText('2')).toBeTruthy();
    expect(screen.getByRole('row', { name: /started by a person/ })).toBeTruthy();
  });

  it('groups by namespace', async () => {
    renderApp({ path: '/recurrence?group=namespace', backend: backend(SESSIONS) });
    const stage = await screen.findByRole('row', { name: /^stage/ });
    expect(within(stage).getByText('1')).toBeTruthy();
  });

  it('passes the URL filters to the list and defaults the window to 30 days', async () => {
    const b = backend(SESSIONS);
    renderApp({ path: '/recurrence?object=apps/Deployment/prod/web&namespace=prod&trigger=crashloop', backend: b });
    await screen.findByText(/Deployment prod\/web/);
    const q = b.callsTo('GET', '/api/sessions')[0]!.search;
    expect(q.get('object')).toBe('apps/Deployment/prod/web');
    expect(q.get('namespace')).toBe('prod');
    expect(q.get('trigger')).toBe('crashloop');
    const days = (Date.now() - Date.parse(q.get('from')!)) / 86_400_000;
    expect(days).toBeGreaterThan(29.9);
    expect(days).toBeLessThan(30.1);
  });

  it('shows the permission message when the list is forbidden', async () => {
    const b = backend([]);
    b.on('GET', '/api/sessions', apiError(403, 'Forbidden', 'no'));
    renderApp({ path: '/recurrence', backend: b });
    expect(await screen.findByText(/You lack list on sresessions\.kaddie\.org/)).toBeTruthy();
  });
});

describe('recurrence strip in the session header', () => {
  function records(): WireRecord[] {
    const out: WireRecord[] = [
      rec(1, 'session_started', { source: 'Trigger' }),
      rec(2, 'signal', { trigger: 'crashloop', object: { apiVersion: 'apps/v1', kind: 'Deployment', namespace: 'prod', name: 'o0' } }),
    ];
    for (let i = 1; i <= 7; i++) {
      out.push(rec(2 + i, 'proposal_created', { name: `p${i}`, spec: { type: 'Api', api: { requests: [] } }, evidence: [{ apiGroup: 'apps', kind: 'Deployment', namespace: 'prod', name: `o${i}` }] }));
    }
    return out;
  }

  it('asks at most five ListSessions queries for more than five candidate objects, and links to the recurrence view', async () => {
    const b = defaultBackend();
    serveSession(b, { summary: summary({ lastInputSeq: 2 }), records: records() });
    b.on('GET', /^\/api\/sessions\/[^/]+\/follow$/, (c) => sseStream(c.signal).response);
    b.on('GET', '/api/sessions', (c) => {
      const other = summary({ id: 'ses_other' });
      const self = summary({ id: SESSION_ID });
      return { sessions: c.search.get('object') === 'apps/Deployment/prod/o0' ? [self, other, summary({ id: 'ses_o2' })] : [self] };
    });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b, reconnectDelay: () => 0 });
    const strip = await screen.findByRole('list', { name: 'Recurrence' });
    expect(within(strip).getByText(/2 other sessions touched this object in the last 30 days/)).toBeTruthy();
    expect(within(strip).getByRole('link', { name: 'recurrence view' }).getAttribute('href')).toBe('/recurrence?object=apps%2FDeployment%2Fprod%2Fo0');
    const lists = b.callsTo('GET', '/api/sessions');
    expect(lists.length).toBeLessThanOrEqual(5);
    expect(lists.length).toBe(5);
    for (const c of lists) {
      expect(c.search.get('object')).toMatch(/^apps\/Deployment\/prod\/o\d$/);
      expect(c.search.get('from')).toBeTruthy();
    }
  });
});
