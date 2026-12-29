import { fireEvent, waitFor } from '@testing-library/react';
import { expect, it } from 'vitest';

import { defaultBackend, renderApp, sreConfig, SRECONFIG_PATH } from '../test/harness';

const SHOP = {
  name: 'shop',
  url: 'https://git.example.com/acme/shop',
  targetBranch: 'main',
  deployPaths: [
    { name: 'web', path: 'charts/web', tool: 'Helm', namespace: 'shop', extraArgs: ['--set', 'motd=hello world'] },
    { name: 'issuers', path: 'cluster/issuers', tool: 'Plain' },
  ],
};
const ADDED = { name: 'platform-apps', url: 'https://git.example.com/acme/platform-apps', targetBranch: 'main' };
const MARK = { 'argocd.argoproj.io/tracking-id': 'kaddie:kaddie.org/SREConfig:kaddie-system/default' };

const config = (repositories: object[], { mode = 'Enabled' as 'Enabled' | 'Halted', marked = false } = {}) => {
  const base = sreConfig(mode);
  return { ...base, metadata: { ...base.metadata, ...(marked ? { annotations: MARK } : {}) }, spec: { ...base.spec, repositories } };
};
const button = (act: string) => document.querySelector<HTMLButtonElement>(`[data-do="${act}"]`)!;
const text = (selector: string) => document.querySelector(selector)?.textContent ?? '';
const type = (id: string, value: string) => fireEvent.change(document.getElementById(id)!, { target: { value } });

async function open(answer: object) {
  const app = renderApp({ path: '/settings/repos', backend: defaultBackend().on('GET', '/api/proposals', { items: [] }).on('GET', SRECONFIG_PATH, answer) });
  await waitFor(() => expect(document.querySelector('.repos, .pane .none')).toBeTruthy());
  return app;
}
const fill = () => {
  fireEvent.click(button('repoadd'));
  type('repo-url', ADDED.url);
  type('repo-name', ADDED.name);
};

it('says that a repository could not be checked, and shows its deploy paths as commands', async () => {
  await open(config([SHOP]));
  expect(text('.repos .goal')).toBe('Whether Kaddie can read this repository couldn’t be checked.');
  expect(document.querySelector('.repos .st.ok, .repos .st.bad')).toBeNull();
  fireEvent.click(button('repoopen:shop'));
  expect(text('.repos .kv')).toContain('Key git.example.com in the Secret kaddie-git-credentials, not checked');
  expect([...document.querySelectorAll('.dpaths li')].map((li) => li.textContent)).toEqual([
    "webFolder charts/web, namespace shophelm template . --namespace shop --set 'motd=hello world'",
    'issuersFolder cluster/issuersPlain YAML files, read as they are',
  ]);
});

it('has no control that removes a repository', async () => {
  await open(config([SHOP]));
  fireEvent.click(button('repoopen:shop'));
  expect([...document.querySelectorAll('.repos button')].map((b) => b.getAttribute('data-do'))).toEqual(['repoopen:shop', 'repopaths:shop']);
  expect(text('.repos .tbody')).toContain('To remove a repository, see the docs.');
});

it.each([
  ['with', true],
  ['without', false],
])('gives the same three steps %s a reconciler’s mark, and writes the request without sending it', async (_, marked) => {
  const { backend } = await open(config([], { marked }));
  expect(text('.pane').includes('deployed from git by Argo CD (application kaddie)')).toBe(marked);
  fill();
  expect([...document.querySelectorAll('.todo > li > b')].map((b) => b.textContent)).toEqual([
    'Create a token on the git host',
    'Add the token to the Secret',
    'Kaddie takes care of the rest',
  ]);
  expect(text('.todo > li:last-child')).not.toMatch(/pull request|Argo CD/);
  fireEvent.click(button('repoask'));
  await waitFor(() => expect(document.querySelector<HTMLTextAreaElement>('#msg')?.value).toMatch(/^Register the git repository platform-apps \(/));
  expect(backend.callsTo('POST', /\/api\/sessions/)).toHaveLength(0);
});

it('closes the form once its repository is registered', async () => {
  const { backend, services } = await open(config([SHOP]));
  fill();
  backend.on('GET', SRECONFIG_PATH, config([SHOP, ADDED]));
  await services.data.runState.refresh();
  await waitFor(() => expect(button('repoopen:platform-apps')).toBeTruthy());
  await waitFor(() => expect(document.querySelector('.adder')).toBeNull());
  fireEvent.click(button('repoadd'));
  expect(document.querySelector<HTMLInputElement>('#repo-url')!.value).toBe('');
});

it('asks Kaddie for nothing while Kaddie is halted, and says why', async () => {
  await open(config([SHOP], { mode: 'Halted' }));
  fireEvent.click(button('repoopen:shop'));
  expect(button('repopaths:shop').disabled).toBe(true);
  expect(text('.repos .tbody')).toContain('Kaddie is halted, so it can’t change the deploy paths.');
});
