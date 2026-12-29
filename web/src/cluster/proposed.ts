/* The objects that changes are still to create. One that is already in the cluster is drawn as it is there. Pure. */
import type { ProposalView } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import { obj, splitApiVersion, str } from '../api/decode';
import { isOpenChange } from '../sessions/change';
import { requestsOf } from '../sessions/changeWords';
import { parsedBody } from '../sessions/fields';
import { GIT_STAGES, gitStage } from '../sessions/gitStage';
import { justMerged } from '../sessions/merged';
import type { ProposedObject } from './model';
import type { KindInfo } from './types';

/** Whether what a change creates may still come: it waits for someone, for its pull request to be merged, or for the sync. */
const mayCreate = (p: LiveProposal, expirySeconds: number, now: number): boolean =>
  p.spec.type === 'Git' ? GIT_STAGES[gitStage(p, expirySeconds, now)].held || justMerged(p, now) : isOpenChange(p, expirySeconds, now);

export function proposedObjects(views: readonly ProposalView[], kinds: readonly KindInfo[], expirySeconds: number, now: number): ProposedObject[] {
  return views.flatMap((view) => {
    if (!mayCreate(view.proposal, expirySeconds, now)) return [];
    return requestsOf(view.proposal).flatMap((r): ProposedObject[] => {
      if (r.verb !== 'create') return [];
      const { group } = splitApiVersion(r.apiVersion);
      const info = kinds.find((k) => k.group === group && k.resource === r.resource);
      const name = r.name || str(obj(obj(parsedBody(r)).metadata).name);
      return info && name ? [{ group, kind: info.kind, namespace: r.namespace, name, change: view.proposal.metadata.name }] : [];
    });
  });
}
