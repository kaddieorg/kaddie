import { expect, expectAccessible, limited, operator, signInAs, test, testCase, waitForTest } from './fixtures';

test('W1 UT21 a trigger shows what is firing and follows its mode, and each object gets its own session', async ({ page }) => {
  const { name, instances } = testCase<{ name: string; instances: string }>();
  const count = Number(instances);
  // A cluster used before may hold sessions an earlier run of this trigger started, under the same titles.
  // With the title typed the list reads every page, so its last line means all of them are here.
  await signInAs(page, operator(), '/sessions');
  const find = page.getByRole('textbox', { name: 'Find a session by its title' });
  await find.fill(`${name}: `);
  await expect(page.locator('#rail').locator('p.end, p.none')).toBeVisible();
  const old = await page.locator('#rail .srow').evaluateAll((rows) => rows.map((r) => r.getAttribute('data-do') ?? ''));
  const fresh = `#rail .srow${old.map((act) => `:not([data-do="${act}"])`).join('')}`;

  await page.goto(`/settings/triggers?trigger=${encodeURIComponent(name)}`);
  const row = page.locator('#view .trigs > li').filter({ has: page.locator(`[data-do="trig:${name}"]`) });
  const line = row.locator('button.trow');
  await expect(line).toHaveAttribute('aria-expanded', 'true');
  await expect(line.locator('.mode')).toHaveText('Shadow');
  await expect(line).toContainText(`${count} firing now`);
  const firing = row.locator('dt:text-is("Firing now on") + dd > span');
  await expect(firing).toHaveCount(count);
  const subjects = (await firing.allInnerTexts()).map((t) => t.trim());
  expect(new Set(subjects).size).toBe(count);
  await expectAccessible(page, 'the open Shadow trigger');

  await row.getByRole('button', { name: 'Make active' }).click();
  await expect(page.locator('#msg')).toHaveValue(`Activate the trigger ${name}.`);
  await expect(line.locator('.mode')).toHaveText('Shadow');

  await waitForTest('activate');
  // The page reads the triggers again on its own.
  await expect(line.locator('.mode')).toHaveText('Active', { timeout: 60_000 });
  await expect(row.getByRole('button', { name: 'Move to shadow mode' })).toBeVisible();

  await page.locator('#nav-sessions').click();
  await page.locator('#rail [data-do="sf:trig"]').click();
  await find.fill(`${name}: `);
  for (const subject of subjects) {
    // A session a trigger started is titled "<trigger>: <kind>/<namespace>/<name>".
    const session = page.locator(fresh).filter({ has: page.locator('b', { hasText: `${name}: ConfigMap/${subject}` }) });
    await expect(session).toHaveCount(1, { timeout: 90_000 });
    await session.click();
    await expect(page.locator('#smsgs li.evt', { hasText: `The trigger ${name} matched ConfigMap ${subject}` })).toBeVisible();
  }
});

test('W2 UT21 a trigger that is not valid can’t be made Active, and the reason is the one on screen', async ({ page }) => {
  const { name } = testCase<{ name: string }>();
  await signInAs(page, operator(), `/settings/triggers?trigger=${encodeURIComponent(name)}`);
  const row = page.locator('#view .trigs > li').filter({ has: page.locator(`[data-do="trig:${name}"]`) });
  await expect(row.locator('button.trow .mode')).toHaveText('Not valid', { timeout: 60_000 });
  const why = row.locator('p.err');
  await expect(why).toContainText('It can’t run until this is fixed:');
  const active = row.getByRole('button', { name: 'Make active' });
  await expect(active).toBeDisabled();
  await expect(active).toHaveAccessibleDescription(/It can’t run until this is fixed:/);
  await expectAccessible(page, 'the trigger that is not valid');
  await active.click({ force: true });
  await expect(page.locator('#msg')).toHaveCount(0);
  // The Go test reads the trigger's mode now.
  await waitForTest('promote-refused');
});

test('W3 UT25 without get on sretriggers the page names the missing permission', async ({ page }) => {
  await signInAs(page, limited(), '/settings/triggers');
  const view = page.locator('#view');
  await expect(view.getByRole('alert').filter({ hasText: 'You don’t have permission to list sretriggers.kaddie.org across the cluster.' })).toBeVisible();
  await expect(view.getByText('You aren’t allowed to change triggers (update sretriggers).')).toBeVisible();
  await expect(view.locator('.trow')).toHaveCount(0);
  await expectAccessible(page, 'the triggers page without access');
});
