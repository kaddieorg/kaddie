import { existsSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import AxeBuilder from '@axe-core/playwright';
import { expect, test as base, type Page } from '@playwright/test';

export const uiURL = (): string => required('KADDIE_UI_URL');
export const issuerURL = (): string => required('KADDIE_ISSUER_URL');
export const operator = (): string => required('KADDIE_OPERATOR');
export const limited = (): string => process.env['KADDIE_LIMITED'] ?? 'limited@example.com';

export function required(name: string): string {
  const v = process.env[name];
  if (!v) throw new Error(`${name} is not set: run this spec through the Go e2e test that starts the stack`);
  return v;
}

interface Seen {
  method: string;
  url: string;
  headers: Record<string, string>;
}

/** What a page did on the network and in the console, checked at the end of a spec. */
export interface Watch {
  /** Every request the page made (data: and blob: URLs excluded). */
  requests: () => Seen[];
  origins: () => Set<string>;
  cspViolations: () => Promise<string[]>;
  /** For a spec that plants a script on purpose and asserts the CSP blocked it. */
  expectCspViolations: () => void;
  /** Fails when a request left for an origin but kaddie-ui's and the issuer's, or the CSP blocked anything. */
  expectClean: () => Promise<void>;
}

function watchPage(page: Page): Watch {
  const seen: Seen[] = [];
  const messages: string[] = [];
  page.on('request', (r) => {
    if (!r.url().startsWith('data:') && !r.url().startsWith('blob:')) seen.push({ method: r.method(), url: r.url(), headers: r.headers() });
  });
  page.on('console', (m) => {
    if (m.type() === 'error' || m.type() === 'warning') messages.push(m.text());
  });
  page.on('pageerror', (e) => messages.push(`pageerror: ${e.message}`));
  void page.addInitScript(() => {
    const w = window as unknown as { __csp: string[] };
    w.__csp = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      w.__csp.push(`${e.violatedDirective} blocked ${e.blockedURI || 'inline'}`);
    });
  });
  let plantedOnPurpose = false;
  const origins = () => new Set(seen.map((r) => new URL(r.url).origin));
  const cspViolations = () => page.evaluate(() => (window as unknown as { __csp?: string[] }).__csp ?? []);
  return {
    requests: () => seen,
    origins,
    cspViolations,
    expectCspViolations: () => {
      plantedOnPurpose = true;
    },
    expectClean: async () => {
      const allowed = new Set([new URL(uiURL()).origin, new URL(issuerURL()).origin]);
      expect([...origins()].filter((o) => !allowed.has(o)), 'requests that left for an origin but kaddie-ui and the issuer').toEqual([]);
      if (plantedOnPurpose) return;
      expect(await cspViolations().catch(() => []), 'CSP violations').toEqual([]);
      expect(messages.filter((e) => /content security policy|refused to/i.test(e)), 'CSP violations in the console').toEqual([]);
    },
  };
}

export const test = base.extend<{ watch: Watch }>({
  watch: async ({ page }, use) => {
    const w = watchPage(page);
    await use(w);
    await w.expectClean();
  },
});

export { expect };

/** Checks one loaded view against WCAG 2.1 AA, colour contrast included. */
export async function expectAccessible(page: Page, what: string): Promise<void> {
  // A colour measured half way through a transition is not one the page holds.
  await page.emulateMedia({ reducedMotion: 'reduce' });
  const results = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']).analyze();
  const summary = results.violations.map((v) => `${v.id} (${v.impact}): ${v.nodes.length} nodes, e.g. ${v.nodes[0]?.target.join(' ')}`);
  expect(summary, `axe violations on ${what}`).toEqual([]);
  expect(results.passes.some((p) => p.id === 'color-contrast') || results.incomplete.some((p) => p.id === 'color-contrast'), 'colour contrast was checked').toBe(true);
}

export async function signInAs(page: Page, user: string, path = '/'): Promise<void> {
  const q = new URLSearchParams({ login_hint: user });
  await page.goto(`${path}${path.includes('?') ? '&' : '?'}${q.toString()}`);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.waitForURL((u) => u.origin === new URL(uiURL()).origin && !u.pathname.startsWith('/auth/callback'));
  // The sign-in page has no navigation, so this waits for the app behind it.
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
}

/** The per-test values the Go test passed in as JSON in KADDIE_CASE. */
export function testCase<T = Record<string, string>>(): T {
  return JSON.parse(required('KADDIE_CASE')) as T;
}

/**
 * Stops the spec until the Go test has changed the cluster: it writes
 * <E2E_SIGNALS>/<name>.ready and waits for <name>.done. The cluster is the
 * Go test's to change, so a spec that needs a different RBAC rule, a halted
 * system or a moved target asks for it here.
 */
export async function waitForTest(name: string, timeoutMs = 60_000): Promise<void> {
  const dir = required('E2E_SIGNALS');
  writeFileSync(join(dir, `${name}.ready`), '');
  const until = Date.now() + timeoutMs;
  while (!existsSync(join(dir, `${name}.done`))) {
    if (Date.now() > until) throw new Error(`the Go test did not answer ${name}`);
    await new Promise((r) => setTimeout(r, 100));
  }
}
