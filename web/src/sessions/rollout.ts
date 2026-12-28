import { splitApiVersion } from '../api/decode';
import type { ResourceAddress } from '../api/resources';
import { rolloutOf, type Rollout } from '../data';
import { useData } from '../services';
import { useResource } from '../state/resource';
import type { ClosedBlock } from './change';
import type { ChangeRequest } from './fields';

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
