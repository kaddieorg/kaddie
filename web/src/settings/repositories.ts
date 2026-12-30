/* Settings, Repositories: the rules of the form, what the page asks Kaddie for. Pure. */
import type { Repository } from '../api/k8s';
import type { RepositoriesHealth } from '../api/repositories';
import { quotedName } from '../components/Text/escape';
import { when } from '../sessions/time';
import { plural } from '../ui/words';

export interface RepositoryForm {
  url: string;
  name: string;
  branch: string;
}

export const BLANK_REPOSITORY: RepositoryForm = { url: '', name: '', branch: 'main' };

/* The limits of the SREConfig CRD (pkg/apis/v1alpha1 Repository), counted in characters as the API server counts. */
const MAX = { name: 63, url: 1024, branch: 255 } as const;
const tooLong = (key: keyof typeof MAX, text: string): string => ([...text].length > MAX[key] ? `${MAX[key]} characters at most.` : '');

/** The host names an address can have: those that can be a key of the credentials Secret. */
const ADDRESS = /^(https?):\/\/([a-z0-9][a-z0-9.-]*)(:\d+)?(\/\S*)?$/i;
const IN_CLUSTER = /\.svc(\.cluster\.local)?$/i;

/** The key of an address in the credentials Secret: its host in lower case, without a port. */
export const hostOf = (url: string): string => /^[a-z]+:\/\/(?:[^/@]*@)?([^/:?#]+)/i.exec(url)?.[1]?.toLowerCase() ?? '';

/** The CRD also takes ssh, and http for any host. Kaddie reads neither, and kaddie-tools refuses a request to register one. */
function urlProblem(url: string): string {
  if (/[@?#]/.test(url)) return 'No user name, query or fragment in the address.';
  const [, scheme, host = ''] = ADDRESS.exec(url) ?? [];
  if (!scheme) return 'A full address, starting with https://.';
  if (scheme.toLowerCase() === 'http' && !IN_CLUSTER.test(host)) {
    return 'http:// is allowed only for a host inside the cluster, ending in .svc. Use https:// for this one.';
  }
  return tooLong('url', url);
}

const sameAddress = (a: string, b: string): boolean => {
  const bare = (url: string) => url.replace(/\/+$/, '').replace(/\.git$/, '').toLowerCase();
  return bare(a) === bare(b);
};

/** What is wrong with each filled field, or ''. An empty field has no problem yet. */
export function repositoryProblems({ url, name, branch }: RepositoryForm, registered: readonly Repository[]): Record<keyof RepositoryForm, string> {
  const taken = {
    url: registered.some((r) => sameAddress(r.url ?? '', url)) ? 'This repository is already registered.' : '',
    name: registered.some((r) => r.name === name) ? 'A repository already has this name.' : '',
  };
  return {
    url: url && (urlProblem(url) || taken.url),
    name: name && (tooLong('name', name) || taken.name),
    branch: tooLong('branch', branch),
  };
}

export const isComplete = (form: RepositoryForm, registered: readonly Repository[]): boolean =>
  !!(form.url && form.name && form.branch) && !Object.values(repositoryProblems(form, registered)).some(Boolean);

/** Whether the repository of the form is one of `registered`. */
export const isRegistered = (form: RepositoryForm, registered: readonly Repository[]): boolean =>
  registered.some((r) => r.name === form.name && sameAddress(r.url ?? '', form.url));

/** The chart's default name of the git credentials Secret, for a command when the real name isn't known. */
const DEFAULT_SECRET = 'kaddie-git-credentials';

export const createSecret = (host: string, secret = ''): string =>
  `kubectl -n kaddie-system create secret generic ${secret || DEFAULT_SECRET} \\\n  --from-literal=${host}="$TOKEN"`;

export const patchSecret = (host: string, secret = ''): string =>
  `kubectl -n kaddie-system patch secret ${secret || DEFAULT_SECRET} --type merge \\\n  -p "{\\"stringData\\":{\\"${host}\\":\\"$TOKEN\\"}}"`;

export const registerAsk = ({ name, url, branch }: RepositoryForm, secret = ''): string =>
  `Register the git repository ${quotedName(name)} (${url}, target branch ${quotedName(branch)}). The token for ${hostOf(url)} is in the ${secret ? `Secret ${secret}` : 'git credentials Secret'}. Find what deploys from it to this cluster and include its deploy paths.`;

export const deployPathsAsk = (name: string): string =>
  `Check the deploy paths of the repository ${quotedName(name)} against what deploys from it to this cluster, and propose a change if they differ.`;

/** What is known of whether Kaddie can read a repository. */
export interface Health {
  look: '' | 'ok' | 'bad';
  icon: 'question' | 'check' | 'bad';
  /** Said in the closed row, or '' when there is nothing to say. */
  words: string;
  /** Said after the key the credential has in the Secret. */
  credential: string;
  /** The commit last read at the tip of the target branch, shortened, or ''. */
  commit: string;
  lastRead: string;
}

export const UNCHECKED: Health = {
  look: '',
  icon: 'question',
  words: 'Whether Kaddie can read this repository couldn’t be checked.',
  credential: 'not checked',
  commit: '',
  lastRead: 'Not checked',
};

export const CHECKING: Health = {
  ...UNCHECKED,
  words: 'Checking whether Kaddie can read this repository…',
  credential: 'not checked yet',
  lastRead: 'Not checked yet',
};

/* What replaces kaddie-tools' sentence where that sentence is written for the agent. */
const REASONS: Readonly<Record<string, string>> = {
  Timeout: 'The read ran out of time.',
  Halted: 'Kaddie is halted, so it reads no repository.',
  Internal: 'Something went wrong in kaddie-tools. Its log says what.',
};

const sentence = (text: string): string => text && `${text[0]!.toUpperCase()}${text.slice(1).replace(/\.$/, '')}.`;

/** What the server's answer says about one repository. One that the answer leaves out was not checked. */
export function healthOf({ name, url = '', targetBranch }: Repository, answer: RepositoriesHealth, now: number): Health {
  const entry = answer.repositories.find((r) => r.name === name);
  if (!entry) return UNCHECKED;
  const read = when(answer.readAt, now).toLowerCase();
  const credential = entry.credential ? 'found' : 'missing';
  if (entry.credential && entry.tipReadable) return { look: 'ok', icon: 'check', words: '', credential, commit: entry.tipSHA.slice(0, 7), lastRead: read };
  const host = hostOf(url);
  const secret = answer.credentialsSecret ? `the Secret ${answer.credentialsSecret}` : 'the git credentials Secret';
  const words = entry.credential
    ? `The branch ${targetBranch} can’t be read. ${REASONS[entry.reason] ?? sentence(entry.message)}`.trim()
    : `No credential for ${host}. Add a key named ${host} to ${secret} in kaddie-system. Kaddie picks it up without a restart.`;
  return { look: 'bad', icon: 'bad', words, credential, commit: '', lastRead: `Not read. Last tried ${read}` };
}

/** The hosts that have a key in the credentials Secret, as far as the registered repositories show. The address is SREConfig's: the answer's own can be redacted. */
export const hostsWithKey = (registered: readonly Repository[], answer: RepositoriesHealth | undefined): string[] =>
  registered.filter((r) => answer?.repositories.some((h) => h.name === r.name && h.credential)).map((r) => hostOf(r.url ?? ''));

/** How many of the repositories can be read, or '' while one of them is not checked. */
export function readableWords(health: readonly Health[]): string {
  if (health.some((h) => !h.look)) return '';
  const all = health.length;
  const ok = health.filter((h) => h.look === 'ok').length;
  if (ok < all) return `${ok} of ${plural(all, 'repository', 'repositories')} can be read.`;
  return all === 1 ? 'The one repository can be read.' : `All ${all} repositories can be read.`;
}
