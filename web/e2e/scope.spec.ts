import { expect, expectAccessible, operator, signInAs, test, testCase } from './fixtures';

// The read-scope manager and the read-proposal panel against the real API
// server (ui §6.7; UT12, UT25). The Go test creates the read proposals.

const limited = (): string => process.env['KADDIE_LIMITED'] ?? 'limited@example.com';

const typeRow = (page: import('@playwright/test').Page, group: string, resource: string) =>
  page
    .getByRole('region', { name: 'Types' })
    .getByRole('row')
    .filter({ has: page.getByRole('cell', { name: group === '' ? 'core' : group, exact: true }) })
    .filter({ has: page.getByRole('cell', { name: resource, exact: true }) });

test('S1 UT12 a read proposal shows its type and the resulting role, Execute adds the type to the readable ones', async ({ page }) => {
  const { name, group, resource } = testCase<{ name: string; group: string; resource: string }>();
  await signInAs(page, operator(), `/proposals/${name}`);
  const section = page.getByRole('region', { name: 'Read proposal' });
  await expect(section).toContainText(resource);
  await expect(page.getByText(/Preview returned for resource version/)).toBeVisible();
  const resulting = page.getByRole('region', { name: 'Resulting role' });
  await expect(resulting).toContainText(resource);
  if (group !== '') await expect(resulting).toContainText(group);
  await expectAccessible(page, 'the read proposal review view');

  await page.getByRole('button', { name: 'Execute' }).click();
  const confirm = page.getByRole('button', { name: 'Confirm and execute' });
  if (await confirm.isVisible().catch(() => false)) await confirm.click();
  await expect(page.getByRole('heading', { name: 'Execution result: Executed' })).toBeVisible();

  await page.goto('/scope');
  const row = typeRow(page, group, resource);
  await expect(row).toHaveCount(1);
  await expect(row.getByRole('cell', { name: 'readable', exact: true })).toBeVisible();
});

test('S2 UT12 a secrets rule is flagged high risk in the editor and Apply is blocked', async ({ page }) => {
  await signInAs(page, operator(), '/scope');
  const editor = page.getByLabel('Role (YAML)');
  await expect(editor).toBeVisible();
  const yaml = await editor.inputValue();
  await editor.fill(yaml.replace('rules:\n', 'rules:\n  - apiGroups: [""]\n    resources: [secrets]\n    verbs: [get]\n'));
  await page.getByRole('button', { name: 'Dry run' }).click();
  const result = page.getByRole('region', { name: 'Dry run result' });
  await expect(result.getByText('High risk')).toBeVisible();
  await expect(result).toContainText('secrets');
  await expect(page.getByRole('button', { name: 'Apply role' })).toBeDisabled();
  const confirm = page.getByLabel(/I have read these high-risk reasons/);
  if (await confirm.isVisible()) await confirm.check();
  // The operator can't read Secrets, so the API server refuses the dry run and Apply stays off either way.
  await expect(page.getByRole('button', { name: 'Apply role' })).toBeDisabled();
  await expectAccessible(page, 'the editor with a high-risk dry run');
});

test('S3 UT25 without get on the role the table shows no readable status and says why', async ({ page }) => {
  const { group, resource } = testCase<{ group: string; resource: string }>();
  await signInAs(page, limited(), '/scope');
  await expect(page.getByText('needs read access to kaddie-agent-read').first()).toBeVisible();
  const row = typeRow(page, group, resource);
  await expect(row).toHaveCount(1);
  await expect(row.getByRole('cell', { name: 'read-proposed', exact: true })).toBeVisible();
  await expect(page.getByRole('cell', { name: 'readable', exact: true })).toHaveCount(0);
  await expectAccessible(page, 'the read-scope manager without access to the role');
});
