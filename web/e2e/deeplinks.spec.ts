import type { Page } from '@playwright/test';

import { expect, operator, test, testCase, uiURL } from './fixtures';

// ui UT26 for the routes this release serves: every deep link of ui §7 goes
// through sign-in when signed out and lands on the same route, opens for a
// viewer who may read it, shows the §5.5 message for one who may not, and no
// URL the UI produces holds a token or content.

interface Case {
  session: string;
  proposal: string;
  /** Content the Go test planted in a message and a proposal, which must never reach a URL. */
  planted: string;
}

const nobody = (): string => process.env['KADDIE_NOBODY'] ?? 'nobody@example.com';

interface RouteCase {
  /** The route as a person would open it. */
  path: string;
  /** What an authorized viewer sees. */
  opens: (page: Page, c: Case) => Promise<void>;
  /** What a viewer with no RBAC sees: the §5.5 message, or the same page for a view that needs no permission. */
  denied?: (page: Page) => Promise<void>;
}

const heading = (name: string | RegExp) => async (page: Page) => {
  await expect(page.getByRole('heading', { level: 1, name })).toBeVisible();
};
/** A §5.5 message: the verb, the resource and where, and the kubectl line that checks it. */
const lacks = (resource: RegExp) => async (page: Page) => {
  // Inside the page: the system banner above it also names sreconfigs for a viewer who can't read it.
  const alert = page.locator('#main').getByRole('alert').filter({ hasText: /You lack/ }).first();
  await expect(alert).toBeVisible();
  await expect.soft(alert).toContainText(resource);
  await expect.soft(alert).toContainText(/kubectl auth can-i/);
};

const routesOf = (c: Case): RouteCase[] => [
  { path: '/', opens: heading('Inbox') },
  { path: '/sessions', opens: async (p) => { await heading('Sessions')(p); await expect(p.locator(`a[href^="/sessions/${c.session}"]`).first()).toBeVisible(); }, denied: lacks(/list on sresessions\.kaddie\.org at cluster scope/) },
  { path: '/sessions?namespace=kaddie-system', opens: heading('Sessions') },
  {
    path: `/sessions/${c.session}?seq=1`,
    opens: async (p) => {
      await expect(p.locator('[aria-label="Session transcript"]')).toContainText(c.planted);
    },
    denied: lacks(/get on sresessions\.kaddie\.org at cluster scope/),
  },
  {
    path: '/proposals',
    opens: async (p) => { await heading('Proposals')(p); await expect(p.getByRole('link', { name: c.proposal })).toBeVisible(); },
    denied: lacks(/sreproposals/),
  },
  {
    path: `/proposals/${c.proposal}`,
    opens: async (p) => { await heading(`Proposal ${c.proposal}`)(p); await expect(p.getByText(c.planted).first()).toBeVisible(); },
    denied: lacks(/sreproposals/),
  },
  { path: '/system', opens: heading('System'), denied: lacks(/sreconfigs/) },
  { path: '/system/runbook', opens: heading('Break-glass runbook') },
  { path: '/triggers', opens: heading('Trigger workbench'), denied: lacks(/sretriggers/) },
  { path: '/triggers/nightly?tab=instances', opens: heading('Trigger nightly'), denied: lacks(/sretriggers/) },
  { path: '/resources/apps/v1/deployments/kaddie-system/kaddie-ui', opens: heading('Resource view'), denied: lacks(/deployments/) },
  { path: '/timeline?namespace=prod', opens: heading('Agent change timeline') },
  { path: '/recurrence', opens: heading('Recurrence view') },
  { path: '/policy', opens: heading('Policy viewer') },
  { path: '/policy/WorkloadField', opens: heading('Policy viewer') },
  { path: '/policy/simulate', opens: heading('Policy simulator') },
  { path: '/scope', opens: heading('Read-scope manager') },
  { path: '/nope/at/all', opens: heading('Page not found') },
];

const tokensOf = (page: Page) =>
  page.evaluate(() => {
    const raw = window.sessionStorage.getItem('kaddie.tokens');
    return raw ? (JSON.parse(raw) as { idToken: string; refreshToken?: string }) : null;
  });

test('UT26 every route opens, refuses with the permission named, and no URL holds a token or content', async ({ page, context, watch }) => {
  const c = testCase<Case>();
  const ui = new URL(uiURL()).origin;
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: ui });

  // Every URL the UI produced: the URL bar, link targets, copied links.
  const produced = new Set<string>();
  const secrets: { what: string; value: string }[] = [
    { what: 'the planted content', value: c.planted },
    { what: 'the planted content', value: c.planted.slice(0, 24) },
  ];
  page.on('framenavigated', (f) => {
    if (f === page.mainFrame()) produced.add(f.url());
  });
  let copied = 0;
  const harvest = async (): Promise<void> => {
    produced.add(page.url());
    const hrefs = await page.$$eval('[href],[action],[src]', (els) =>
      els.flatMap((e) => [e.getAttribute('href'), e.getAttribute('action'), e.getAttribute('src')]).filter((v): v is string => !!v),
    );
    for (const h of hrefs) produced.add(new URL(h, page.url()).toString());
    const copies = page.getByRole('button', { name: /^Copy link/ });
    for (let i = 0; i < (await copies.count()); i++) {
      await copies.nth(i).click();
      const text = await page.evaluate(() => navigator.clipboard.readText());
      expect(text.startsWith(`${ui}/`), `a copied link is on kaddie-ui: ${text}`).toBe(true);
      produced.add(text);
      copied++;
    }
    const t = await tokensOf(page);
    for (const [what, value] of [['the kube token', t?.idToken], ['the refresh token', t?.refreshToken]] as const) {
      if (value && !secrets.some((s) => s.value === value)) secrets.push({ what, value });
    }
  };
  const open = async (user: string, r: RouteCase, expectation: (p: Page) => Promise<void>) => {
    // Signed out: the link goes through sign-in, and sign-in returns to the same route.
    const hint = new URLSearchParams({ login_hint: user }).toString();
    await page.goto(`${r.path}${r.path.includes('?') ? '&' : '?'}${hint}`);
    await expect(page.getByRole('button', { name: 'Sign in' }), `${r.path} signed out`).toBeVisible();
    expect(await tokensOf(page)).toBeNull();
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByText(/Signed in as/)).toBeVisible();
    const back = new URL(page.url());
    expect(back.origin + back.pathname + back.search, `${r.path} after sign-in`).toBe(ui + r.path);
    await expectation(page);
    await expect(page.getByRole('navigation', { name: 'Main' }), `${r.path} keeps its navigation`).toBeVisible();
    await harvest();
    await page.evaluate(() => window.sessionStorage.clear());
  };

  for (const r of routesOf(c)) {
    await test.step(`${r.path} opens for ${operator()}`, () => open(operator(), r, (p) => r.opens(p, c)));
  }
  await test.step('a viewer without RBAC is told what is missing, never a blank page', async () => {
    for (const r of routesOf(c)) {
      await test.step(`${r.path} for ${nobody()}`, () => open(nobody(), r, r.denied ?? ((p) => r.opens(p, c))));
    }
  });

  // No URL the UI produced holds a token or content, or a username. One pass over the set, one assertion.
  expect(produced.size, 'URLs were collected').toBeGreaterThan(20);
  expect(secrets.length, 'tokens and content were recorded').toBeGreaterThanOrEqual(4);
  expect(copied, 'Copy link buttons were used').toBeGreaterThan(0);
  const urls = new Set([...produced, ...watch.requests().map((r) => r.url)]);
  const leaks: string[] = [];
  // The one request that may name the viewer: the inbox asks for its own sessions by requestedBy.
  // A link or a copied URL may not.
  const withoutOwnSessionsFilter = (u: string): string => {
    const url = new URL(u);
    if (produced.has(u) || url.pathname !== '/api/sessions') return u;
    url.searchParams.delete('requestedBy');
    return url.toString();
  };
  for (const u of urls) {
    for (const sec of secrets) {
      if ([sec.value, encodeURIComponent(sec.value), encodeURI(sec.value)].some((form) => u.includes(form))) leaks.push(`${sec.what} in ${u}`);
    }
    if (/eyJ[A-Za-z0-9_-]{10,}\./.test(u)) leaks.push(`a JWT in ${u}`);
    // The sign-in entry URL carries the login_hint this spec supplied; no other URL may name a user.
    if (u.startsWith(ui) && !u.includes('login_hint=') && /example.com|%40/.test(withoutOwnSessionsFilter(u))) leaks.push(`a username in ${u}`);
  }
  console.log(`checked ${urls.size} URLs against ${secrets.length} secrets`);
  expect(leaks, 'URLs that hold a token, content or a username').toEqual([]);
});
