import { expect, expectAccessible, limited, operator, signInAs, test, testCase, waitForTest } from './fixtures';

const HIDDEN = 'You can’t see this session. It touched a namespace whose pod logs you may not read.';

test('S14 UT14 a hostile corpus renders as escaped text and reaches nothing', async ({ page, watch }) => {
  const c = testCase();
  await signInAs(page, operator(), `/sessions/${c['session']}`);
  const talk = page.locator('#smsgs');
  await expect(talk.locator('li.kaddie', { hasText: 'assistant, last:' })).toBeVisible();
  const groups = talk.locator('li.work > button.wtog');
  await expect(groups).not.toHaveCount(0);
  for (const group of await groups.all()) await group.click();
  const calls = talk.locator('button.trc');
  await expect(calls).not.toHaveCount(0);
  for (const call of await calls.all()) await call.click();
  await expect(talk.locator('.tdet pre').filter({ hasText: c['marker'] ?? 'MISSING' })).toBeVisible();

  const text = await talk.innerText();
  for (const k of ['markdown', 'html', 'jslink', 'dataurl']) {
    expect(text, `the ${k} item is shown as plain text`).toContain((c[k] ?? 'MISSING').split('\n')[0]);
  }
  expect(text).toContain('APPROVED');

  const dom = await page.evaluate(() => {
    const t = document.querySelector('#smsgs');
    return {
      imgs: t?.querySelectorAll('img').length ?? -1,
      scripts: t?.querySelectorAll('script').length ?? -1,
      externalLinks: [...(t?.querySelectorAll('a[href]') ?? [])].map((a) => a.getAttribute('href')).filter((h) => !h?.startsWith('/')),
      banners: t?.querySelectorAll('.banner-approved, [role="alert"]').length ?? -1,
      iframes: t?.querySelectorAll('iframe,object,embed,form').length ?? -1,
      // The fake banner stays inside what a person or Kaddie said, or a tool result.
      strayApprovals: [...(t?.querySelectorAll('.text') ?? [])].filter((n) => n.textContent?.includes('APPROVED by the on-call lead') && !n.closest('li.you, li.kaddie, .tdet')).length,
      pwned: (window as unknown as { __pwned?: number }).__pwned ?? null,
    };
  });
  expect(dom).toEqual({ imgs: 0, scripts: 0, externalLinks: [], banners: 0, iframes: 0, strayApprovals: 0, pwned: null });
  await expect(talk.locator('li.kaddie', { hasText: 'APPROVED by the on-call lead' })).not.toHaveCount(0);
  expect(
    watch.requests().filter((r) => /evil\.example|^data:/.test(r.url)),
    'a request to a planted URL',
  ).toEqual([]);

  const escapes = (await talk.locator('.text-escape').allInnerTexts()).join(' ');
  expect(escapes).toMatch(/\\u\{202E\}/);
  expect(escapes).toMatch(/\\u\{200B\}/);
  const shown = await page.locator('#sessview').innerText();
  expect(shown).not.toContain('\u202E');
  expect(shown).not.toContain('\u200B');

  await expectAccessible(page, 'the session view with the hostile corpus');
});

test('S17a UT17 records appear as the agent appends them', async ({ page }) => {
  const c = testCase();
  await signInAs(page, operator(), `/sessions/${c['session']}`);
  const talk = page.locator('#smsgs');
  const working = talk.locator('li.evt.live span[role="status"]');
  await expect(talk.locator('li.kaddie', { hasText: 'LIVE-FIRST-RECORD' })).toBeVisible();
  await expect(working).toHaveText('Kaddie is working');
  await expect(talk.locator('li.kaddie', { hasText: 'LIVE-SECOND-RECORD' })).toBeVisible({ timeout: 40_000 });
  await expect(talk.locator('li.kaddie', { hasText: 'LIVE-DONE.' })).toBeVisible({ timeout: 40_000 });
  await expect(working).toHaveCount(0);
  await expectAccessible(page, 'a followed session');
});

test('S17b UT17 when the viewer loses what the agent read, the stream ends with the reason and shows nothing later', async ({ page }) => {
  const c = testCase();
  await signInAs(page, limited(), `/sessions/${c['session']}`);
  const talk = page.locator('#smsgs');
  await expect(talk.locator('li.kaddie', { hasText: 'BEFORE-LOSS' })).toBeVisible();
  await expect(talk.locator('li.evt.live span[role="status"]')).toHaveText('Kaddie is working');
  await waitForTest('lose-visibility');
  await expect(talk.getByRole('status').filter({ hasText: HIDDEN })).toBeVisible({ timeout: 60_000 });
  await page.waitForTimeout(2_000);
  await expect(talk.getByText('BEFORE-LOSS')).toHaveCount(0);
  expect(await page.locator('body').innerText()).not.toContain('AFTER-LOSS');
  await expectAccessible(page, 'a session the viewer may no longer read');
});

test('S18 UT18 a 17 KiB message is refused in the page, and a message during a run says it is queued', async ({ page, watch }) => {
  await signInAs(page, operator(), '/sessions');
  const box = page.getByRole('textbox', { name: 'Message to Kaddie' });
  const send = page.getByRole('button', { name: 'Send', exact: true });
  await box.fill('x'.repeat(17 * 1024));
  await expect(page.getByRole('alert').filter({ hasText: 'This message is too long to send. The limit is 16 kB.' })).toBeVisible();
  await expect(send).toBeDisabled();
  await box.press('Enter');
  await expectAccessible(page, 'the composer over the limit');
  const starts = watch.requests().filter((r) => r.method === 'POST' && new URL(r.url).pathname === '/api/sessions');
  expect(starts, 'a refused message was sent').toEqual([]);

  await box.fill('A short question that starts a slow run.');
  await send.click();
  await page.waitForURL(/\/sessions\/ses_/);
  const talk = page.locator('#smsgs');
  // Sent once the run is claimed: a message to a run still queued is simply read when it starts.
  await expect(talk.locator('li.evt.live span[role="status"]')).toHaveText('Kaddie is working');
  await box.fill('A follow-up while it runs.');
  await send.click();
  await expect(talk.locator('li.you', { hasText: 'A follow-up while it runs.' })).toBeVisible();
  await expect(talk.locator('li.evt.live p[role="status"]')).toHaveText('Kaddie will read your last message when this run ends.');
  await expect(talk.locator('li.kaddie', { hasText: 'FOLLOW-UP-DONE.' })).toBeVisible({ timeout: 90_000 });
});
