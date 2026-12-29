import { splitApiVersion } from '../api/decode';
import type { LiveProposal } from '../api/k8s';
import type { ResourceAddress } from '../api/resources';
import { rolloutOf, type Rollout } from '../data';
import { useData } from '../services';
import { useResource, useResources } from '../state/resource';
import type { ClosedBlock } from './change';
import type { ChangeRequest } from './fields';
import { isFollowed, type Synced } from './merged';

/** How long after a change was applied its workload's rollout is still shown as the change's. */
const JUST_APPLIED_MS = 60 * 60 * 1000;

const ROLLS = ['deployments', 'statefulsets', 'daemonsets'];

/** The first request that patches or creates a workload, whose pods an applied change replaces. */
const workloadOf = (requests: readonly ChangeRequest[]): ResourceAddress | null => {
  const r = requests.find((r) => r.verb !== 'delete' && ROLLS.includes(r.resource) && splitApiVersion(r.apiVersion).group === 'apps' && r.name !== '');
  return r ? { group: 'apps', version: splitApiVersion(r.apiVersion).version, resource: r.resource, namespace: r.namespace, name: r.name } : null;
};

/**
 * The workload to watch for a change applied within the last hour, or null.
 */
export const justApplied = (outcome: string | undefined, actedAt: string | undefined, requests: readonly ChangeRequest[]): ResourceAddress | null =>
  outcome === 'Executed' && !!actedAt && Date.now() - Date.parse(actedAt) < JUST_APPLIED_MS ? workloadOf(requests) : null;

/**
 * While a change that was just applied is still rolling out.
 */
export function useRollout(block: ClosedBlock | null, requests: readonly ChangeRequest[]): Rollout | null {
  const data = useData();
  const address = justApplied(block?.outcome, block?.time?.iso, requests);
  const object = useResource(address ? data.workload(address) : null);
  return address ? rolloutOf(object.value) : null;
}

export interface AfterMerge {
  /** Whether a request does not hold yet, as far as the viewer can read. `late`: the change is too old to be followed. */
  sync: 'waiting' | 'late' | null;
  rollout: Rollout | null;
  /** What the cluster holds of the change. Undefined until it is compared. */
  synced: Synced | undefined;
}

/** What the cluster made of each merged change, in order. */
export function useAfterMerges(proposals: readonly LiveProposal[]): AfterMerge[] {
  const data = useData();
  const now = Date.now();
  const reads = useResources(proposals.map(data.merged));
  const followed = proposals.map((p) => isFollowed(p.status?.approval?.actedAt, now));
  const workloads = useResources(
    reads.map((read, i) => {
      const address = followed[i] ? workloadOf(read?.value?.held ?? []) : null;
      return address ? data.workload(address) : null;
    }),
  );
  return reads.map((read, i) => {
    const synced = read?.value;
    const rollout = rolloutOf(workloads[i]?.value);
    if (rollout) return { sync: null, rollout, synced };
    if (!followed[i]) return { sync: synced?.waits ? 'late' : null, rollout, synced };
    return { sync: (synced ? synced.waits : read?.error) ? 'waiting' : null, rollout, synced };
  });
}

const NOT_MERGED: AfterMerge = { sync: null, rollout: null, synced: undefined };

/** The same for one change. It is null for a change that is not merged. */
export const useAfterMerge = (p: LiveProposal | null): AfterMerge => useAfterMerges(p ? [p] : [])[0] ?? NOT_MERGED;
