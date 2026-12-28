import { describe, expect, it, vi } from 'vitest';

import { TokenStore } from '../auth/tokens';
import { ApiClient } from './client';
import { k8sApi } from './k8s';
import { resourcesApi } from './resources';

describe('reading one object', () => {
  it('never asks for a Secret', async () => {
    const sent = vi.fn(async () => new Response('{}'));
    const tokens = new TokenStore(null);
    tokens.set({ idToken: 'test', expiresAtMs: Date.now() + 86_400_000 });
    const api = new ApiClient(tokens, sent);
    const resources = resourcesApi(api, k8sApi(api));
    await expect(resources.get({ group: '', version: 'v1', resource: 'secrets', namespace: 'payments', name: 'ledger-db' })).rejects.toThrow('secrets are never read');
    expect(sent).not.toHaveBeenCalled();
  });
});
