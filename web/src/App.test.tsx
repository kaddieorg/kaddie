import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { apiError, defaultBackend, kubeForbidden, kubeNotFound, renderApp, SRECONFIG_PATH, sreConfig } from './test/harness';

afterEach(() => vi.restoreAllMocks());

const band = () => document.getElementById('band')!;
const drawer = () => document.getElementById('drawer')!;

describe('the frame', () => {
  const pages = [
    ['/', 'Cluster', 'Cluster · Kaddie'],
    ['/cluster?ns=payments', 'Cluster', 'Cluster · Kaddie'],
    ['/sessions', 'Sessions', 'Sessions · Kaddie'],
    ['/settings/general', 'Settings', 'General · Kaddie'],
    ['/settings/scope', 'Settings', 'Read access · Kaddie'],
    ['/settings', 'Settings', 'General · Kaddie'],
  ] as const;

  it.each(pages)('UT26 %s opens with its title in the band', async (path, title, tab) => {
    renderApp({ path });
    await waitFor(() => expect(within(band()).getByText(title)).toBeTruthy());
    /* The frame is there at once. A page that is fetched names the tab once it is in. */
    await waitFor(() => expect(document.title).toBe(tab));
    expect(screen.getByRole('navigation', { name: 'Main' })).toBeTruthy();
  });

  it.each(['/nope/at/all', '/proposals/fix-web', '/triggers/nightly', '/scope', '/policy', '/timeline', '/recurrence', '/resources/apps/v1/deployments/prod/web', '/system'])(
    '%s is not a page any more: it opens the Cluster page',
    async (path) => {
      renderApp({ path });
      expect(await within(band()).findByRole('heading', { level: 1, name: 'Cluster' })).toBeTruthy();
      expect(screen.getByRole('button', { name: 'Cluster' }).getAttribute('aria-current')).toBe('page');
    },
  );

  it('the frame is drawn before any read returns', () => {
    const b = defaultBackend();
    b.on('GET', '/api/config', () => new Promise<never>(() => undefined));
    b.on('GET', SRECONFIG_PATH, () => new Promise<never>(() => undefined));
    b.on('GET', '/api/whoami', () => new Promise<never>(() => undefined));
    renderApp({ path: '/', backend: b });
    expect(within(band()).getByRole('heading', { name: 'Cluster' })).toBeTruthy();
    expect(screen.getByRole('combobox', { name: 'Find an object or a namespace' })).toBeTruthy();
    expect(screen.getByRole('tab', { name: 'Feed' })).toBeTruthy();
  });

  it('a signed-out deep link shows sign-in, and a 401 from any call asks the viewer to sign in again', async () => {
    renderApp({ path: '/sessions/ses_1?change=x', signedIn: false });
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeTruthy();
    expect(screen.queryByRole('navigation', { name: 'Main' })).toBeNull();

    const b = defaultBackend().on('GET', SRECONFIG_PATH, apiError(401, 'Unauthenticated', 'token expired'));
    renderApp({ path: '/settings/general', backend: b });
    expect(await screen.findByText('Your sign-in expired. Sign in again to continue where you were.')).toBeTruthy();
  });

  it('marks the current page, and the gear and Sessions come back to where the person was', async () => {
    renderApp({ path: '/settings/limits' });
    const gear = screen.getByRole('button', { name: 'Settings' });
    expect(gear.getAttribute('aria-current')).toBe('page');
    fireEvent.click(screen.getByRole('button', { name: 'Cluster' }));
    expect(await within(band()).findByRole('heading', { name: 'Cluster' })).toBeTruthy();
    expect(gear.getAttribute('aria-current')).toBeNull();
    fireEvent.click(gear);
    await waitFor(() => expect(document.title).toBe('Limits · Kaddie'));
  });

  it('uses the React Router v7 behaviour, so no future-flag warning is printed', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    renderApp({ path: '/sessions' });
    await within(band()).findByRole('heading', { name: 'Sessions' });
    expect(warn.mock.calls.filter((c) => String(c[0]).includes('React Router Future Flag'))).toEqual([]);
  });
});

describe('the drawer', () => {
  it('starts open on the Feed from 1100 px wide, and its tabs stand in for the band buttons', () => {
    renderApp({ path: '/', width: 1100 });
    expect(drawer().hidden).toBe(false);
    expect(screen.getByRole('tab', { name: 'Feed' }).getAttribute('aria-selected')).toBe('true');
    expect(document.body.classList.contains('with-drawer')).toBe(true);
    expect(document.getElementById('feedbtn')!.getAttribute('aria-expanded')).toBe('true');
  });

  it('starts closed below 1100 px, and each band button opens its own tab', () => {
    renderApp({ path: '/', width: 1099 });
    expect(drawer().hidden).toBe(true);
    expect(document.body.classList.contains('with-drawer')).toBe(false);
    fireEvent.click(document.getElementById('askbtn')!);
    expect(drawer().hidden).toBe(false);
    expect(screen.getByRole('tab', { name: 'Ask Kaddie' }).getAttribute('aria-selected')).toBe('true');
    expect(document.getElementById('feedpane')!.hidden).toBe(true);
  });

  it('a closing drawer keeps the tab it had in front, so it slides away with its contents', () => {
    renderApp({ path: '/' });
    fireEvent.click(screen.getByRole('tab', { name: 'Ask Kaddie' }));
    fireEvent.click(screen.getByRole('button', { name: 'Close the drawer' }));
    expect(drawer().hidden).toBe(true);
    expect(document.getElementById('askpane')!.hidden).toBe(false);
    expect(document.getElementById('feedpane')!.hidden).toBe(true);
  });

  it('Sessions has no drawer and neither button, and what was open comes back on leaving', async () => {
    renderApp({ path: '/' });
    fireEvent.click(screen.getByRole('tab', { name: 'Ask Kaddie' }));
    fireEvent.click(screen.getByRole('button', { name: 'Sessions' }));
    await within(band()).findByRole('heading', { name: 'Sessions' });
    expect(drawer().hidden).toBe(true);
    expect(document.getElementById('feedbtn')!.hidden).toBe(true);
    expect(document.getElementById('askbtn')!.hidden).toBe(true);
    expect(document.body.classList.contains('plain')).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Cluster' }));
    await within(band()).findByRole('heading', { name: 'Cluster' });
    expect(drawer().hidden).toBe(false);
    expect(screen.getByRole('tab', { name: 'Ask Kaddie' }).getAttribute('aria-selected')).toBe('true');
  });

  it('what was open survives a reload, in this browser', () => {
    const first = renderApp({ path: '/' });
    fireEvent.click(screen.getByRole('button', { name: 'Close the drawer' }));
    first.unmount();
    renderApp({ path: '/' });
    expect(drawer().hidden).toBe(true);
  });
});

describe('what is kept in the browser', () => {
  it('an expired sign-in keeps the drawer, the namespaces and what was typed; signing out forgets them', async () => {
    const { services } = renderApp({ path: '/cluster?ns=payments' });
    fireEvent.click(screen.getByRole('tab', { name: 'Ask Kaddie' }));
    act(() => services.ui.set((s) => ({ ...s, drafts: { ...s.drafts, ask: 'Investigate Pod payments/checkout: ' } })));
    act(() => services.tokens.clear('expired'));
    expect(await screen.findByText('Your sign-in expired. Sign in again to continue where you were.')).toBeTruthy();
    expect(services.ui.get()).toMatchObject({ drawer: 'ask', ns: ['payments'], drafts: { ask: 'Investigate Pod payments/checkout: ' } });
    expect(window.sessionStorage.getItem('kaddie.ui')).toContain('Investigate Pod payments/checkout: ');

    act(() => services.tokens.clear('signed-out'));
    expect(services.ui.get()).toMatchObject({ drawer: 'feed', ns: [], drafts: { ask: '', sessions: '' } });
    expect(window.sessionStorage.getItem('kaddie.ui')).toBeNull();
  });
});

describe('the band', () => {
  it('says so on every page while Kaddie is not running, and the pill leads to General', async () => {
    const b = defaultBackend().on('GET', SRECONFIG_PATH, sreConfig('ExecutionPaused', { reason: 'incident 42', changedBy: 'bob' }));
    renderApp({ path: '/sessions', backend: b });
    const pill = await within(band()).findByRole('button', { name: 'Changes paused' });
    fireEvent.click(pill);
    await waitFor(() => expect(document.title).toBe('General · Kaddie'));
    expect(within(band()).getByRole('button', { name: 'Changes paused' })).toBeTruthy();
  });

  it('a cluster with no SREConfig is halted, and a running one shows no pill', async () => {
    const b = defaultBackend().on('GET', SRECONFIG_PATH, kubeNotFound('sreconfigs "default"'));
    const halted = renderApp({ path: '/', backend: b });
    expect(await within(band()).findByRole('button', { name: 'Halted' })).toBeTruthy();
    halted.unmount();
    const { backend } = renderApp({ path: '/' });
    await waitFor(() => expect(backend.callsTo('GET', SRECONFIG_PATH).length).toBeGreaterThan(0));
    expect(within(band()).queryByRole('button', { name: /Halted|Changes paused|Running/ })).toBeNull();
  });

  it('draws the cluster name only when /api/config has one, and never the words "Sample data"', async () => {
    const without = renderApp({ path: '/' });
    await waitFor(() => expect(without.backend.callsTo('GET', '/api/config').length).toBeGreaterThan(0));
    expect(document.querySelector('.cluster')).toBeNull();
    without.unmount();
    const b = defaultBackend();
    b.on('GET', '/api/config', { inboxRefreshSeconds: 30, clusterName: 'prod-eu-1' });
    renderApp({ path: '/', backend: b });
    expect(await screen.findByText('prod-eu-1')).toBeTruthy();
    expect(document.body.textContent).not.toContain('Sample data');
  });
});

describe('the namespace picker', () => {
  const openPicker = async () => {
    fireEvent.click(screen.getByRole('button', { name: 'All namespaces' }));
    return screen.findByRole('checkbox', { name: 'payments' });
  };

  it('lists the namespaces the viewer can list, narrows as you type, and says when nothing matches', async () => {
    renderApp({ path: '/' });
    await openPicker();
    expect(screen.getAllByRole('checkbox').map((c) => c.getAttribute('aria-label'))).toEqual(['payments', 'storefront']);
    fireEvent.change(screen.getByRole('textbox', { name: 'Find a namespace' }), { target: { value: 'store' } });
    expect(screen.getAllByRole('checkbox').map((c) => c.getAttribute('aria-label'))).toEqual(['storefront']);
    fireEvent.change(screen.getByRole('textbox', { name: 'Find a namespace' }), { target: { value: 'zzz' } });
    expect(screen.getByText('No namespace is called “zzz”.')).toBeTruthy();
  });

  it('a pick becomes a chip, and Clear appears with two', async () => {
    renderApp({ path: '/' });
    fireEvent.click(await openPicker());
    expect(screen.getByRole('button', { name: 'Remove payments' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Namespaces' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Clear' })).toBeNull();
    fireEvent.click(screen.getByRole('checkbox', { name: 'storefront' }));
    fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
    expect(screen.getByRole('button', { name: 'All namespaces' })).toBeTruthy();
  });

  it('an address that names namespaces picks them, and the choice holds on Settings', async () => {
    renderApp({ path: '/cluster?ns=storefront' });
    expect(await screen.findByRole('button', { name: 'Remove storefront' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Settings' }));
    await waitFor(() => expect(document.title).toBe('General · Kaddie'));
    fireEvent.click(screen.getByRole('button', { name: 'Cluster' }));
    expect(await screen.findByRole('button', { name: 'Remove storefront' })).toBeTruthy();
  });

  it('says which permission is missing when the viewer may not list namespaces', async () => {
    const b = defaultBackend().on('GET', '/api/k8s/api/v1/namespaces', kubeForbidden('list', 'namespaces', ''));
    renderApp({ path: '/', backend: b });
    fireEvent.click(screen.getByRole('button', { name: 'All namespaces' }));
    expect(await screen.findByText('You can’t list namespaces in this cluster. Ask for the right to list namespaces.')).toBeTruthy();
  });

  it('Escape closes it and gives the focus back to its button', async () => {
    renderApp({ path: '/' });
    await openPicker();
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.queryByRole('checkbox', { name: 'payments' })).toBeNull();
    expect(document.activeElement?.id).toBe('nsbtn');
  });
});
