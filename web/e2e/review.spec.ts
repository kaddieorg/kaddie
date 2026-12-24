import { expect, expectAccessible, operator, signInAs, test, testCase, waitForTest } from './fixtures';

// The proposal list, review and system views against the real API server, as
// people sign in through the real issuer (ui §5.4 to §5.6, §6.4; UT6, UT7,
// UT10, UT19). The Go test creates the proposals and answers waitForTest.

const limited = (): string => process.env['KADDIE_LIMITED'] ?? 'limited@example.com';

const apiCalls = (watch: { requests: () => { method: string; url: string }[] }, suffix: string) =>
  watch.requests().filter((r) => r.method === 'POST' && new URL(r.url).pathname.endsWith(suffix));

test('R1 UT10 UT6 listing starts no preview, opening one does, Execute runs it as the operator', async ({ page, watch }) => {
  const { name } = testCase();
  await signInAs(page, operator(), '/proposals');
  const row = page.getByRole('row').filter({ has: page.getByRole('link', { name }) });
  await expect(row).toBeVisible();
  await expectAccessible(page, 'the proposal list');
  expect(apiCalls(watch, '/preview'), 'a preview started by listing').toEqual([]);

  await page.getByRole('link', { name }).click();
  await expect(page.getByText(/Preview returned for resource version/)).toBeVisible();
  expect(apiCalls(watch, '/preview'), 'opening one proposal starts one preview').toHaveLength(1);
  expect(apiCalls(watch, '/execute'), 'execute before any click').toEqual([]);
  await expect(page.getByRole('heading', { name: 'Evaluation' })).toBeVisible();
  await expectAccessible(page, 'the proposal review view');

  await page.getByRole('button', { name: 'Execute' }).click();
  await expect(page.getByRole('heading', { name: 'Execution result: Executed' })).toBeVisible();
  const result = page.getByRole('region', { name: 'Execution result' });
  await expect(result.getByRole('row')).toHaveCount(3);
  await expect(result.getByText('Succeeded')).toHaveCount(2);
  expect(apiCalls(watch, '/execute'), 'one execute call').toHaveLength(1);
  await expectAccessible(page, 'the execution result');
  await page.reload();
  await expect(page.getByText(/already has an outcome/)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Execute' })).toHaveCount(0);
});

test('R2 UT7 the limited user is told the run stops before request 2, and it does', async ({ page }) => {
  const { name } = testCase();
  await signInAs(page, limited(), `/proposals/${name}`);
  await expect(page.getByText(/Preview returned for resource version/)).toBeVisible();
  await expect(page.getByText('Execution will stop before request 2 so you can check it.')).toBeVisible();
  const second = page.getByRole('region', { name: 'Request 2 of 3' });
  await expect(second).toContainText(/Couldn’t be checked yet.*forbidden/i);
  await page.getByRole('button', { name: 'Execute' }).click();
  await expect(page.getByRole('alert').filter({ hasText: 'Stopped before request 2.' })).toBeFocused();
  await expect(page.getByText('Request 1 of 3 was applied.')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Continue' })).toBeDisabled();
  await expectAccessible(page, 'a proposal stopped part way');

  await page.getByRole('button', { name: 'Stop here' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Stop here' }).click();
  await expect(page.getByText('Stopped. Requests already applied stay applied.')).toBeVisible();
  await expect(page.getByText(/already has an outcome \(PartiallyExecuted/)).toBeVisible();
});

test('R3 high risk: the list flags it with its reason, a dialog asks first, focus stays inside it', async ({ page }) => {
  const { name } = testCase();
  await signInAs(page, operator(), '/proposals');
  const row = page.getByRole('row').filter({ has: page.getByRole('link', { name }) });
  await expect(row.getByText('High risk')).toBeVisible();
  await expect(row.getByRole('listitem').first()).not.toBeEmpty();
  await expect(page.locator('.high-risk-count')).toContainText(/High-risk proposals: \d+/);
  await expectAccessible(page, 'the proposal list with a high-risk flag');

  await row.getByRole('link', { name }).click();
  const banner = page.getByRole('alert').filter({ hasText: 'High risk' });
  await expect(banner).toBeVisible();
  await expect(page.getByText(/Preview returned for resource version/)).toBeVisible();
  await expectAccessible(page, 'the review view with the red banner');

  const execute = page.getByRole('button', { name: 'Execute' });
  await execute.click();
  const dialog = page.getByRole('dialog', { name: 'Confirm a high-risk proposal' });
  await expect(dialog).toBeVisible();
  await expectAccessible(page, 'the high-risk dialog');
  const inside = () => page.evaluate(() => document.activeElement?.closest('[role="dialog"]') !== null);
  const label = () => page.evaluate(() => (document.activeElement as HTMLElement | null)?.textContent?.trim() ?? '');
  expect(await inside(), 'focus moved into the dialog').toBe(true);
  const order: string[] = [await label()];
  for (let i = 0; i < 4; i++) {
    await page.keyboard.press('Tab');
    expect(await inside(), `focus after ${i + 1} Tab presses`).toBe(true);
    order.push(await label());
  }
  expect(order, 'the focus order cycles Cancel then Confirm and execute').toEqual(expect.arrayContaining(['Cancel', 'Confirm and execute']));
  await page.keyboard.press('Shift+Tab');
  expect(await inside()).toBe(true);

  await page.keyboard.press('Escape');
  await expect(dialog).toBeHidden();
  await expect(execute).toBeFocused();

  await execute.click();
  await page.getByRole('button', { name: 'Confirm and execute' }).click();
  await expect(page.getByRole('heading', { name: 'Execution result: Executed' })).toBeVisible();
});

test('R4 UT10 a target that changed after the preview stops the execution, and confirming again runs it', async ({ page, watch }) => {
  const { name } = testCase();
  await signInAs(page, operator(), `/proposals/${name}`);
  await expect(page.getByText(/Preview returned for resource version/)).toBeVisible();
  await waitForTest('change-target');
  await page.getByRole('button', { name: 'Execute' }).click();
  await expect(page.getByText('The target changed since you previewed.')).toBeVisible();
  await expect(page.getByRole('heading', { name: /Execution result/ })).toHaveCount(0);
  expect(apiCalls(watch, '/execute').length).toBeGreaterThanOrEqual(1);
  await page.getByRole('button', { name: 'I have looked at the new preview' }).click();
  await page.getByRole('button', { name: 'Execute' }).click();
  await expect(page.getByRole('heading', { name: 'Execution result: Executed' })).toBeVisible();
});

test('R5 UT19 the system turning Halted or ExecutionPaused under an open page is honoured', async ({ page }) => {
  const { halted, paused } = testCase();
  await signInAs(page, operator(), `/proposals/${halted}`);
  await expect(page.getByText(/Preview returned for resource version/)).toBeVisible();
  await waitForTest('halt');
  await page.getByRole('button', { name: 'Execute' }).click();
  await expect(page.getByText(/Halted/).first()).toBeVisible();
  await expect(page.getByRole('heading', { name: /Execution result/ })).toHaveCount(0);
  await expectAccessible(page, 'a halted system');
  await expect(page.getByRole('button', { name: 'Execute' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Dismiss' })).toHaveCount(0);
  await expect(page.getByText(/can’t be acted on while the system is Halted/)).toBeVisible();

  await page.goto('/sessions');
  await expect(page.getByRole('heading', { name: 'Start a session' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Start session' })).toBeDisabled();
  await expect(page.getByLabel('Ask the agent')).toBeDisabled();
  await expect(page.getByText(/Halted/).first()).toBeVisible();
  await expectAccessible(page, 'the session list while Halted');

  await waitForTest('pause');
  await page.goto(`/proposals/${paused}`);
  await expect(page.getByText('Execution is paused.').first()).toBeVisible();
  await expect(page.getByRole('button', { name: 'Execute' })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Dismiss' })).toBeEnabled();
  await expectAccessible(page, 'an ExecutionPaused system');
});

test('R6 UT7 Execute, Dismiss and the system controls are disabled, with the permission named, for who may not use them', async ({ page }) => {
  const { name } = testCase();
  await signInAs(page, limited(), `/proposals/${name}`);
  await expect(page.getByRole('heading', { name: 'Actions' })).toBeVisible();
  for (const b of ['Execute', 'Dismiss']) {
    const button = page.getByRole('button', { name: b });
    await expect(button).toBeDisabled();
    await expect(button).toHaveAccessibleDescription(/sreproposals\.kaddie\.org\/status/);
  }
  await page.goto('/system');
  await expect(page.getByRole('heading', { name: 'System' })).toBeVisible();
  for (const b of ['Pause execution', 'Halt', 'Pause triggers', 'Check changes (dry run)']) {
    const button = page.getByRole('button', { name: b }).first();
    await expect(button).toBeDisabled();
    await expect(button).toHaveAccessibleDescription(/sreconfigs/);
  }
});

test('R7 the system view: health, the quota, the kill switch and the settings editor, all as the operator', async ({ page, watch }) => {
  const { quota } = testCase();
  await signInAs(page, operator(), '/system');
  await expect(page.getByRole('heading', { name: 'System' })).toBeVisible();
  await expect(page.getByText(new RegExp(`\\d+ of ${quota} in quota`))).toBeVisible();
  await expectAccessible(page, 'the system view');

  const editor = page.getByRole('region', { name: 'Settings editor' });
  const yaml = editor.getByLabel('Settings (YAML)');
  await expect(yaml).toContainText(/api/);
  const original = await yaml.inputValue();
  await yaml.fill(original.replace(/enabled: true/, 'enabled: false'));
  await editor.getByRole('button', { name: 'Check changes (dry run)' }).click();
  await expect(editor.getByText('The server’s dry run would change these fields:')).toBeVisible();
  const dry = watch.requests().filter((r) => r.method === 'PATCH' && /sreconfigs/.test(r.url));
  expect(dry.length, 'the editor dry-runs through /api/k8s first').toBeGreaterThanOrEqual(1);
  expect(dry.every((r) => /dryRun=All/.test(r.url)), 'every patch so far was a dry run').toBe(true);
  await waitForTest('config-unchanged');
  await editor.getByRole('button', { name: 'Apply settings' }).click();
  await expect(editor.getByText('Settings applied.')).toBeVisible();
  await waitForTest('config-applied');

  await page.getByRole('button', { name: 'Pause execution' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('Reason (required)').fill('e2e: pausing execution');
  await expectAccessible(page, 'the kill-switch dialog');
  await dialog.getByRole('button', { name: 'Pause execution' }).click();
  await expect(dialog).toBeHidden();
  await waitForTest('mode-paused');

  await page.getByRole('button', { name: 'Resume', exact: true }).click();
  await dialog.getByLabel('Reason (required)').fill('e2e: resuming');
  await dialog.getByRole('button', { name: 'Resume', exact: true }).click();
  await expect(dialog).toBeHidden();
  await waitForTest('mode-resumed');

  await page.getByRole('button', { name: 'Pause triggers' }).click();
  await dialog.getByRole('button', { name: 'Pause triggers' }).click();
  await expect(dialog).toBeHidden();
  await waitForTest('triggers-paused');
});
