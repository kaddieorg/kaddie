import { expect, expectAccessible, operator, signInAs, test, testCase } from './fixtures';

test('Checkpoint 6 Flow A: sign in, ask, the agent proposes, preview, apply as me, see the outcome', async ({ page, watch }) => {
  test.setTimeout(6 * 60_000);
  const c = testCase();
  await signInAs(page, operator(), '/sessions');
  await expect(page.getByRole('heading', { name: 'Ask, or say what to build' })).toBeVisible();
  await expectAccessible(page, 'the session list');

  await page.getByRole('textbox', { name: 'Message to Kaddie' }).fill(c['question'] ?? 'MISSING');
  await page.getByRole('button', { name: 'Send', exact: true }).click();
  await page.waitForURL(/\/sessions\/ses_/);

  const talk = page.locator('#smsgs');
  await expect(talk.locator('li.kaddie', { hasText: c['answer'] ?? 'MISSING' })).toBeVisible({ timeout: 4 * 60_000 });
  const card = talk.locator('.card[data-prop]');
  await expect(card).toHaveCount(1);
  await expect(card.locator('.strip b')).toHaveText('Change to review');
  await expect(card.locator('p.words')).not.toBeEmpty();
  await expect(card.locator('.req')).toContainText('replicas');
  await expect(card.locator('p.check')).toContainText('Dry run passed');
  await expectAccessible(page, 'the session with the agent’s change');
  const executes = () => watch.requests().filter((r) => r.method === 'POST' && r.url.endsWith('/execute'));
  expect(executes()).toEqual([]);

  // A change the server calls high risk asks once more, in place of the buttons.
  const name = (await card.getAttribute('data-prop')) ?? '';
  const apply = card.locator(`[data-do="apply:${name}"]`);
  const sure = card.locator(`[data-do="sure:${name}"]`);
  await expect(apply.or(sure)).toBeEnabled();
  if (await sure.isVisible()) await sure.click();
  await apply.click();

  await expect(card.locator('.strip b')).toHaveText('Change applied');
  await expect(card.locator('p.by')).toHaveText('Applied by you.');
  expect(executes()).toHaveLength(1);
  await expectAccessible(page, 'the applied change');

  await page.reload();
  await expect(card.locator('.strip b')).toHaveText('Change applied');
  await expect(card.locator('p.by')).toHaveText('Applied by you.');
  await expect(apply.or(sure)).toHaveCount(0);
});
