import { describe, expect, it, vi } from 'vitest';

import { TokenStore } from '../auth/tokens';
import { ApiClient } from './client';
import { k8sApi } from './k8s';
import { resourcesApi } from './resources';

describe('reading one object', () => {
  const connected = () => {
    const sent = vi.fn<(url: string) => Promise<Response>>(async () => new Response('{}', { headers: { 'Content-Type': 'application/json' } }));
    const tokens = new TokenStore(null);
    tokens.set({ idToken: 'test', expiresAtMs: Date.now() + 86_400_000 });
    const api = new ApiClient(tokens, sent);
    return { sent, resources: resourcesApi(api, k8sApi(api)) };
  };
  const web = { group: 'apps', version: 'v1', resource: 'deployments', namespace: 'shop', name: 'web' };

  it.each(['group', 'version', 'resource', 'namespace', 'name'] as const)('sends nothing for a %s that the browser would resolve to another path', async (part) => {
    const { sent, resources } = connected();
    for (const dots of ['.', '..']) await expect(resources.get({ ...web, [part]: dots })).rejects.toThrow('names no object');
    expect(sent).not.toHaveBeenCalled();
    await resources.get({ ...web, name: 'web.v2' });
    expect(sent.mock.calls[0]?.[0]).toBe('/api/k8s/apis/apps/v1/namespaces/shop/deployments/web.v2');
  });

  it('never asks for a Secret', async () => {
    const { sent, resources } = connected();
    await expect(resources.get({ group: '', version: 'v1', resource: 'secrets', namespace: 'payments', name: 'ledger-db' })).rejects.toThrow('secrets are never read');
    expect(sent).not.toHaveBeenCalled();
  });
});
