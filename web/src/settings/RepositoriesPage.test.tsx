import { fireEvent, waitFor } from '@testing-library/react';
import { expect, it } from 'vitest';

import { apiError, defaultBackend, renderApp, sreConfig, SRECONFIG_PATH } from '../test/harness';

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

const health = (...repositories: object[]) => ({ credentialsSecret: 'acme-git', readAt: new Date().toISOString(), repositories });
const READ = { name: 'shop', url: SHOP.url, targetBranch: 'main', credential: true, tipReadable: true, tipSHA: '4be19d7c2a9f0e3b5d8c1a6f4e2b9d07c5a3f1e8' };
const UNREAD = { ...READ, tipReadable: false, tipSHA: undefined };
const NO_KEY = { ...UNREAD, credential: false, reason: 'NoGitCredential', message: 'repository shop: no git credential for the host' };
const unavailable = () => apiError(503, 'Unavailable', 'kaddie-tools can’t be reached');

async function open(answer: object, checked: object = health()) {
  const backend = defaultBackend().on('GET', '/api/proposals', { items: [] }).on('GET', SRECONFIG_PATH, answer).on('GET', '/api/repositories', checked);
  const app = renderApp({ path: '/settings/repos', backend });
  await waitFor(() => expect(document.querySelector('.repos, .pane .none')).toBeTruthy());
  await waitFor(() => expect(text('.pane')).not.toContain('Checking whether'));
  return app;
}
const fill = () => {
  fireEvent.click(button('repoadd'));
  type('repo-url', ADDED.url);
  type('repo-name', ADDED.name);
};

it.each([
  ['can be read', READ, '.ok', '', 'found', 'main at 4be19d7, just now'],
  [
    'has no credential',
    NO_KEY,
    '.bad',
    'No credential for git.example.com. Add a key named git.example.com to the Secret acme-git in kaddie-system. Kaddie picks it up without a restart.',
    'missing',
    'Not read. Last tried just now',
  ],
  [
    'has no such branch',
    { ...UNREAD, reason: 'NotFound', message: 'repository shop: branch not found in the repository' },
    '.bad',
    'The branch main can’t be read. Repository shop: branch not found in the repository.',
    'found',
    'Not read. Last tried just now',
  ],
  [
    'took too long',
    { ...UNREAD, reason: 'Timeout', message: "the git host didn't answer in time. Call again." },
    '.bad',
    'The branch main can’t be read. The read ran out of time.',
    'found',
    'Not read. Last tried just now',
  ],
  [
    'is not read while Kaddie is halted',
    { ...UNREAD, reason: 'Halted', message: 'kaddie was halted while it read from the git host: the request was cancelled' },
    '.bad',
    'The branch main can’t be read. Kaddie is halted, so it reads no repository.',
    'found',
    'Not read. Last tried just now',
  ],
])('says when a repository %s', async (_, entry, look, words, credential, lastRead) => {
  await open(config([SHOP]), health(entry));
  expect(document.querySelector(`.repos .st${look}`)).toBeTruthy();
  expect(text('.repos .goal')).toBe(words);
  fireEvent.click(button('repoopen:shop'));
  expect(text('.repos .kv')).toContain(`Key git.example.com in the Secret acme-git, ${credential}`);
  expect(text('.repos .kv dd:last-child')).toBe(lastRead);
});

it.each([
  ['403', () => apiError(403, 'Forbidden', 'you may not read Kaddie’s settings'), 'you may not read Kaddie’s settings'],
  ['503', unavailable, 'kaddie-tools can’t be reached'],
])('still lists the repositories when their health answers %s, and says why it is missing', async (_, answer, why) => {
  await open(config([SHOP]), answer);
  expect(text('.pane [role=alert]')).toBe(`Couldn’t read the health of the repositories. ${why}Retry`);
  expect(text('.repos .goal')).toBe('Whether Kaddie can read this repository couldn’t be checked.');
  fireEvent.click(button('repoopen:shop'));
  expect(text('.repos .kv')).toContain('Key git.example.com in the git credentials Secret, not checked');
});

it.each([
  ['a credential', health(READ), ['patch secret acme-git'], true],
  ['no credential', health(NO_KEY), ['create secret generic acme-git', 'patch secret acme-git'], false],
  ['no answer', unavailable, ['create secret generic kaddie-git-credentials', 'patch secret kaddie-git-credentials'], false],
])('gives the commands for the Secret that fit %s', async (_, checked, commands, hasKey) => {
  await open(config([SHOP]), checked);
  fill();
  const shown = [...document.querySelectorAll('.todo pre')].map((pre) => pre.textContent!);
  expect(shown).toHaveLength(commands.length);
  commands.forEach((command, i) => expect(shown[i]).toContain(command));
  expect(text('.todo').includes('The Secret already has a key for git.example.com.')).toBe(hasKey);
});

it('says that a repository missing from the answer could not be checked, and shows its deploy paths as commands', async () => {
  await open(config([SHOP]));
  expect(text('.repos .goal')).toBe('Whether Kaddie can read this repository couldn’t be checked.');
  expect(document.querySelector('.repos .st.ok, .repos .st.bad')).toBeNull();
  fireEvent.click(button('repoopen:shop'));
  expect(text('.repos .kv')).toContain('Key git.example.com in the Secret acme-git, not checked');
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
