/* Which changes a Settings page shows: those that edit what the page is about. */
import { arr, obj, splitApiVersion, str } from '../api/decode';
import type { ProposalView } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import type { SettingsPage } from '../routes';
import { openStage, type OpenStage } from '../sessions/change';
import { patchesReadRole, requestsOf, setsConfig } from '../sessions/changeWords';
import { requestFields, type ChangeRequest } from '../sessions/fields';
import { gitStage } from '../sessions/gitStage';
import { lineDiff } from '../sessions/lineDiff';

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

/** The fields of the SREConfig that the edits of a change set, as far as their text shows it. */
function editedFields({ spec }: LiveProposal): string[] {
  return arr(spec.git?.edits)
    .map(obj)
    .flatMap((e) => {
      const after = str(e.newText) || str(e.content);
      const kind = /^kind:\s*(\w+)/m.exec(after)?.[1];
      if (kind && kind !== 'SREConfig') return [];
      return lineDiff(str(e.oldText), after)
        .filter((line) => line.mark !== ' ')
        .flatMap((line) => {
          const key = /^[\s-]*(\w+):/.exec(line.text)?.[1] ?? '';
          return CONFIG_KEYS.get(key) ?? (kind ? key : []);
        });
    });
}

/** The fields of the SREConfig's spec that a change sets. Until a Git change is rendered, its edits say so. */
function configFields(p: LiveProposal, requests: readonly ChangeRequest[]): ReadonlySet<string> {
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

/** How long after its approval a merged change can still be rolling out. The status has no time for the merge. */
const JUST_MERGED_MS = 24 * 60 * 60 * 1000;

/**
 * Whether a merged change may still be on its way to the cluster. One that something later overrode never matches the
 * cluster again, so an old one is not waited for.
 */
export const justMerged = (p: LiveProposal, now: number): boolean =>
  p.spec.type === 'Git' && gitStage(p, 0, now) === 'merged' && now - Date.parse(p.status?.approval?.actedAt ?? '') < JUST_MERGED_MS;
