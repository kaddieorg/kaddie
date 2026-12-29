/* Settings, Repositories: the rules of the form, what the page asks Kaddie for and the command that renders a deploy
   path. Pure. */
import type { DeployPath, Repository } from '../api/k8s';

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

/** The CRD also takes ssh, and http for any host. Kaddie reads neither, and its propose_repository tool refuses them. */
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

export const createSecret = (host: string): string =>
  `kubectl -n kaddie-system create secret generic kaddie-git-credentials \\\n  --from-literal=${host}="$TOKEN"`;

export const patchSecret = (host: string): string =>
  `kubectl -n kaddie-system patch secret kaddie-git-credentials --type merge \\\n  -p "{\\"stringData\\":{\\"${host}\\":\\"$TOKEN\\"}}"`;

export const registerAsk = ({ name, url, branch }: RepositoryForm): string =>
  `Register the git repository ${name} (${url}, target branch ${branch}). The token for ${hostOf(url)} is in the Secret kaddie-git-credentials. Find what deploys from it to this cluster and include its deploy paths.`;

export const deployPathsAsk = (name: string): string =>
  `Check the deploy paths of the repository ${name} against what deploys from it to this cluster, and propose a change if they differ.`;

/** One word of a shell command, quoted unless every shell reads it as it is. */
const word = (s: string): string => (/^[\w@%+=:,./-]+$/.test(s) ? s : `'${s.replaceAll("'", "'\\''")}'`);

/** What kaddie-git-adapter runs in the folder of a deploy path (pkg/render), or '' when it reads the files as they are. */
export function renderCommand({ tool, namespace, extraArgs = [] }: DeployPath): string {
  if (tool === 'Helm') return ['helm', 'template', '.', '--namespace', namespace || 'default', ...extraArgs].map(word).join(' ');
  if (tool === 'Kustomize') return ['kubectl', 'kustomize', '.', ...extraArgs].map(word).join(' ');
  return '';
}

/** What is known of whether Kaddie can read a repository. */
export interface Health {
  look: '' | 'ok' | 'bad';
  icon: 'question' | 'check' | 'bad';
  /** Said in the closed row, or '' when there is nothing to say. */
  words: string;
  /** Said after the key the credential has in the Secret. */
  credential: string;
  lastRead: string;
}

export const UNCHECKED: Health = {
  look: '',
  icon: 'question',
  words: 'Whether Kaddie can read this repository couldn’t be checked.',
  credential: 'not checked',
  lastRead: 'Not checked',
};
