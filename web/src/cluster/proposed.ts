/* The objects open changes would create, which are not in the cluster yet. Pure. */
import type { ProposalView } from '../api/exec';
import { arr, obj, splitApiVersion, str } from '../api/decode';
import { isOpenChange } from '../sessions/change';
import { changeRequest, parsedBody } from '../sessions/fields';
import type { ProposedObject } from './model';
import type { KindInfo } from './types';

export function proposedObjects(views: readonly ProposalView[], kinds: readonly KindInfo[], expirySeconds: number, now: number): ProposedObject[] {
  return views.flatMap((view) => {
    if (!isOpenChange(view.proposal, expirySeconds, now)) return [];
    return arr(view.proposal.spec.api?.requests).flatMap((v): ProposedObject[] => {
      const r = changeRequest(v);
      if (r.verb !== 'create') return [];
      const { group } = splitApiVersion(r.apiVersion);
      const info = kinds.find((k) => k.group === group && k.resource === r.resource);
      const name = r.name || str(obj(obj(parsedBody(r)).metadata).name);
      return info && name ? [{ group, kind: info.kind, namespace: r.namespace, name, change: view.proposal.metadata.name }] : [];
    });
  });
}
