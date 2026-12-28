import { expect, expectAccessible, issuerURL, operator, signInAs, test, uiURL } from './fixtures';

// Read when the test runs, so that listing the specs needs no environment.
const csp = () => [
  "default-src 'self'",
  "connect-src 'self'",
  "img-src 'self' data:",
  "frame-ancestors 'none'",
  "base-uri 'none'",
  `form-action 'self' ${new URL(issuerURL()).origin}`,
  "frame-src 'none'",
].join('; ');

test('UT4 the CSP header is exactly the spec and the unauthenticated page is not blank', async ({ page, watch }) => {
  const res = await page.goto('/sessions');
  expect(res?.headers()['content-security-policy']).toBe(csp());
  expect(res?.headers()['referrer-policy']).toBe('no-referrer');
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible();
  await expectAccessible(page, 'the sign-in page');
  expect([...watch.origins()]).toEqual([new URL(uiURL()).origin]);
});

test('UT2 UT4 sign in, keep tokens only in sessionStorage, resist an injected script, sign out', async ({ page, watch, context }) => {
  await signInAs(page, operator(), '/sessions');
  await expect(page.getByRole('heading', { name: 'Sessions', level: 1, exact: true })).toBeVisible();
  await expectAccessible(page, 'the session list');

  expect(new URL(page.url()).pathname).toBe('/sessions');
  expect(page.url()).not.toMatch(/eyJ|id_token|access_token|code=/);

  const idToken = await page.evaluate(() => {
    const raw = window.sessionStorage.getItem('kaddie.tokens');
    return raw ? (JSON.parse(raw) as { idToken: string }).idToken : '';
  });
  expect(idToken.split('.')).toHaveLength(3);

  const storage = await page.evaluate(async () => ({
    local: Object.keys(window.localStorage),
    cookie: document.cookie,
    idb: (await indexedDB.databases()).map((d) => d.name),
    session: Object.keys(window.sessionStorage),
  }));
  expect(storage.local).toEqual([]);
  expect(storage.cookie).toBe('');
  expect(storage.idb).toEqual([]);
  // kaddie.ui is what the person has open (web/src/state/ui.ts). It holds no token.
  expect(storage.session.filter((k) => k !== 'kaddie.ui')).toEqual(['kaddie.tokens']);
  expect(await page.evaluate(() => window.sessionStorage.getItem('kaddie.ui') ?? '')).not.toContain(idToken);
  expect(await context.cookies()).toEqual([]);

  const ui = new URL(uiURL()).origin;
  for (const r of watch.requests()) {
    const origin = new URL(r.url).origin;
    if (origin !== ui) {
      expect(r.headers['authorization'], `Authorization sent to ${origin}`).toBeUndefined();
      expect(r.url, `a token in a URL sent to ${origin}`).not.toContain(idToken);
    }
    expect(r.url.startsWith(ui) ? new URL(r.url).search : '', `${r.url} carries a token`).not.toContain(idToken);
  }
  expect(watch.requests().some((r) => new URL(r.url).origin === ui && r.headers['authorization'] === `Bearer ${idToken}`)).toBe(true);
  expect(watch.requests().some((r) => r.url.startsWith(issuerURL() + '/authorize'))).toBe(true);

  watch.expectCspViolations();
  const ran = await page.evaluate(async () => {
    const s = document.createElement('script');
    s.textContent = 'window.__pwned = 1';
    document.body.appendChild(s);
    await new Promise((r) => setTimeout(r, 300));
    return (window as unknown as { __pwned?: number }).__pwned === 1;
  });
  expect(ran).toBe(false);
  expect((await watch.cspViolations()).join('\n')).toMatch(/script-src/);

  // Who is signed in, and Sign out, are on Settings, General.
  await page.locator('#nav-settings').click();
  await expect(page.getByRole('region', { name: 'Your access' })).toContainText(`oidc:${operator()}`);

  const before = watch.requests().length;
  const ended = page.waitForRequest((r) => r.url().startsWith(issuerURL() + '/logout'), { timeout: 15_000 });
  await page.getByRole('button', { name: 'Sign out' }).click();
  await ended;
  await page.waitForURL((u) => u.origin === ui);
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible();
  expect(await page.evaluate(() => Object.keys(window.sessionStorage))).toEqual([]);
  const after = watch.requests().slice(before);
  await page.reload();
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible();
  const reloaded = watch.requests().slice(before + after.length - 0);
  expect(reloaded.filter((r) => r.headers['authorization']).map((r) => r.url)).toEqual([]);
});
