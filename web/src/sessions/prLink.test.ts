import { describe, expect, it } from 'vitest';

import { pullRequestLink, repositoryHost } from './prLink';

describe('the host of a repository', () => {
  it.each([
    ['https://git.example.com/platform/deploy.git', 'git.example.com'],
    ['https://Git.Example.com:3000/platform/deploy.git', 'git.example.com'],
    ['ssh://git@git.example.com:2222/platform/deploy.git', 'git.example.com'],
    ['git@git.example.com:platform/deploy.git', 'git.example.com'],
    ['git.example.com:platform/deploy.git', 'git.example.com'],
    ['not a url', null],
    ['', null],
  ])('%s', (url, host) => {
    expect(repositoryHost(url)).toBe(host);
  });
});

describe('the link to a pull request', () => {
  const pr = 'https://git.example.com/platform/deploy/pulls/7';

  it.each([
    ['https://git.example.com/platform/deploy.git'],
    ['ssh://git@git.example.com:2222/platform/deploy.git'],
    ['git@GIT.example.com:platform/deploy.git'],
  ])('is a link on the host of %s', (repository) => {
    expect(pullRequestLink(pr, repository)).toBe(pr);
  });

  it.each([
    ['another host', 'https://git.example.com.evil.test/platform/deploy/pulls/7'],
    ['the host only as a user name', 'https://git.example.com@evil.test/pulls/7'],
    ['http', 'http://git.example.com/platform/deploy/pulls/7'],
    ['a script', 'javascript:alert(1)'],
    ['a script that names the host', 'javascript://git.example.com/%0aalert(1)'],
    ['no address', undefined],
    ['text that is no address', 'pulls/7'],
  ])('is no link for %s', (_, url) => {
    expect(pullRequestLink(url, 'https://git.example.com/platform/deploy.git')).toBeNull();
  });

  it('is no link when the repository is no longer registered', () => {
    expect(pullRequestLink(pr, undefined)).toBeNull();
  });
});
