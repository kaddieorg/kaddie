import { expect, it } from 'vitest';

import { createServices } from '../services';
import { defaultBackend, kubeForbidden, kubeNotFound, sreConfig, SRECONFIG_PATH } from '../test/harness';

async function read(answer: object) {
  const backend = defaultBackend().on('GET', SRECONFIG_PATH, answer);
  const { data, tokens } = createServices({ storage: null, fetchFn: backend.fetch });
  tokens.set({ idToken: 'kube-token-123', expiresAtMs: Date.now() + 3_600_000 });
  await data.runState.refresh();
  return data.runState.get();
}

it('tells an SREConfig that does not exist from one that is Halted', async () => {
  expect((await read(kubeNotFound('sreconfigs "default"'))).value).toMatchObject({ mode: 'Halted', missing: true, mark: null, repositories: [] });
  expect((await read(sreConfig('Halted'))).value).toMatchObject({ mode: 'Halted', missing: false });
});

it('a read that fails is neither', async () => {
  const { value, error } = await read(kubeForbidden('get', 'sreconfigs', 'kaddie.org'));
  expect(value).toBeUndefined();
  expect(error?.status).toBe(403);
});

it('carries the mark on the SREConfig and its repositories', async () => {
  const repositories = [{ name: 'platform-config', url: 'https://git.example.com/acme/platform-config', targetBranch: 'main' }];
  const config = sreConfig('Enabled');
  const { value } = await read({
    ...config,
    metadata: { ...config.metadata, annotations: { 'argocd.argoproj.io/tracking-id': 'kaddie:kaddie.org/SREConfig:kaddie-system/default' } },
    spec: { ...config.spec, repositories },
  });
  expect(value).toMatchObject({ missing: false, mark: { reconciler: 'Argo CD', application: 'kaddie' }, repositories });
});
