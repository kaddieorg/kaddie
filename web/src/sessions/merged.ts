/* A merged change on its way to the cluster: how long it is followed, and what the cluster holds of it. Pure. */
import { arr } from '../api/decode';
import type { LiveComparison, Preview } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import { changeRequest, type ChangeRequest } from './fields';
import { gitStage } from './gitStage';

/** How long after its approval a merged change is followed. The status has no time for the merge. */
const FOLLOWED_MS = 24 * 60 * 60 * 1000;

/** Anyone who may update the status writes the time, so one far in the future is not followed either. */
export const isFollowed = (approvedAt: string | undefined, now: number): boolean => Math.abs(now - Date.parse(approvedAt ?? '')) < FOLLOWED_MS;

/**
 * Whether a merged change may still be on its way to the cluster. One that something later overrode never matches the
 * cluster again, so an old one is not waited for.
 */
export const justMerged = (p: LiveProposal, now: number): boolean =>
  p.spec.type === 'Git' && gitStage(p, 0, now) === 'merged' && isFollowed(p.status?.approval?.actedAt, now);

/** Whether the cluster already is what a rendered request would make it. A create is not compared beyond the object being there. */
function holds(verb: ChangeRequest['verb'], live: LiveComparison | undefined): boolean {
  if (verb === 'create') return live?.state === 'AlreadyExists';
  if (verb === 'delete') return live?.state === 'Missing';
  return live?.state === 'AsExpected' && live.noEffect;
}

export interface Synced {
  /** How many requests the render has. */
  count: number;
  /** The requests that the cluster holds. */
  held: ChangeRequest[];
  /** How many can't be compared with the cluster. */
  uncompared: number;
  /** Part of the change was not rendered, so it has no request to compare. */
  partial: boolean;
  /** A request that was compared does not hold yet. */
  waits: boolean;
  /** Comparing again would find nothing new. */
  settled: boolean;
}

export function syncedOf({ git }: Preview): Synced {
  const all = arr(git?.render?.requests).map((r, i) => ({ request: changeRequest(r), live: git?.requests[i]?.live }));
  const compared = all.filter(({ live }) => live?.state !== 'NotCompared');
  const held = compared.filter(({ request, live }) => holds(request.verb, live)).map(({ request }) => request);
  const waits = held.length < compared.length;
  return {
    count: all.length,
    held,
    uncompared: all.length - compared.length,
    partial: git?.render?.phase !== 'Rendered',
    waits,
    // A read that failed may work the next time. The other reasons stay.
    settled: !waits && !all.some(({ live }) => live?.reason === 'ReadFailed'),
  };
}
