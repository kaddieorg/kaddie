import type { CheckedHref } from '../components/AppLink';

/** The host name of a repository URL: `https://host/…`, `ssh://user@host:port/…` or `user@host:path`. */
export function repositoryHost(url: string): string | null {
  const scp = /^(?:[^@/\s]+@)?([^:/\s]+):(?!\/\/)/.exec(url);
  if (scp?.[1]) return scp[1].toLowerCase();
  try {
    return new URL(url).hostname.toLowerCase() || null;
  } catch {
    return null;
  }
}

/**
 * The address of a pull request, when it may be a link: `https`, on the host of the registered repository.
 * `status.pr.url` is written by whoever may update the proposal's status, so any other address is shown as text.
 */
export function pullRequestLink(prUrl: string | undefined, repositoryUrl: string | undefined): CheckedHref | null {
  if (!prUrl || !repositoryUrl) return null;
  let parsed: URL;
  try {
    parsed = new URL(prUrl);
  } catch {
    return null;
  }
  const host = repositoryHost(repositoryUrl);
  return parsed.protocol === 'https:' && host !== null && parsed.hostname.toLowerCase() === host ? (parsed.href as CheckedHref) : null;
}
