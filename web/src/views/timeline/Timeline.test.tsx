import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { WireRecord } from '../../api/types';
import { apiError, defaultBackend, obj as objRef, rec, renderApp, summary, ts, type FakeBackend } from '../../test/harness';

const FROM = 'from=2020-01-01T00:00:00Z';
const RUN1 = 'run_a';
const RUN2 = 'run_b';

const deploySpec = { type: 'Api', api: { requests: [{ verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: 'web' }] } };

function proposalView(name: string, status: object) {
  return {
    proposal: { metadata: { name, uid: `uid-${name}`, creationTimestamp: ts(10) }, spec: { ...deploySpec, sessionId: 'ses_A', runId: RUN1 }, status },
    static: [],
    renderFailed: false,
    highRisk: false,
  };
}

function sessionRecords(): WireRecord[] {
  const s = (seq: number, type: string, data: unknown, run = '') => rec(seq, type, data, { session: 'ses_A', run });
  return [
    s(1, 'proposal_created', { name: 'prop-live', uid: 'uid-prop-live', spec: deploySpec }, RUN1),
    s(2, 'proposal_created', { name: 'prop-gone', uid: 'uid-prop-gone', spec: deploySpec }, RUN1),
    s(3, 'signal', { trigger: 'proposal-outcome', object: { apiVersion: 'kaddie.org/v1alpha1', kind: 'SREProposal', name: 'prop-live' }, proposal: { type: 'Api', outcome: 'Executed' } }),
    s(4, 'run_queued', { attempt: 1 }, RUN2),
    s(5, 'run_ended', { outcome: 'Completed', summary: 'Rollout looks healthy.' }, RUN2),
    s(6, 'signal', { trigger: 'proposal-outcome', object: { apiVersion: 'kaddie.org/v1alpha1', kind: 'SREProposal', name: 'prop-gone' }, proposal: { type: 'Api', outcome: 'Executed' } }),
    s(7, 'run_queued', { attempt: 1 }, 'run_c'),
    s(8, 'proposal_created', { name: 'prop-next', uid: 'uid-next', spec: deploySpec }, 'run_c'),
    s(9, 'run_ended', { outcome: 'Completed', summary: 'Needs one more change.' }, 'run_c'),
  ];
}

function backend(): FakeBackend {
  const b = defaultBackend();
  const sum = summary({ id: 'ses_A', trigger: 'crashloop', proposals: ['prop-live', 'prop-gone'], objects: [objRef('Deployment', 'prod', 'web', 'apps')] });
  b.on('GET', '/api/sessions', { sessions: [sum] });
  b.on('GET', '/api/sessions/ses_A', () => ({ summary: sum, records: sessionRecords(), nextSeq: 9, more: false }));
  b.on('GET', '/api/proposals/prop-live', proposalView('prop-live', { execution: { phase: 'Failed', actedBy: 'alice', actedAt: ts(20), results: [{ index: 0, outcome: 'Failed', message: 'boom' }] } }));
  b.on('GET', '/api/proposals/prop-gone', apiError(404, 'NotFound', 'gone'));
  return b;
}

const entry = (name: string) => screen.getByText(name, { selector: 'a span, a' }).closest('li')!;

describe('agent change timeline', () => {
  it('shows a live entry from the API server and a retention-rebuilt one with its labels', async () => {
    const b = backend();
    renderApp({ path: `/timeline?${FROM}`, backend: b });
    await screen.findByText('prop-gone');
    const live = within(entry('prop-live'));
    expect(live.getByText(/Live: read from the API server/)).toBeTruthy();
    expect(live.getAllByText('Failed').length).toBeGreaterThan(0);
    expect(live.getByText('alice')).toBeTruthy();
    expect(live.getByText(/boom/)).toBeTruthy();
    expect(live.queryByText(/drafted copy/i)).toBeNull();
    const gone = within(entry('prop-gone'));
    expect(gone.getByText(/Drafted copy/)).toBeTruthy();
    expect(gone.getByText(/as observed at the time/)).toBeTruthy();
    expect(gone.getByText(/see audit log/)).toBeTruthy();
    expect(gone.getByText('Executed')).toBeTruthy();
    expect(gone.getByRole('link', { name: 'ses_A' }).getAttribute('href')).toBe('/sessions/ses_A?run=run_a');
    expect(gone.getByRole('link', { name: 'crashloop' })).toBeTruthy();
  });

  it('never shows a record-derived outcome as current while the live object exists', async () => {
    const b = backend();
    renderApp({ path: `/timeline?${FROM}`, backend: b });
    await screen.findByText('prop-gone');
    // the session's records say prop-live was Executed; the live object says Failed
    fireEvent.click(within(entry('prop-live')).getByRole('button', { name: /follow-up/ }));
    await within(entry('prop-live')).findByText('Rollout looks healthy.');
    expect(within(entry('prop-live')).queryByText('Executed')).toBeNull();
    expect(within(entry('prop-live')).getAllByText('Failed').length).toBeGreaterThan(0);
    // the follow-up reuses the records already read for the removed proposal
  });

  it('fetches a session records only because a proposal is gone', async () => {
    const b = backend();
    renderApp({ path: `/timeline?${FROM}`, backend: b });
    await screen.findByText('prop-gone');
    expect(b.callsTo('GET', '/api/sessions/ses_A')).toHaveLength(1);
  });

  it('reads no records for a live-only window', async () => {
    const b = backend();
    b.on('GET', '/api/proposals/prop-gone', proposalView('prop-gone', { execution: { phase: 'Executed' } }));
    renderApp({ path: `/timeline?${FROM}`, backend: b });
    await screen.findByText('prop-gone');
    await waitFor(() => expect(screen.getByRole('status').textContent).toContain('Done'));
    expect(b.callsTo('GET', '/api/sessions/ses_A')).toHaveLength(0);
  });

  it('shows the agent follow-up verdict as model-generated and whether it made another proposal', async () => {
    renderApp({ path: `/timeline?${FROM}`, backend: backend() });
    await screen.findByText('prop-gone');
    const gone = within(entry('prop-gone'));
    expect(gone.getByText(/The agent's follow-up/)).toBeTruthy();
    expect(gone.getByText('Needs one more change.')).toBeTruthy();
    expect(gone.getByText('Model-generated')).toBeTruthy();
    expect(gone.getByText('The follow-up run created another proposal.')).toBeTruthy();
  });

  it('reads its filters from the URL', async () => {
    const b = backend();
    renderApp({ path: `/timeline?trigger=crashloop&namespace=prod&outcome=Failed&${FROM}`, backend: b });
    await screen.findByText('prop-live');
    expect(screen.queryByText('prop-gone')).toBeNull();
    const list = b.callsTo('GET', '/api/sessions')[0]!;
    expect(list.search.get('trigger')).toBe('crashloop');
    expect(list.search.get('namespace')).toBe('prod');
    expect((screen.getByLabelText('Trigger') as HTMLInputElement).value).toBe('crashloop');
  });

  it('filters by type', async () => {
    renderApp({ path: `/timeline?type=Git&${FROM}`, backend: backend() });
    await screen.findByText(/No proposal with an outcome matches/);
  });

  it('filters by actor as page state, never in the URL', async () => {
    const { container } = renderApp({ path: `/timeline?${FROM}`, backend: backend() });
    await screen.findByText('prop-gone');
    fireEvent.change(screen.getByLabelText('Actor'), { target: { value: 'ali' } });
    await waitFor(() => expect(screen.queryByText('prop-gone')).toBeNull());
    expect(screen.getAllByText('prop-live').length).toBeGreaterThan(0);
    expect(container.querySelector('a[href*="actor"]')).toBeNull();
  });

  it('groups by object', async () => {
    renderApp({ path: `/timeline?group=object&${FROM}`, backend: backend() });
    await screen.findByText('prop-gone');
    const heading = screen.getByRole('heading', { level: 2 });
    expect(heading.textContent).toContain('deployments prod/web');
    const section = heading.closest('section')!;
    expect(within(section).getByText('prop-live')).toBeTruthy();
    expect(within(section).getByText('prop-gone')).toBeTruthy();
  });

  it('shows the permission message on a 403 and never offers an action', async () => {
    const b = backend();
    b.on('GET', '/api/proposals/prop-live', apiError(403, 'Forbidden', 'no'));
    renderApp({ path: `/timeline?${FROM}`, backend: b });
    await screen.findByText(/You lack get on sreproposals\.kaddie\.org/);
    expect(screen.queryByRole('button', { name: /execute|dismiss/i })).toBeNull();
  });
});
