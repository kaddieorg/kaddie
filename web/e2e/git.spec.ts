import type { Page } from '@playwright/test';

import { expect, expectAccessible, operator, signInAs, test, testCase, waitForTest } from './fixtures';

// The review of a change that goes through a pull request, against the real cluster and git host (UT29, UT30). The
// Go test reads the proposal after each case.

interface Case {
  session: string;
  proposal: string;
  /** The object the change renders to, as namespace/name. */
  object: string;
  /** The page of the pull request on the git host, which serves plain http. */
  address: string;
}

const openChange = async (page: Page, user: string, c: Case) => {
  await signInAs(page, user, `/sessions/${c.session}?change=${c.proposal}`);
  return page.locator(`#smsgs .card[data-prop="${c.proposal}"]`);
};

const pullRequest = (page: Page, c: Case) => {
  const block = page.locator(`#smsgs .card[data-pr="${c.proposal}"]`);
  const row = block.locator('tr').filter({ has: page.getByRole('rowheader', { name: 'Pull request', exact: true }) });
  return { block, shown: row.locator('td') };
};

const NOT_A_LINK = 'Not a link: this address isn’t a page of the registered repository shop.';

test('G1 UT29 UT30 a rendered change is reviewed, confirmed with its reasons and becomes a pull request', async ({ page, watch }) => {
  test.setTimeout(6 * 60_000);
  const c = testCase<Case>();
  const card = await openChange(page, operator(), c);
  await expect(card.locator('.strip b')).toHaveText('Change to review');

  const part = (title: string) => card.locator('section.part').filter({ has: page.getByRole('heading', { name: title, exact: true }) });
  await expect(part('In git')).toContainText('Pull request to shop, into main');
  await expect(part('In git').locator('pre.diff')).toContainText('tag: "1.37"');
  const cluster = part('In the cluster');
  await expect(cluster.locator('.reqhead')).toHaveText(`Change Deployment ${c.object}`);
  await expect(cluster.locator('tr', { hasText: 'busybox' }).locator('td')).toHaveText(['busybox:1.36', 'busybox:1.37']);
  await expect(cluster.locator('tr', { hasText: '--hotfix' }).locator('td')).toHaveText(['["sleep","3600","--hotfix"]', '["sleep","3600"]']);
  await expect(card.locator('p.risk')).toHaveText(/^High risk\. \S/);

  const approvals = () => watch.requests().filter((r) => r.method === 'POST' && r.url.endsWith('/approve'));
  await card.getByRole('button', { name: 'Open a pull request' }).click();
  const sure = card.locator('.sure');
  await expect(sure.getByText('Open a pull request anyway?')).toBeVisible();
  for (const reason of ['The request changes what code a workload runs', 'The cluster has args --hotfix on container web, and git doesn’t.']) {
    await expect(sure.getByRole('listitem').filter({ hasText: reason }).locator('code')).toHaveText(`Deployment ${c.object}`);
  }
  await expectAccessible(page, 'the confirmation of a pull request');
  expect(approvals(), 'nothing is sent before the reasons are confirmed').toEqual([]);

  await sure.getByRole('button', { name: 'Open it anyway' }).click();
  await expect(card.locator('.strip b')).toHaveText('Change approved');
  await expect(card.locator('.cleft p.by')).toHaveText('Approved by you for a pull request.');
  expect(approvals()).toHaveLength(1);

  await waitForTest('pull-request-opened', 3 * 60_000);
  const { block, shown } = pullRequest(page, c);
  // The page reads the proposal again every 30 seconds.
  await expect(block.locator('.strip b')).toHaveText('Pull request open', { timeout: 60_000 });
  await expect(shown).toHaveText(`#1 ${c.address}`);
  await expectAccessible(page, 'a session with an open pull request');
});

test('G2 the address of a pull request is a link only when it is an https page of the registered repository', async ({ page }) => {
  const c = testCase<Case & { registered: string; elsewhere: string }>();
  await signInAs(page, operator(), `/sessions/${c.session}`);
  const { block, shown } = pullRequest(page, c);
  const links = page.locator('a[href^="http"]');

  await expect(shown).toHaveText(`#1 ${c.address}`);
  await expect(block.getByText(NOT_A_LINK)).toBeVisible();
  await expect(links).toHaveCount(0);

  await waitForTest('address-registered');
  await page.reload();
  await expect(shown).toHaveText(`#1 ${c.registered}`);
  await expect(block.getByRole('link', { name: '#1', exact: true })).toHaveAttribute('href', c.registered);
  await expect(links).toHaveCount(1);
  await expect(block.getByText(NOT_A_LINK)).toHaveCount(0);

  await waitForTest('address-elsewhere');
  await page.reload();
  await expect(shown).toHaveText(`#1 ${c.elsewhere}`);
  await expect(block.getByText(NOT_A_LINK)).toBeVisible();
  await expect(links).toHaveCount(0);
});

test('G3 UT30 someone who may not decide is offered no button, with the permission named', async ({ page, watch }) => {
  const c = testCase<Case & { viewer: string }>();
  const { proposal: name } = c;
  const card = await openChange(page, c.viewer, c);
  await expect(card.locator('.cant')).toHaveText('You need permission to update sreproposals/status in kaddie-system to approve or dismiss a Git proposal.');
  await expect(card.locator('.reqhead', { hasText: 'Deployment' })).toHaveText(`Change Deployment ${c.object}`);
  await expect(card.locator('.cfoot button')).toHaveCount(0);

  // The Feed keeps its Dismiss button, off.
  await page.goto('/settings/general');
  const dismiss = page.locator(`#feedpane [data-do="dismiss:${name}"]`);
  await expect(dismiss).toBeDisabled();
  await expect(dismiss).toHaveAccessibleDescription('You aren’t allowed to apply or dismiss changes (update sreproposals/status).');
  expect(watch.requests().filter((r) => /\/(approve|dismiss)$/.test(r.url))).toEqual([]);
});

test('G4 UT30 a change is dismissed from its card', async ({ page }) => {
  const c = testCase<Case>();
  const card = await openChange(page, operator(), c);
  // Offered once the change was compared with the cluster.
  await expect(card.getByRole('button', { name: 'Open a pull request' })).toBeEnabled();
  await card.getByRole('button', { name: 'Dismiss', exact: true }).click();
  await expect(card.locator('.strip b')).toHaveText('Change dismissed');
  await expect(card.locator('.cleft p.by')).toHaveText('Dismissed by you. Nothing was changed.');
  await expect(card.locator('.cfoot button')).toHaveCount(0);
});
