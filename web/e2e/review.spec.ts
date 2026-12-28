import { expect, expectAccessible, limited, operator, signInAs, test, testCase, waitForTest } from './fixtures';

// Settings, System, General and Triggers against the real cluster (UT19). The Go test reads SREConfig after
// each signal.

// The Go test has taken update on sreproposals/status from the limited user. Its change belongs to no
// conversation, so it is reached from the Feed, where it can be dismissed; Apply's own gate is unit tested.
test('R6 UT7 Dismiss, the run state and automatic sessions are off, with the permission named, for who may not use them', async ({ page, watch }) => {
  const { name } = testCase<{ name: string }>();
  await signInAs(page, limited(), '/settings/general');
  const dismiss = page.locator(`#feedpane [data-do="dismiss:${name}"]`);
  await expect(dismiss).toBeDisabled();
  await expect(dismiss).toHaveAccessibleDescription('You aren’t allowed to apply or dismiss changes (update sreproposals/status).');
  await expect(page.locator('#feedpane').getByText('You aren’t allowed to apply or dismiss changes (update sreproposals/status).')).toHaveCount(1);
  await dismiss.click({ force: true });

  const view = page.locator('#view');
  await expect(view.getByText('You aren’t allowed to change Kaddie’s settings (patch sreconfigs).')).toBeVisible();
  for (const mode of ['Enabled', 'ExecutionPaused', 'Halted']) await expect(view.locator(`[data-do="modepick:${mode}"]`)).toBeDisabled();
  await expectAccessible(page, 'the Feed and the run state for someone who may not change either');

  await view.locator('[data-do="go:triggers"]').click();
  await expect(view.getByRole('switch', { name: 'Automatic sessions' })).toBeDisabled();
  expect(watch.requests().filter((r) => r.method !== 'GET' && /\/(dismiss|execute)$|sreconfigs/.test(r.url))).toEqual([]);
});

test('R7 the system: the parts are ready, and the run state and automatic sessions are changed as the operator', async ({ page }) => {
  await signInAs(page, operator(), '/settings/system');
  const view = page.locator('#view');
  await expect(view.getByRole('heading', { name: 'System', level: 1 })).toBeVisible();
  const ui = view.getByRole('listitem').filter({ has: page.locator('code', { hasText: /^kaddie-ui$/ }) });
  await expect(ui).toContainText(/[1-9]\d* of [1-9]\d* ready/);
  await expectAccessible(page, 'the system page');

  await view.locator('[data-do="go:general"]').click();
  const form = view.locator('form[data-form="mode"]');
  const reason = form.getByRole('textbox', { name: 'Why? Everyone sees this while it lasts.' });
  const running = view.locator('[data-do="modepick:Enabled"]');
  const paused = view.locator('[data-do="modepick:ExecutionPaused"]');
  await expect(running.locator('small')).toHaveText('Now');

  await paused.click();
  await reason.fill('e2e: pausing execution');
  await expectAccessible(page, 'the run state with a reason asked for');
  await form.getByRole('button', { name: 'Pause changes' }).click();
  await expect(paused.locator('small')).toHaveText('Now');
  await expect(form).toHaveCount(0);
  await waitForTest('mode-paused');

  await running.click();
  await reason.fill('e2e: resuming');
  await form.getByRole('button', { name: 'Resume' }).click();
  await expect(running.locator('small')).toHaveText('Now');
  await expect(form).toHaveCount(0);
  await waitForTest('mode-resumed');

  await view.locator('[data-do="go:triggers"]').click();
  const automatic = view.getByRole('switch', { name: 'Automatic sessions' });
  await expect(automatic).toHaveAttribute('aria-checked', 'true');
  await automatic.click();
  await expect(automatic).toHaveAttribute('aria-checked', 'false');
  await expect(page.locator('#say')).toContainText('Automatic sessions are paused.');
  await waitForTest('triggers-paused');
});
