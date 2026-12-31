import { describe, expect, it } from 'vitest';

import { pullRequestLink } from './prLink';

describe('the link to a pull request', () => {
  const pr = 'https://git.example.com/platform/deploy/pulls/7';

  it.each([
    ['https://git.example.com/platform/deploy.git'],
    ['ssh://git@git.example.com:2222/platform/deploy.git'],
    ['git@GIT.example.com:platform/deploy.git'],
    ['git.example.com:/platform/deploy'],
    ['https://git.example.com/platform/deploy/'],
    ['https://git.example.com:443/Platform/Deploy.git/'],
    ['http://git.example.com:3000/platform/deploy.git'],
  ])('is a link in the repository %s', (repository) => {
    expect(pullRequestLink(pr, repository)).toBe(pr);
  });

  it.each([
    ['another host', 'https://git.example.com.evil.test/platform/deploy/pulls/7'],
    ['the host only as a user name', 'https://git.example.com@evil.test/pulls/7'],
    ['http', 'http://git.example.com/platform/deploy/pulls/7'],
    ['a script', 'javascript:alert(1)'],
    ['a script that names the host', 'javascript://git.example.com/%0aalert(1)'],
    ['another repository of the host', 'https://git.example.com/evil/other/pull/7'],
    ['a repository whose name starts the same', 'https://git.example.com/platform/deploy-evil/pulls/7'],
    ['a path that leaves the repository', 'https://git.example.com/platform/deploy/../../evil/other/pull/7'],
    ['a path that leaves it by an escaped slash', 'https://git.example.com/platform/deploy/..%2f..%2Fevil/pull/7'],
    ['a page of the host', 'https://git.example.com/login/oauth/authorize?client_id=x'],
    ['the repository itself', 'https://git.example.com/platform/deploy'],
    ['another port', 'https://git.example.com:8443/platform/deploy/pulls/7'],
    ['a user name and a password', 'https://user:pw@git.example.com/platform/deploy/pulls/7'],
    ['no address', undefined],
    ['text that is no address', 'pulls/7'],
  ])('is no link for %s', (_, url) => {
    expect(pullRequestLink(url, 'https://git.example.com/platform/deploy.git')).toBeNull();
  });

  it('is a link on the port of the registered address only', () => {
    const registered = 'https://git.example.com:3000/platform/deploy.git';
    const there = 'https://git.example.com:3000/platform/deploy/pulls/7';
    expect(pullRequestLink(there, registered)).toBe(there);
    expect(pullRequestLink(pr, registered)).toBeNull();
    // The port of an ssh address is not that of the pages.
    expect(pullRequestLink('https://git.example.com:2222/platform/deploy/pulls/7', 'ssh://git@git.example.com:2222/platform/deploy.git')).toBeNull();
  });

  it.each([['https://git.example.com'], ['https://git.example.com/'], ['ssh://git@git.example.com'], ['git@git.example.com:'], ['not a url'], ['']])(
    'is no link for a registered address that names no repository: %j',
    (repository) => {
      expect(pullRequestLink(pr, repository)).toBeNull();
    },
  );

  it('is no link when the repository is no longer registered', () => {
    expect(pullRequestLink(pr, undefined)).toBeNull();
  });
});
