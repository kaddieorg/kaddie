/* Which changes a Settings page shows: those that edit what the page is about. */
import { arr, obj, splitApiVersion, str } from '../api/decode';
import type { ProposalView } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import type { SettingsPage } from '../routes';
import { openStage, type OpenStage } from '../sessions/change';
import { patchesReadRole, requestsOf, setsConfig } from '../sessions/changeWords';
import { requestFields, type ChangeRequest } from '../sessions/fields';

const SYSTEM = 'kaddie-system';

const patchesConfig = (r: ChangeRequest, name: string): boolean =>
  r.resource === 'configmaps' && splitApiVersion(r.apiVersion).group === '' && r.namespace === SYSTEM && r.name === name;

/** The keys that only the manifest of SREConfig has, and the field of its spec that each belongs to. */
const CONFIG_KEYS: ReadonlyMap<string, string> = new Map([
  ['changedBy', 'changedBy'],
  ['triggersPaused', 'triggersPaused'],
  ['targetBranch', 'repositories'],
  ['deployPaths', 'repositories'],
]);

/** The lines that one text has more often than the other. A line that only moved is not one, so the texts need no diff. */
function changedLines(before: string, after: string): string[] {
  const extra = new Map<string, number>();
  for (const line of before.split('\n')) extra.set(line, (extra.get(line) ?? 0) + 1);
  for (const line of after.split('\n')) extra.set(line, (extra.get(line) ?? 0) - 1);
  return [...extra].flatMap(([line, n]) => (n === 0 ? [] : line));
}

/** The fields of the SREConfig that the edits of a change set, as far as their text shows it. */
function editedFields({ spec }: LiveProposal): string[] {
  return arr(spec.git?.edits)
    .map(obj)
    .flatMap((e) => {
      const after = str(e.newText) || str(e.content);
      const kind = /^kind:\s*(\w+)/m.exec(after)?.[1];
      if (kind && kind !== 'SREConfig') return [];
      return changedLines(str(e.oldText), after).flatMap((line) => {
        const key = /^[\s-]*(\w+):/.exec(line)?.[1] ?? '';
        return CONFIG_KEYS.get(key) ?? (kind ? key : []);
      });
    });
}

/* A page asks about every change each time it is drawn. A change that is read again is another object. */
const known = new WeakMap<LiveProposal, ReadonlySet<string>>();

/** The fields of the SREConfig's spec that a change sets. Until a Git change is rendered, its edits say so. */
function configFields(p: LiveProposal, requests: readonly ChangeRequest[]): ReadonlySet<string> {
  let fields = known.get(p);
  if (!fields) known.set(p, (fields = readConfigFields(p, requests)));
  return fields;
}

function readConfigFields(p: LiveProposal, requests: readonly ChangeRequest[]): ReadonlySet<string> {
  if (p.spec.type === 'Git' && requests.length === 0) return new Set(editedFields(p));
  return new Set(requests.filter(setsConfig).flatMap((r) => requestFields(r, null).flatMap((f) => /^spec\.(\w+)/.exec(f.path)?.[1] ?? [])));
}

interface Subject {
  view: ProposalView;
  requests: readonly ChangeRequest[];
  config: ReadonlySet<string>;
}

/** A page with no rule shows no card. */
const ABOUT: Partial<Record<SettingsPage, (subject: Subject) => boolean>> = {
  general: ({ config }) => ['mode', 'reason', 'changedBy'].some((field) => config.has(field)),
  // Automatic sessions is a field of the SREConfig that the Triggers page shows.
  triggers: ({ requests, config }) =>
    config.has('triggersPaused') || requests.some((r) => r.resource === 'sretriggers' && splitApiVersion(r.apiVersion).group === 'kaddie.org'),
  scope: ({ requests }) => requests.some(patchesReadRole),
  repos: ({ view, config }) => !!view.repository || config.has('repositories'),
  // A change to how long a change stays open writes kaddie-tools too, along with kaddie-sessions: that one is a limit.
  tools: ({ requests }) => requests.some((r) => patchesConfig(r, 'kaddie-tools')) && !requests.some((r) => patchesConfig(r, 'kaddie-sessions')),
  limits: ({ requests }) =>
    requests.some(
      (r) =>
        patchesConfig(r, 'kaddie-sessions') ||
        patchesConfig(r, 'kaddie-agent') ||
        (r.resource === 'resourcequotas' && r.namespace === SYSTEM && r.name === 'kaddie-proposals'),
    ),
};

export function isAbout(view: ProposalView, page: SettingsPage): boolean {
  const requests = requestsOf(view.proposal);
  return !!ABOUT[page]?.({ view, requests, config: configFields(view.proposal, requests) });
}

/** A change on a page. `rolling`: it was applied or merged, and the cluster is still catching up. */
export interface PageChange {
  view: ProposalView;
  stage: OpenStage;
  rolling: boolean;
}

const drafted = (v: ProposalView): number => Date.parse(v.proposal.metadata.creationTimestamp ?? '') || 0;

export const newestFirst = (a: ProposalView, b: ProposalView): number => drafted(b) - drafted(a);

/** The changes about a page that wait for someone, or for their pull request. */
export function waitingChanges(proposals: readonly ProposalView[], page: SettingsPage, expirySeconds: number, now: number): PageChange[] {
  return proposals.flatMap((view) => {
    const stage = openStage(view.proposal, expirySeconds, now);
    return stage && isAbout(view, page) ? [{ view, stage, rolling: false }] : [];
  });
}
