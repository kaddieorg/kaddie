/* Which objects a change that was applied is still rolling out, for the card's "Change rolling out: {title}" line
   and its "Open the change" button. Pure. */
import { arr } from '../api/decode';
import type { ProposalView } from '../api/exec';
import { objectKey, type ObjectKey } from '../routes';
import { executionOf } from '../sessions/change';
import { headline, kindLookup, target } from '../sessions/changeWords';
import { changeRequest } from '../sessions/fields';
import { rolling } from './cards';
import type { ClusterModel } from './model';

export interface Rollout {
  /** The SREProposal's name. */
  change: string;
  /** The session that drafted it; empty when it has none. */
  session: string;
  title: string;
}

/**
 * The newest applied change behind each workload that is rolling out now.
 */
export function rolloutsOf(views: readonly ProposalView[], model: ClusterModel): Map<ObjectKey, Rollout> {
  const kindOf = kindLookup([...model.kinds.values()]);
  const out = new Map<ObjectKey, Rollout>();
  const newest = new Map<ObjectKey, string>();
  for (const view of views) {
    const p = view.proposal;
    const execution = p.spec.type === 'Git' ? null : executionOf(p);
    if (!execution) continue;
    arr(p.spec.api?.requests).forEach((raw, i) => {
      const request = changeRequest(raw);
      if (execution.results[i]?.outcome !== 'Succeeded' || request.verb === 'delete') return;
      const t = target(request, kindOf);
      const key = objectKey({ group: t.apiGroup, kind: t.kind, namespace: t.namespace, name: t.name });
      const object = model.objects.get(key);
      if (!object || !rolling(object) || (newest.get(key) ?? '') > execution.actedAt) return;
      newest.set(key, execution.actedAt);
      out.set(key, { change: p.metadata.name, session: p.spec.sessionId ?? '', title: headline(view, kindOf) });
    });
  }
  return out;
}
