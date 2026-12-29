import type { Page } from '@playwright/test';

import { expect, operator, test, testCase, uiURL } from './fixtures';

// ui UT26: every deep link goes through sign-in when signed out and lands on the same address, opens for a
// viewer who may read it, names the missing permission for one who may not, and no URL the UI produces holds
// a token or content.

interface Case {
  session: string;
  proposal: string;
  /** Content the Go test planted in a message and a proposal, which must never reach a URL. */
  planted: string;
}

const nobody = (): string => process.env['KADDIE_NOBODY'] ?? 'nobody@example.com';

interface RouteCase {
  /** The address as a person would open it. */
  path: string;
  /** What an authorized viewer sees. */
  opens: (page: Page, c: Case) => Promise<void>;
  /** What a viewer with no RBAC sees: what is missing, or the same page for a view that needs no permission. */
  denied?: (page: Page) => Promise<void>;
}

const forbidden = (what: string) => `You don’t have permission to ${what}.`;
const says = (where: string, what: string) => async (page: Page) => {
  await expect(page.locator(where).getByText(forbidden(what)).first()).toBeVisible();
};

const settings = (path: string, title: string, denied?: string): RouteCase => ({
  path,
  opens: async (p) => {
    await expect(p.locator('#view').getByRole('heading', { level: 1, name: title, exact: true })).toBeVisible();
  },
  ...(denied ? { denied: says('#view', denied) } : {}),
});

const drawn = async (page: Page) => {
  await expect(page.locator('#stage > [data-card]').first()).toBeAttached();
};
const nothingListed = async (page: Page) => {
  await expect(page.locator('#mapview')).toContainText(/No namespaces you can list\.|You can’t list /);
};
const cluster = (path: string): RouteCase => ({ path, opens: drawn, denied: nothingListed });

const listed = async (page: Page, c: Case) => {
  await expect(page.locator(`#rail [data-do="sess:${c.session}"]`)).toBeVisible();
};

const routesOf = (c: Case): RouteCase[] => [
  {
    // A change has no address of its own: it is a card of the Feed, beside the home page.
    path: '/',
    opens: async (p) => {
      await drawn(p);
      await expect(p.locator(`#feedpane .card[data-key$=":${c.proposal}"]`)).toContainText(c.planted);
    },
    denied: async (p) => {
      await nothingListed(p);
      await says('#feedpane', 'list sreproposals.kaddie.org in the namespace kaddie-system')(p);
    },
  },
  cluster('/cluster'),
  cluster('/cluster?ns=kaddie-system'),
  { path: '/sessions', opens: listed, denied: says('#rail', 'list sresessions.kaddie.org across the cluster') },
  { path: '/sessions?ns=kaddie-system', opens: listed, denied: says('#rail', 'list sresessions.kaddie.org across the cluster') },
  {
    path: `/sessions/${c.session}`,
    opens: async (p) => {
      await expect(p.locator('#smsgs li.you', { hasText: c.planted })).toBeVisible();
    },
    denied: says('#smsgs', 'get sresessions.kaddie.org across the cluster'),
  },
  {
    ...settings('/settings/general', 'General', 'get sreconfigs.kaddie.org across the cluster'),
    opens: async (p) => {
      await expect(p.getByRole('region', { name: 'Your access' })).toContainText(`oidc:${operator()}`);
    },
  },
  settings('/settings/triggers', 'Triggers', 'list sretriggers.kaddie.org across the cluster'),
  {
    // The chart installs this trigger.
    path: '/settings/triggers?trigger=proposal-outcome',
    opens: async (p) => {
      await expect(p.locator('[data-do="trig:proposal-outcome"]')).toHaveAttribute('aria-expanded', 'true');
    },
    denied: says('#view', 'list sretriggers.kaddie.org across the cluster'),
  },
  settings('/settings/scope', 'Read access', 'get clusterroles.rbac.authorization.k8s.io across the cluster'),
  settings('/settings/repos', 'Repositories', 'get sreconfigs.kaddie.org across the cluster'),
  settings('/settings/tools', 'Tools'),
  settings('/settings/limits', 'Limits', 'get configmaps in the namespace kaddie-system'),
  settings('/settings/system', 'System', 'list deployments.apps in the namespace kaddie-system'),
  {
    // An address the app doesn't have shows the home page.
    path: '/nope/at/all',
    opens: drawn,
    denied: nothingListed,
  },
];

const tokensOf = (page: Page) =>
  page.evaluate(() => {
    const raw = window.sessionStorage.getItem('kaddie.tokens');
    return raw ? (JSON.parse(raw) as { idToken: string; refreshToken?: string }) : null;
  });

test('UT26 every deep link opens, refuses with the permission named, and no URL holds a token or content', async ({ page, watch }) => {
  test.setTimeout(8 * 60_000);
  const c = testCase<Case>();
  const ui = new URL(uiURL()).origin;

  // Every URL the UI produced: the URL bar and link targets.
  const produced = new Set<string>();
  const secrets: { what: string; value: string }[] = [
    { what: 'the planted content', value: c.planted },
    { what: 'the planted content', value: c.planted.slice(0, 24) },
  ];
  page.on('framenavigated', (f) => {
    if (f === page.mainFrame()) produced.add(f.url());
  });
  const harvest = async (): Promise<void> => {
    produced.add(page.url());
    const hrefs = await page.$$eval('[href],[action],[src]', (els) =>
      els.flatMap((e) => [e.getAttribute('href'), e.getAttribute('action'), e.getAttribute('src')]).filter((v): v is string => !!v),
    );
    for (const h of hrefs) produced.add(new URL(h, page.url()).toString());
    const t = await tokensOf(page);
    for (const [what, value] of [['the kube token', t?.idToken], ['the refresh token', t?.refreshToken]] as const) {
      if (value && !secrets.some((s) => s.value === value)) secrets.push({ what, value });
    }
  };
  const open = async (user: string, r: RouteCase, expectation: (p: Page) => Promise<void>, mayRead: boolean) => {
    // Signed out: the link goes through sign-in, and sign-in returns to the same address.
    const hint = new URLSearchParams({ login_hint: user }).toString();
    await page.goto(`${r.path}${r.path.includes('?') ? '&' : '?'}${hint}`);
    await expect(page.getByRole('button', { name: 'Sign in' }), `${r.path} signed out`).toBeVisible();
    expect(await tokensOf(page)).toBeNull();
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByRole('navigation', { name: 'Main' }), `${r.path} signed in`).toBeVisible();
    await expectation(page);
    const back = new URL(page.url());
    expect(back.origin + back.pathname + back.search, `${r.path} after sign-in`).toBe(ui + r.path);
    if (!mayRead) expect(await page.locator('body').innerText(), `${r.path} shows content to ${user}`).not.toContain(c.planted);
    await harvest();
    await page.evaluate(() => window.sessionStorage.clear());
  };

  for (const r of routesOf(c)) {
    await test.step(`${r.path} opens for ${operator()}`, () => open(operator(), r, (p) => r.opens(p, c), true));
  }
  await test.step('a viewer without RBAC is told what is missing, never a blank page', async () => {
    for (const r of routesOf(c)) {
      await test.step(`${r.path} for ${nobody()}`, () => open(nobody(), r, r.denied ?? ((p) => r.opens(p, c)), false));
    }
  });

  // No URL the UI produced holds a token or content, or a username. One pass over the set, one assertion.
  expect(produced.size, 'URLs were collected').toBeGreaterThan(20);
  expect(secrets.length, 'tokens and content were recorded').toBeGreaterThanOrEqual(4);
  const urls = new Set([...produced, ...watch.requests().map((r) => r.url)]);
  const leaks: string[] = [];
  // The one request that may name the viewer: a list of their own sessions is asked for by requestedBy.
  // A link may not.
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
