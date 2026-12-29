import type { CheckedHref } from '../components/AppLink';

interface RepositoryAddress {
  host: string;
  /** The port of an `https` URL. Empty for the default one, and for a URL that names the port of another protocol. */
  port: string;
  /** Without a slash or `.git` at its end. */
  path: string;
}

/** Where a repository is on its git host: `https://host/…`, `ssh://user@host:port/…` or `user@host:path`. */
export function repositoryAddress(url: string): RepositoryAddress | null {
  const [, scpHost, scpPath = ''] = /^(?:[^@/\s]+@)?([^:/\s]+):(?!\/\/)\/*(.*)$/.exec(url) ?? [];
  let parsed: URL;
  try {
    parsed = new URL(scpHost ? `ssh://${scpHost}/${scpPath}` : url);
  } catch {
    return null;
  }
  if (!parsed.hostname) return null;
  return {
    host: parsed.hostname.toLowerCase(),
    port: parsed.protocol === 'https:' ? parsed.port : '',
    path: parsed.pathname.replace(/\/+$/, '').replace(/\.git$/, ''),
  };
}

/** Whether a path is under that of a repository. The git hosts don't tell capitals apart in it. */
const isUnder = (path: string, repository: string): boolean =>
  // A server may read an escaped slash as one, and then ".." after it.
  repository !== '' && path.toLowerCase().startsWith(`${repository.toLowerCase()}/`) && !/%2f|%5c/i.test(path);

/**
 * The address of a pull request, when it may be a link: an `https` page of the registered repository.
 * `status.pr.url` is written by whoever may update the proposal's status, so any other address is shown as text.
 */
export function pullRequestLink(prUrl: string | undefined, repositoryUrl: string | undefined): CheckedHref | null {
  const repository = repositoryAddress(repositoryUrl ?? '');
  if (!prUrl || !repository) return null;
  let url: URL;
  try {
    url = new URL(prUrl);
  } catch {
    return null;
  }
  const checked =
    url.protocol === 'https:' && !url.username && !url.password && url.hostname === repository.host && url.port === repository.port && isUnder(url.pathname, repository.path);
  return checked ? (url.href as CheckedHref) : null;
}
