import { expect, expectAccessible, operator, signInAs, test, testCase, waitForTest } from './fixtures';

// The trigger workbench against the real API server and kaddie-sessions (ui
// §6.6; UT21, UT25). The Go test creates the triggers and their objects.

const limited = (): string => process.env['KADDIE_LIMITED'] ?? 'limited@example.com';

test('W1 UT21 instances show their counts, promoting asks first and patches only the mode, and each Active instance links to its own sessions', async ({ page }) => {
  const { name, instances } = testCase<{ name: string; instances: string }>();
  const count = Number(instances);
  await signInAs(page, operator(), `/triggers/${name}?tab=instances`);

  const table = page.getByRole('table', { name: /Instances of the trigger in Shadow/ });
  await expect(table.getByRole('row')).toHaveCount(count + 1);
  for (const row of (await table.getByRole('row').all()).slice(1)) {
    await expect(row.getByRole('rowheader')).toContainText('configmaps');
    await expect(row.getByRole('cell').nth(0)).toHaveText('Yes');
    await expect(row.getByRole('cell').nth(1)).toHaveText('1');
  }
  await expect(table.getByRole('link', { name: /Sessions this instance started/ })).toHaveCount(0);
  await expectAccessible(page, 'the trigger view, instances');

  await page.goto(`/triggers/${name}`);
  await page.getByRole('button', { name: 'Promote to Active' }).click();
  const dialog = page.getByRole('dialog', { name: new RegExp(`Promote ${name} to Active`) });
  await expect(dialog).toContainText(`${count} Shadow instances are firing now`);
  await expectAccessible(page, 'the promote dialog');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(page.getByText(/Mode:\s*Shadow/)).toBeVisible();

  await page.getByRole('button', { name: 'Promote to Active' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Promote to Active' }).click();
  await expect(page.getByText(/Mode:\s*Active/)).toBeVisible();

  await page.goto(`/triggers/${name}?tab=instances`);
  const active = page.getByRole('table', { name: /Instances of the trigger in Active/ });
  const links = active.getByRole('link', { name: /Sessions this instance started/ });
  await expect(links).toHaveCount(count, { timeout: 90_000 });
  const hrefs = await links.evaluateAll((els) => els.map((e) => e.getAttribute('href') ?? ''));
  expect(new Set(hrefs).size).toBe(count);
  for (const href of hrefs) {
    expect(href).toMatch(/^\/sessions\?triggerInstance=tri_[0-9a-f]{32}$/);
    await page.goto(href);
    await expect(page.locator('#main a[href^="/sessions/"]')).toHaveCount(1);
  }
});

test('W2 UT21 a trigger that is not valid can’t be promoted, and the reason is shown', async ({ page }) => {
  const { name } = testCase<{ name: string }>();
  await signInAs(page, operator(), `/triggers/${name}`);
  await expect(page.getByRole('region', { name: 'Status' })).toContainText('InvalidExpression', { timeout: 60_000 });
  await page.getByRole('button', { name: 'Promote to Active' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByRole('alert')).toContainText('InvalidExpression');
  await expect(dialog.getByRole('button', { name: 'Promote to Active' })).toBeDisabled();
  await expectAccessible(page, 'the refused promote dialog');
  await waitForTest('promote-refused');
});

test('W3 UT25 without get on sretriggers the workbench names the missing permission', async ({ page }) => {
  await signInAs(page, limited(), '/triggers');
  const alert = page.locator('#main').getByRole('alert').filter({ hasText: /You lack/ }).first();
  await expect(alert).toContainText(/list on sretriggers\.kaddie\.org/);
  await expectAccessible(page, 'the workbench without access');
});
