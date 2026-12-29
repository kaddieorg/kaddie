import { describe, expect, it } from 'vitest';

import type { Repository } from '../api/k8s';
import { deployPathsAsk, hostOf, isComplete, registerAsk, renderCommand, repositoryProblems } from './repositories';

const FORM = { url: 'https://git.example.com/acme/platform-apps', name: 'platform-apps', branch: 'main' };
const REGISTERED: Repository[] = [{ name: 'shop', url: 'https://git.example.com/acme/shop.git', targetBranch: 'main' }];
const problem = (key: keyof typeof FORM, value: string) => repositoryProblems({ ...FORM, [key]: value }, REGISTERED)[key];

describe('the form', () => {
  it.each([
    ['name', 'Platform apps_2'],
    ['name', 'n'.repeat(63)],
    ['name', '🚀'.repeat(63)],
    ['branch', 'b'.repeat(255)],
    ['url', `https://git.example.com/${'u'.repeat(1000)}`],
    ['url', 'https://GIT.example.com:8443/acme/platform-apps.git'],
    ['url', 'http://gitea.git.svc:3000/acme/platform-apps'],
  ] as const)('takes a %s the CRD takes: %s', (key, value) => {
    expect(problem(key, value)).toBe('');
  });

  it.each([
    ['name', 'n'.repeat(64), '63 characters at most.'],
    ['branch', 'b'.repeat(256), '255 characters at most.'],
    ['url', `https://git.example.com/${'u'.repeat(1001)}`, '1024 characters at most.'],
    ['url', 'https://me:token@git.example.com/acme/x', 'No user name, query or fragment in the address.'],
    ['url', 'https://git.example.com/acme/x?ref=main', 'No user name, query or fragment in the address.'],
    ['url', 'git.example.com/acme/x', 'A full address, starting with https://.'],
    ['url', 'https://$(id)/acme/x', 'A full address, starting with https://.'],
    ['url', 'http://git.example.com/acme/x', 'http:// is allowed only for a host inside the cluster, ending in .svc. Use https:// for this one.'],
    ['name', 'shop', 'A repository already has this name.'],
    ['url', 'https://git.example.com/acme/shop/', 'This repository is already registered.'],
  ] as const)('refuses a %s: %s', (key, value, why) => {
    expect(problem(key, value)).toBe(why);
  });

  it('gives the steps only once each field is filled in and right', () => {
    expect(isComplete(FORM, REGISTERED)).toBe(true);
    for (const key of ['url', 'name', 'branch'] as const) expect(isComplete({ ...FORM, [key]: '' }, REGISTERED)).toBe(false);
    expect(isComplete({ ...FORM, name: 'shop' }, REGISTERED)).toBe(false);
  });
});

it('names the key of a credential as Kaddie looks it up', () => {
  expect(hostOf('https://Git.Example.com:8443/acme/x')).toBe('git.example.com');
  expect(hostOf('ssh://git@git.example.com/acme/x')).toBe('git.example.com');
});

it('asks Kaddie in full sentences', () => {
  expect(registerAsk(FORM)).toBe(
    'Register the git repository platform-apps (https://git.example.com/acme/platform-apps, target branch main). The token for git.example.com is in the Secret kaddie-git-credentials. Find what deploys from it to this cluster and include its deploy paths.',
  );
  expect(deployPathsAsk('shop')).toBe('Check the deploy paths of the repository shop against what deploys from it to this cluster, and propose a change if they differ.');
});

describe('the command of a deploy path', () => {
  const path = { name: 'web', path: 'web' };
  it('keeps each argument one word', () => {
    expect(renderCommand({ ...path, tool: 'Helm', namespace: 'shop', extraArgs: ['--name-template', 'web', '--set', "motd=it's $HOME; ls", ''] })).toBe(
      "helm template . --namespace shop --name-template web --set 'motd=it'\\''s $HOME; ls' ''",
    );
    expect(renderCommand({ ...path, tool: 'Kustomize', namespace: 'shop', extraArgs: ['--enable-alpha-plugins'] })).toBe('kubectl kustomize . --enable-alpha-plugins');
  });

  it('names the namespace Helm renders into when the path has none, and has nothing to run for plain files', () => {
    expect(renderCommand({ ...path, tool: 'Helm' })).toBe('helm template . --namespace default');
    expect(renderCommand({ ...path, tool: 'Plain' })).toBe('');
  });
});
