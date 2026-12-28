import { expect, expectAccessible, limited, signInAs, test, testCase } from './fixtures';

// Settings, Read access against the real API server (ui §6.7; UT25). The Go test creates the read proposal.

test('S3 UT25 without get on the role the page lists no kinds, says why and still shows the waiting request', async ({ page }) => {
  const { resource } = testCase<{ group: string; resource: string }>();
  await signInAs(page, limited(), '/settings/scope');
  const view = page.locator('#view');
  await expect(view.getByText('You don’t have permission to get clusterroles.rbac.authorization.k8s.io across the cluster.')).toBeVisible();

  const waiting = view.locator('.prop.waiting');
  await expect(waiting).toContainText('Change to review');
  await expect(waiting).toContainText(`Let Kaddie read ${resource}`);

  // Nothing on the page claims what Kaddie can or can't read.
  await expect(view.locator('.reads')).toHaveCount(0);
  await expect(view.getByRole('group', { name: 'Show' })).toHaveCount(0);
  await expectAccessible(page, 'read access without access to the role');
});
