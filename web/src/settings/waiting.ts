/* Which changes a Settings page shows: those that edit what the page is about. */
import { arr, splitApiVersion } from '../api/decode';
import type { ProposalView } from '../api/exec';
import type { SettingsPage } from '../routes';
import { isOpenChange } from '../sessions/change';
import { patchesReadRole } from '../sessions/changeWords';
import { changeRequest, type ChangeRequest } from '../sessions/fields';

const SYSTEM = 'kaddie-system';

const patchesConfig = (r: ChangeRequest, name: string): boolean =>
  r.resource === 'configmaps' && splitApiVersion(r.apiVersion).group === '' && r.namespace === SYSTEM && r.name === name;

/** A page with no rule shows no card. */
const ABOUT: Partial<Record<SettingsPage, (requests: readonly ChangeRequest[]) => boolean>> = {
  triggers: (requests) => requests.some((r) => r.resource === 'sretriggers' && splitApiVersion(r.apiVersion).group === 'kaddie.org'),
  scope: (requests) => requests.some(patchesReadRole),
  // A change to how long a change stays open writes kaddie-tools too, along with kaddie-sessions: that one is a limit.
  tools: (requests) => requests.some((r) => patchesConfig(r, 'kaddie-tools')) && !requests.some((r) => patchesConfig(r, 'kaddie-sessions')),
  limits: (requests) =>
    requests.some(
      (r) =>
        patchesConfig(r, 'kaddie-sessions') ||
        patchesConfig(r, 'kaddie-agent') ||
        (r.resource === 'resourcequotas' && r.namespace === SYSTEM && r.name === 'kaddie-proposals'),
    ),
};

export const requestsOf = (view: ProposalView): ChangeRequest[] => arr(view.proposal.spec.api?.requests).map(changeRequest);

export const isAbout = (view: ProposalView, page: SettingsPage): boolean => !!ABOUT[page]?.(requestsOf(view));

const drafted = (v: ProposalView): number => Date.parse(v.proposal.metadata.creationTimestamp ?? '') || 0;

export const newestFirst = (a: ProposalView, b: ProposalView): number => drafted(b) - drafted(a);

/** The changes about a page that are waiting for someone, newest first. */
export function waitingChanges(proposals: readonly ProposalView[], page: SettingsPage, expirySeconds: number, now: number): ProposalView[] {
  return proposals.filter((v) => isOpenChange(v.proposal, expirySeconds, now) && isAbout(v, page)).sort(newestFirst);
}
