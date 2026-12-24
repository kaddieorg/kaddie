import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import axe from 'axe-core';
import { describe, expect, it } from 'vitest';

import { apiError, defaultBackend, renderApp, type FakeBackend } from '../../test/harness';
import type { ProposalView } from '../../api/exec';
import { configBody, proposal, riskyView, startedProposal, view } from './fixtures';

const LIST_PATH = '/api/proposals';

const agoIso = (ms: number) => new Date(Date.now() - ms).toISOString();

function listBackend(items: ProposalView[], extra: { next?: string } = {}): FakeBackend {
  return defaultBackend().on('GET', LIST_PATH, (c) => {
    if (c.search.get('continue') === 'page2') return { items: [view(proposal({ name: 'second-page', created: agoIso(500) }))] };
    return { items, ...(extra.next ? { continue: extra.next } : {}) };
  });
}

const MUST_CHANGE = {
  reason: 'WorkloadField',
  request: 0,
  explanation: 'changes the container image of deployment prod/web: new code would run with that workload’s identity and secrets',
};
const SECRET = { reason: 'Secret', request: 1, explanation: 'touches a Secret: its data could be read or replaced' };

const OPEN = view(proposal({ name: 'open-one', created: agoIso(1000) }));
const RISKY = riskyView(proposal({ name: 'risky-one', created: agoIso(2000) }), [MUST_CHANGE, SECRET]);
const AGENT_NOTE = view(proposal({ name: 'agent-note', created: agoIso(2500), spec: { riskExplanation: 'looks scary to me' } }));
const DONE = view(proposal({ name: 'done-one', created: agoIso(3000), status: { execution: { phase: 'Executed', actedBy: 'bob' } } }));
const GIT_RENDERED = view(proposal({ name: 'git-awaiting', created: agoIso(4000), spec: { type: 'Git', git: { repository: 'infra', baseSHA: 'a'.repeat(40), edits: [] } }, status: { render: { phase: 'Rendered' } } }));
const GIT_FAILED = view(
  proposal({ name: 'git-failed-render', created: agoIso(5000), spec: { type: 'Git', git: { repository: 'infra', baseSHA: 'a'.repeat(40), edits: [] } }, status: { render: { phase: 'Failed', reason: 'TooLarge' } } }),
  { renderFailed: true, highRisk: true },
);
const ALL = [OPEN, RISKY, AGENT_NOTE, DONE, GIT_RENDERED, GIT_FAILED];

const countText = () => document.querySelector('.high-risk-count')?.textContent ?? '';
const rowNames = () => within(screen.getByRole('table')).getAllByRole('rowheader').map((r) => r.textContent);

describe('proposal list (T6.7)', () => {
  it('UT10 listing proposals starts no preview', async () => {
    const b = listBackend(ALL);
    renderApp({ path: '/proposals?filter=all', backend: b });
    await screen.findByRole('table');
    await new Promise((r) => setTimeout(r, 30));
    expect(b.calls.filter((c) => c.path.endsWith('/preview'))).toHaveLength(0);
    expect(b.calls.filter((c) => c.method === 'POST' && c.path.startsWith('/api/proposals/'))).toHaveLength(0);
    expect(b.calls.some((c) => c.path.includes('/sreproposals'))).toBe(false);
  });

  it('defaults to actionable, newest first, and every row links to its review', async () => {
    renderApp({ path: '/proposals', backend: listBackend(ALL) });
    await screen.findByRole('table');
    expect(rowNames()).toEqual(['open-one', 'risky-one', 'agent-note', 'git-awaiting', 'git-failed-render']);
    const link = within(screen.getByRole('table')).getByRole('link', { name: 'open-one' });
    expect(link.getAttribute('href')).toBe('/proposals/open-one');
  });

  it('keeps a started proposal actionable past its expiry and shows how far it got', async () => {
    const created = agoIso(3_600_000);
    const failed = { execution: { results: [{ index: 0, outcome: 'Failed' }] } };
    const b = listBackend([
      view(startedProposal({ name: 'half-done', created })),
      view(proposal({ name: 'never-started', created, status: failed })),
    ]);
    b.on('GET', '/api/config', configBody(60));
    renderApp({ path: '/proposals', backend: b });
    await waitFor(() => expect(rowNames()).toEqual(['half-done']));
    expect(within(screen.getByRole('table')).getByText('Waiting for you: 1 of 2 applied')).toBeTruthy();
  });

  it('filters: high risk, awaiting approval, finished, all', async () => {
    renderApp({ path: '/proposals', backend: listBackend(ALL) });
    await screen.findByRole('table');
    const show = screen.getByLabelText('Show');
    fireEvent.change(show, { target: { value: 'highrisk' } });
    await waitFor(() => expect(rowNames()).toEqual(['risky-one', 'git-failed-render']));
    fireEvent.change(show, { target: { value: 'awaiting' } });
    await waitFor(() => expect(rowNames()).toEqual(['git-awaiting']));
    fireEvent.change(show, { target: { value: 'finished' } });
    await waitFor(() => expect(rowNames()).toEqual(['done-one']));
    fireEvent.change(show, { target: { value: 'all' } });
    await waitFor(() => expect(rowNames()).toHaveLength(6));
    fireEvent.change(screen.getByLabelText('Type'), { target: { value: 'Git' } });
    await waitFor(() => expect(rowNames()).toEqual(['git-awaiting', 'git-failed-render']));
  });

  it('T11 UT20 a red High risk flag with every reason in plain language is on every flagged row, and the count is always visible', async () => {
    renderApp({ path: '/proposals', backend: listBackend(ALL) });
    await screen.findByRole('table');
    const count = document.querySelector('.high-risk-count') as HTMLElement;
    expect(count.textContent).toContain('High-risk proposals: 2');
    const row = within(screen.getByRole('table')).getByRole('rowheader', { name: 'risky-one' }).closest('tr') as HTMLElement;
    expect(row.textContent).toContain('High risk');
    expect(row.textContent).toContain(MUST_CHANGE.explanation);
    expect(row.textContent).toContain(SECRET.explanation);
    expect(row.querySelector('.danger-icon')).toBeTruthy();
    const failed = within(screen.getByRole('table')).getByRole('rowheader', { name: 'git-failed-render' }).closest('tr') as HTMLElement;
    expect(failed.textContent).toContain('The render failed (TooLarge), and a failed render is high risk.');
    fireEvent.change(screen.getByLabelText('Show'), { target: { value: 'finished' } });
    await waitFor(() => expect(rowNames()).toEqual(['done-one']));
    expect(countText()).toContain('High-risk proposals: 2');
  });

  it('T11 a proposal created directly, with no riskExplanation, is flagged and counted; the agent’s riskExplanation alone is not', async () => {
    renderApp({ path: '/proposals', backend: listBackend([view(proposal({ name: 'note-only', spec: { riskExplanation: 'scary' } })), riskyView(proposal({ name: 'direct' }), [SECRET])]) });
    await screen.findByRole('table');
    expect(countText()).toContain('High-risk proposals: 1');
    const direct = screen.getByRole('rowheader', { name: 'direct' }).closest('tr') as HTMLElement;
    expect(direct.textContent).toContain('High risk');
    expect(direct.textContent).toContain(SECRET.explanation);
    const note = screen.getByRole('rowheader', { name: 'note-only' }).closest('tr') as HTMLElement;
    expect(note.textContent).not.toContain('High risk');
    expect(note.textContent).not.toContain('scary');
    fireEvent.change(screen.getByLabelText('Show'), { target: { value: 'highrisk' } });
    await waitFor(() => expect(rowNames()).toEqual(['direct']));
  });

  it('the count says it is evaluated by kaddie-ui now, with no talk of stored fields', async () => {
    renderApp({ path: '/proposals', backend: listBackend(ALL) });
    await screen.findByRole('table');
    expect(countText()).toContain('Evaluated by kaddie-ui just now');
    expect(document.body.textContent).not.toMatch(/stored fields|what the proposals store/);
  });

  it('shows the count as zero rather than hiding it', async () => {
    renderApp({ path: '/proposals', backend: listBackend([OPEN]) });
    await screen.findByRole('table');
    expect(countText()).toContain('High-risk proposals: 0');
  });

  it('an expired proposal is not actionable', async () => {
    const b = listBackend([view(proposal({ name: 'old-one', created: agoIso(7_200_000) })), OPEN]);
    b.on('GET', '/api/config', configBody(60));
    renderApp({ path: '/proposals', backend: b });
    await screen.findByRole('table');
    expect(rowNames()).toEqual(['open-one']);
    fireEvent.change(screen.getByLabelText('Show'), { target: { value: 'all' } });
    await waitFor(() => expect(rowNames()).toContain('old-one'));
    expect(screen.getByRole('rowheader', { name: 'old-one' }).closest('tr')?.textContent).toContain('Expired');
  });

  it('pages with a continue token instead of an unbounded list', async () => {
    const b = listBackend([OPEN], { next: 'page2' });
    renderApp({ path: '/proposals', backend: b });
    await screen.findByRole('table');
    expect(b.callsTo('GET', LIST_PATH)[0]?.search.get('limit')).toBe('100');
    expect(countText()).toContain('so far');
    fireEvent.click(screen.getByRole('button', { name: 'Load more proposals' }));
    await waitFor(() => expect(rowNames()).toContain('second-page'));
    expect(b.callsTo('GET', LIST_PATH)[1]?.search.get('continue')).toBe('page2');
  });

  it('the count is over everything loaded, and a flagged proposal on a later page is counted', async () => {
    const b = defaultBackend().on('GET', LIST_PATH, (c) =>
      c.search.get('continue') === 'page2' ? { items: [riskyView(proposal({ name: 'late', created: agoIso(500) }), [SECRET])] } : { items: [OPEN], continue: 'page2' },
    );
    renderApp({ path: '/proposals', backend: b });
    await screen.findByRole('table');
    expect(countText()).toContain('High-risk proposals: 0 so far');
    fireEvent.click(screen.getByRole('button', { name: 'Load more proposals' }));
    await waitFor(() => expect(countText()).toContain('High-risk proposals: 1.'));
  });

  it('a viewer who may not list proposals gets the missing permission, never a blank view', async () => {
    const b = defaultBackend().on('GET', LIST_PATH, apiError(403, 'Forbidden', 'you are not allowed to read this proposal'));
    renderApp({ path: '/proposals', backend: b });
    expect(await screen.findByText('You lack list on sreproposals.kaddie.org in kaddie-system')).toBeTruthy();
  });

  it('a failed read shows the error and Retry', async () => {
    let n = 0;
    const b = defaultBackend().on('GET', LIST_PATH, () => (++n === 1 ? apiError(502, 'UpstreamError', 'apiserver down') : { items: [OPEN] }));
    renderApp({ path: '/proposals', backend: b });
    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }));
    await screen.findByRole('table');
  });

  it('WCAG 2.1 AA: the proposal list with flagged rows has no automated violations', async () => {
    const { container } = renderApp({ path: '/proposals?filter=all', backend: listBackend(ALL) });
    await screen.findByRole('table');
    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'] },
      rules: { 'color-contrast': { enabled: false } },
    });
    expect(results.violations.map((v) => `${v.id}: ${v.help}`)).toEqual([]);
  });
});
