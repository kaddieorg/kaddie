import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { readTheme, saveTheme } from '../prefs/theme';
import { apiError, defaultBackend, renderApp, SRECONFIG_PATH } from '../test/harness';
import { createServices } from '../services';
import { AuthController } from './controller';
import { TokenStore } from './tokens';

const pending = () => JSON.parse(window.sessionStorage.getItem('kaddie.pkce') ?? 'null') as {
  state: string;
  nonce: string;
  verifier: string;
  redirectURI: string;
  returnTo: string;
};

function tokenResponse(over: Record<string, unknown> = {}) {
  return { idToken: 'kube-token-abc', refreshToken: 'refresh-1', expiresAt: Math.floor((Date.now() + 3_600_000) / 1000), ...over };
}

const idb = { open: vi.fn() };
let setItem: ReturnType<typeof vi.spyOn>;
beforeEach(() => {
  idb.open.mockClear();
  vi.stubGlobal('indexedDB', idb);
  setItem = vi.spyOn(Storage.prototype, 'setItem');
});

function expectNoPersistentStorage() {
  expect(window.localStorage.length).toBe(0);
  expect(document.cookie).toBe('');
  expect(idb.open).not.toHaveBeenCalled();
  for (const ctx of setItem.mock.contexts) expect(ctx).toBe(window.sessionStorage);
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('sign-in', () => {
  it('UT4 a signed-out deep link shows sign-in, then PKCE S256 with state, nonce and verifier kept only in sessionStorage', async () => {
    const { navigate, backend } = renderApp({ path: '/sessions/ses_x?seq=3', signedIn: false });
    fireEvent.click(await screen.findByRole('button', { name: 'Sign in' }));
    await waitFor(() => expect(navigate).toHaveBeenCalled());

    const url = new URL(navigate.mock.calls[0]?.[0] as string);
    expect(url.origin + url.pathname).toBe('https://issuer.test/authorize');
    expect(url.searchParams.get('response_type')).toBe('code');
    expect(url.searchParams.get('client_id')).toBe('kaddie-ui');
    expect(url.searchParams.get('redirect_uri')).toBe('http://localhost/auth/callback');
    expect(url.searchParams.get('scope')).toBe('openid email groups');
    expect(url.searchParams.get('code_challenge_method')).toBe('S256');
    const p = pending();
    expect(url.searchParams.get('state')).toBe(p.state);
    expect(url.searchParams.get('nonce')).toBe(p.nonce);
    expect(url.searchParams.get('code_challenge')).not.toBe(p.verifier);
    expect(p.returnTo).toBe('/sessions/ses_x?seq=3');
    expect(url.toString()).not.toContain(p.verifier);
    expect(backend.callsTo('GET', '/api/config')).toHaveLength(1);
    expectNoPersistentStorage();
  });

  it('UT4 the callback posts code, verifier, redirect URI and nonce, keeps tokens in sessionStorage only, and returns to the deep link', async () => {
    const first = renderApp({ path: '/sessions/ses_x?seq=3', signedIn: false });
    fireEvent.click(await screen.findByRole('button', { name: 'Sign in' }));
    await waitFor(() => expect(first.navigate).toHaveBeenCalled());
    const p = pending();
    first.unmount();

    const backend = defaultBackend().on('POST', '/api/auth/callback', tokenResponse());
    const app = renderApp({ path: `/auth/callback?code=c0de&state=${p.state}`, signedIn: false, backend });
    // Back on the deep link: the Sessions page, on that session.
    await waitFor(() => expect(app.services.ui.get().lastSession).toBe('ses_x'));
    await waitFor(() => expect(backend.callsTo('GET', SRECONFIG_PATH).length).toBeGreaterThan(0));

    expect(backend.callsTo('POST', '/api/auth/callback')[0]?.body).toEqual({
      code: 'c0de',
      codeVerifier: p.verifier,
      redirectURI: 'http://localhost/auth/callback',
      nonce: p.nonce,
    });
    expect(window.sessionStorage.getItem('kaddie.pkce')).toBeNull();
    // Tokens live under one key. The only other key is what the person has open (state/ui.ts), which holds no token.
    expect(Object.keys(window.sessionStorage).sort()).toEqual(['kaddie.tokens', 'kaddie.ui']);
    expect(window.sessionStorage.getItem('kaddie.ui')).not.toContain('kube-token-abc');
    expect(app.services.tokens.idToken()).toBe('kube-token-abc');
    expect(backend.callsTo('GET', SRECONFIG_PATH)[0]?.headers.authorization).toBe('Bearer kube-token-abc');
    expectNoPersistentStorage();
  });

  it('refuses a sign-in response whose expiry is not a positive number of seconds, and a stored token without expiresAtMs counts as signed out', async () => {
    for (const bad of [undefined, '2026-12-06T10:00:00Z', 0, -5]) {
      const tokens = new TokenStore(null);
      const storage = { getItem: () => JSON.stringify({ state: 's', nonce: 'n', verifier: 'v', redirectURI: 'http://localhost/auth/callback', returnTo: '/' }), removeItem: () => undefined, setItem: () => undefined } as unknown as Storage;
      const fetchFn = vi.fn(async () => new Response(JSON.stringify({ idToken: 'kube-token-abc', expiresAt: bad }), { status: 200 }));
      const auth = new AuthController({ tokens, storage, fetchFn: fetchFn as never });
      await expect(auth.completeSignIn(new URLSearchParams('code=c&state=s'))).rejects.toMatchObject({ code: 'BadTokenResponse' });
      expect(tokens.get()).toBeNull();
    }
    window.sessionStorage.setItem('kaddie.tokens', JSON.stringify({ idToken: 'old', expiresAt: Date.now() + 60_000 }));
    expect(new TokenStore(window.sessionStorage).get()).toBeNull();
  });

  it('UT4 a reload keeps the sign-in from sessionStorage', async () => {
    const a = renderApp({ path: '/settings/system' });
    expect(a.services.tokens.get()).not.toBeNull();
    a.unmount();
    renderApp({ path: '/settings/system', signedIn: false });
    await waitFor(() => expect(document.title).toBe('System · Kaddie'));
    expect(screen.getByRole('navigation', { name: 'Main' })).toBeTruthy();
  });

  it('UT4 sign-out clears memory and sessionStorage, ends the provider session and shows signed out', async () => {
    const backend = defaultBackend().on('POST', '/api/auth/logout', { endSessionURL: 'https://issuer.test/logout?x=1' });
    const { services, navigate } = renderApp({ path: '/settings/general', backend });
    expect(Object.keys(window.sessionStorage)).toContain('kaddie.tokens');
    fireEvent.click(screen.getByRole('button', { name: 'Close the drawer' }));
    expect(Object.keys(window.sessionStorage)).toContain('kaddie.ui');
    const signOut = await screen.findByRole('button', { name: 'Sign out' });
    await act(async () => void fireEvent.click(signOut));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('https://issuer.test/logout?x=1'));

    expect(window.sessionStorage.length).toBe(0);
    expect(services.tokens.get()).toBeNull();
    expect(backend.callsTo('POST', '/api/auth/logout')[0]?.body).toEqual({ idToken: 'kube-token-123', postLogoutRedirectURI: 'http://localhost/' });
    expect(await screen.findByText('You are signed out.')).toBeTruthy();
    expectNoPersistentStorage();
  });

  it('UT4 sign-out never navigates to a non-http end-session URL', async () => {
    const backend = defaultBackend().on('POST', '/api/auth/logout', { endSessionURL: 'javascript:alert(1)' });
    const { navigate, services } = renderApp({ path: '/settings/general', backend });
    const signOut = await screen.findByRole('button', { name: 'Sign out' });
    await act(async () => void fireEvent.click(signOut));
    await waitFor(() => expect(backend.callsTo('POST', '/api/auth/logout')).toHaveLength(1));
    await waitFor(() => expect(services.tokens.get()).toBeNull());
    expect(navigate).not.toHaveBeenCalled();
  });

  it('UT4 a callback whose state does not match is refused and no token is stored', async () => {
    window.sessionStorage.setItem('kaddie.pkce', JSON.stringify({ state: 'right', nonce: 'n', verifier: 'v', redirectURI: 'http://localhost/auth/callback', returnTo: '/' }));
    const backend = defaultBackend();
    const { services } = renderApp({ path: '/auth/callback?code=c&state=wrong', signedIn: false, backend });
    expect(await screen.findByText('Sign-in failed')).toBeTruthy();
    expect(backend.callsTo('POST', '/api/auth/callback')).toHaveLength(0);
    expect(services.tokens.get()).toBeNull();
    expect(window.sessionStorage.getItem('kaddie.pkce')).toBeNull();
  });

  it('UT4 the identity provider\'s error is shown as text', async () => {
    window.sessionStorage.setItem('kaddie.pkce', JSON.stringify({ state: 's', nonce: 'n', verifier: 'v', redirectURI: 'http://localhost/auth/callback', returnTo: '/' }));
    const { container } = renderApp({
      path: '/auth/callback?error=access_denied&error_description=%3Cimg%20src%3Dx%3E%20no%20access&state=s',
      signedIn: false,
    });
    expect(await screen.findByText('access_denied')).toBeTruthy();
    expect(container.textContent).toContain('<img src=x> no access');
    expect(container.querySelector('img')).toBeNull();
  });

  it('a code exchange refused by kaddie-ui shows its error and offers another try', async () => {
    window.sessionStorage.setItem('kaddie.pkce', JSON.stringify({ state: 's', nonce: 'n', verifier: 'v', redirectURI: 'http://localhost/auth/callback', returnTo: '/' }));
    const backend = defaultBackend().on('POST', '/api/auth/callback', apiError(401, 'Unauthenticated', 'the ID token could not be verified'));
    renderApp({ path: '/auth/callback?code=c&state=s', signedIn: false, backend });
    expect(await screen.findByText('the ID token could not be verified')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeTruthy();
  });

  it('never returns to another origin after sign-in', async () => {
    const first = renderApp({ path: '/', signedIn: false });
    fireEvent.click(await screen.findByRole('button', { name: 'Sign in' }));
    await waitFor(() => expect(first.navigate).toHaveBeenCalled());
    const p = pending();
    first.unmount();
    window.sessionStorage.setItem('kaddie.pkce', JSON.stringify({ ...p, returnTo: '//evil.example/x' }));
    const backend = defaultBackend().on('POST', '/api/auth/callback', tokenResponse());
    const { container } = renderApp({ path: `/auth/callback?code=c&state=${p.state}`, signedIn: false, backend });
    await screen.findByRole('heading', { name: 'Cluster' });
    expect(container.textContent).not.toContain('evil.example');
  });

  it('forwards login_hint to the provider and not into the return path', async () => {
    const { navigate } = renderApp({ path: '/sessions?login_hint=bob', signedIn: false });
    fireEvent.click(await screen.findByRole('button', { name: 'Sign in' }));
    await waitFor(() => expect(navigate).toHaveBeenCalled());
    expect(new URL(navigate.mock.calls[0]?.[0] as string).searchParams.get('login_hint')).toBe('bob');
    expect(pending().returnTo).toBe('/sessions');
  });
});

describe('token refresh', () => {
  function refreshing(opts: { refresh: ReturnType<typeof defaultBackend> }) {
    const services = createServices({ storage: window.sessionStorage, fetchFn: opts.refresh.fetch, navigate: vi.fn(), origin: () => 'http://localhost' });
    return services;
  }

  it('UT4 refreshes a minute before the token expires and keeps the new tokens in the store and sessionStorage', async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-06T10:00:00Z'));
    const backend = defaultBackend().on('POST', '/api/auth/refresh', (c) => ({
      idToken: 'kube-token-2',
      expiresAt: Math.floor((Date.now() + 3_600_000) / 1000),
      refreshToken: (c.body as { refreshToken: string }).refreshToken + '+',
    }));
    const { tokens } = refreshing({ refresh: backend });
    tokens.set({ idToken: 'kube-token-1', refreshToken: 'r1', expiresAtMs: Date.now() + 5 * 60_000 });

    await vi.advanceTimersByTimeAsync(3 * 60_000);
    expect(backend.callsTo('POST', '/api/auth/refresh')).toHaveLength(0);
    await vi.advanceTimersByTimeAsync(2 * 60_000);
    expect(backend.callsTo('POST', '/api/auth/refresh')[0]?.body).toEqual({ refreshToken: 'r1' });
    expect(tokens.idToken()).toBe('kube-token-2');
    expect(tokens.get()?.refreshToken).toBe('r1+');
    expect(JSON.parse(window.sessionStorage.getItem('kaddie.tokens') ?? '{}')).toMatchObject({ idToken: 'kube-token-2' });
    expectNoPersistentStorage();
  });

  it('UT4 a refresh the provider refuses sends the viewer to sign-in and clears everything', async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-06T10:00:00Z'));
    const backend = defaultBackend().on('POST', '/api/auth/refresh', apiError(401, 'Unauthenticated', 'refresh token revoked'));
    const { tokens } = refreshing({ refresh: backend });
    tokens.set({ idToken: 'kube-token-1', refreshToken: 'r1', expiresAtMs: Date.now() + 2 * 60_000 });
    await vi.advanceTimersByTimeAsync(2 * 60_000);
    expect(tokens.get()).toBeNull();
    expect(tokens.signedOutReason()).toBe('expired');
    expect(window.sessionStorage.length).toBe(0);
  });

  it('a token without a refresh token is never refreshed, and an expired mirrored token is dropped on start', async () => {
    const backend = defaultBackend();
    window.sessionStorage.setItem('kaddie.tokens', JSON.stringify({ idToken: 'old', expiresAtMs: Date.now() - 1000 }));
    const { auth, tokens } = refreshing({ refresh: backend });
    await auth.resume();
    expect(tokens.get()).toBeNull();
    expect(backend.callsTo('POST', '/api/auth/refresh')).toHaveLength(0);
  });
});

describe('storage', () => {
  it('UT4 no source file outside tests touches localStorage, IndexedDB or cookies, but for the theme choice', () => {
    const files = import.meta.glob('/src/**/*.{ts,tsx}', { query: '?raw', import: 'default', eager: true }) as Record<string, string>;
    const offenders = Object.entries(files)
      .filter(([f]) => !/\.test\.tsx?$/.test(f) && !f.startsWith('/src/test/') && f !== '/src/test-setup.ts')
      .filter(([, text]) => /localStorage|indexedDB|document\.cookie/.test(text.replace(/\/\/.*$/gm, '').replace(/\/\*[\s\S]*?\*\//g, '')))
      .map(([f]) => f);
    // The light/dark choice is the one thing kept in localStorage: a display preference, set on Settings, General.
    expect(offenders).toEqual(['/src/prefs/theme.ts']);
    saveTheme('dark');
    expect(Object.keys(window.localStorage)).toEqual(['kaddie-theme']);
    expect(window.localStorage.getItem('kaddie-theme')).toBe('dark');
    expect(readTheme()).toBe('dark');
    saveTheme('system');
    expect(document.documentElement.dataset.theme).toBeUndefined();
  });
});
