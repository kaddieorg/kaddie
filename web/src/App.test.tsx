import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { apiError, basicRecords, defaultBackend, renderApp, serveSession, SESSION_ID, summary } from './test/harness';

afterEach(() => vi.restoreAllMocks());

function backendWithSession() {
  const b = defaultBackend();
  serveSession(b, { summary: summary(), records: basicRecords() });
  b.on('GET', /^\/api\/sessions\/[^/]+\/follow$/, new Response(new ReadableStream({ start() {} }), { status: 200, headers: { 'Content-Type': 'text/event-stream' } }));
  return b;
}

describe('routes', () => {
  const v1 = [
    ['/', 'Sessions'],
    ['/sessions', 'Sessions'],
    ['/sessions?source=Human&namespace=prod', 'Sessions'],
    [`/sessions/${SESSION_ID}`, 'Why is payments crashlooping?'],
    ['/proposals', 'Proposals'],
    ['/proposals/fix-web', 'Proposal fix-web'],
    ['/system', 'System'],
    ['/scope', 'Read-scope manager'],
    ['/triggers', 'Trigger workbench'],
    ['/triggers/nightly?tab=instances', 'Trigger nightly'],
  ] as const;
  const notInRelease = [
    ['/resources/apps/v1/deployments/prod/web', 'Resource view'],
    ['/timeline?namespace=prod', 'Agent change timeline'],
    ['/recurrence', 'Recurrence view'],
    ['/policy', 'Policy viewer'],
    ['/policy/no-privileged', 'Protection'],
    ['/policy/simulate', 'Policy simulator'],
  ] as const;

  it.each(v1)('UT26 %s opens for an authorized viewer', async (path, heading) => {
    renderApp({ path, backend: backendWithSession() });
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeTruthy();
  });

  it.each(notInRelease)('UT26 %s says it is not in this release instead of a blank page', async (path, heading) => {
    renderApp({ path });
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeTruthy();
    expect(screen.getByText('This view is not in this release.')).toBeTruthy();
  });

  it('an address with no page says so', async () => {
    renderApp({ path: '/nope/at/all' });
    expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeTruthy();
  });

  it('UT26 an unauthorized deep link to a session shows the permission message, never a blank page', async () => {
    const b = defaultBackend().on('GET', `/api/sessions/${SESSION_ID}`, apiError(403, 'VisibilityDenied', 'visibility denied: get pods/log in prod'));
    renderApp({ path: `/sessions/${SESSION_ID}?seq=4`, backend: b });
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toContain("You don't have access to open this session.");
    expect(alert.textContent).toContain('VisibilityDenied');
    expect(alert.textContent).toContain('get on pods/log in each namespace');
    expect(alert.textContent).toContain('visibility denied: get pods/log in prod');
    expect(within(alert).queryByRole('button', { name: 'Retry' })).toBeNull();
    expect(screen.getByRole('navigation', { name: 'Main' })).toBeTruthy();
  });

  it('a missing session says so', async () => {
    const b = defaultBackend().on('GET', `/api/sessions/${SESSION_ID}`, apiError(404, 'NotFound', 'not found'));
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    expect((await screen.findByRole('alert')).textContent).toContain('NotFound');
  });

  it('a signed-out deep link shows sign-in and keeps the URL to return to', async () => {
    renderApp({ path: `/sessions/${SESSION_ID}?seq=4`, signedIn: false });
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeTruthy();
    expect(screen.queryByRole('navigation', { name: 'Main' })).toBeNull();
  });

  it('a 401 from any call asks the viewer to sign in again', async () => {
    const b = defaultBackend().on('GET', '/api/sessions', apiError(401, 'Unauthenticated', 'token expired'));
    renderApp({ path: '/sessions', backend: b });
    expect(await screen.findByText('Your sign-in expired. Sign in again to continue where you were.')).toBeTruthy();
  });

  it('shows who is signed in and marks the current page in the navigation', async () => {
    renderApp({ path: '/system' });
    expect(await screen.findByText('alice')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'System' }).getAttribute('aria-current')).toBe('page');
    expect(screen.getByRole('link', { name: 'Sessions' }).getAttribute('aria-current')).toBeNull();
    fireEvent.click(screen.getByRole('link', { name: 'Proposals' }));
    expect(await screen.findByRole('heading', { name: 'Proposals' })).toBeTruthy();
  });

  it('uses the React Router v7 behaviour, so no future-flag warning is printed', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    renderApp({ path: '/sessions' });
    await screen.findByRole('heading', { name: 'Sessions' });
    await waitFor(() => expect(screen.queryByText('Loading sessions…')).toBeNull());
    expect(warn.mock.calls.filter((c) => String(c[0]).includes('React Router Future Flag'))).toEqual([]);
  });

  it('shows the kill-switch banner on every page', async () => {
    const b = defaultBackend().on('GET', '/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default', {
      spec: { mode: 'Halted', reason: 'incident 42', changedBy: 'bob' },
    });
    renderApp({ path: '/proposals', backend: b });
    expect((await screen.findByRole('status')).textContent).toContain('Halted: incident 42 (changed by bob)');
  });
});
