import { useMemo } from 'react';

import { arr, splitApiVersion } from '../api/decode';
import type { LiveComparison, Preview } from '../api/exec';
import type { ResourceAddress } from '../api/resources';
import { rolloutOf, type Rollout } from '../data';
import { useData, useExecApi } from '../services';
import { Resource, resourceFamily, useResource, useResources } from '../state/resource';
import type { ClosedBlock } from './change';
import { changeRequest, type ChangeRequest } from './fields';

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

/** Whether the cluster already is what a rendered request would make it. A create is not compared beyond the object being there. */
function holds(verb: ChangeRequest['verb'], live: LiveComparison | undefined): boolean {
  if (verb === 'create') return live?.state === 'AlreadyExists';
  if (verb === 'delete') return live?.state === 'Missing';
  return live?.state === 'AsExpected' && live.noEffect;
}

interface Synced {
  /** Every request of a full render holds. */
  all: boolean;
  /** The requests that hold. */
  held: ChangeRequest[];
}

function syncedOf(preview: Preview): Synced {
  const requests = arr(preview.git?.render?.requests).map(changeRequest);
  const held = requests.filter((r, i) => holds(r.verb, preview.git?.requests[i]?.live));
  return { all: preview.git?.render?.phase === 'Rendered' && held.length === requests.length, held };
}

export interface AfterMerge {
  /** The cluster does not hold the change yet, as far as the viewer can read. */
  waiting: boolean;
  rollout: Rollout | null;
  /** The requests the cluster holds. */
  held: readonly ChangeRequest[];
}

/** What the cluster made of each merged change, by name. One is compared again until the cluster holds every request. */
export function useAfterMerges(names: readonly string[]): AfterMerge[] {
  const data = useData();
  const exec = useExecApi();
  const comparison = useMemo(
    () =>
      resourceFamily((name: string) => {
        const read: Resource<Synced> = new Resource<Synced>((signal) => exec.preview(name, signal).then(syncedOf), {
          pollMs: () => (read.get().value?.all ? 0 : data.pollMs()),
        });
        return read;
      }),
    [exec, data],
  );
  const reads = useResources(names.map(comparison));
  const held = reads.map((read) => read?.value?.held ?? []);
  const workloads = useResources(
    held.map((requests) => {
      const address = workloadOf(requests);
      return address ? data.workload(address) : null;
    }),
  );
  return names.map((_, i) => {
    const { value, error } = reads[i] ?? { value: undefined, error: null };
    const rollout = rolloutOf(workloads[i]?.value);
    return { waiting: !rollout && (value ? !value.all : error !== null), rollout, held: held[i] ?? [] };
  });
}

const NOT_MERGED: AfterMerge = { waiting: false, rollout: null, held: [] };

/** The same for one change. `name` is null for a change that is not merged. */
export const useAfterMerge = (name: string | null): AfterMerge => useAfterMerges(name === null ? [] : [name])[0] ?? NOT_MERGED;
