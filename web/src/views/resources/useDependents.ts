import { useEffect, useState } from 'react';

import { addressKey, type DependentsGraph, type ResourceAddress } from '../../api/resources';
import { toApiError, type Load } from '../../hooks/useLoad';
import { useResourcesApi } from '../../services';
import { FETCH_CONCURRENCY, pool } from '../../sessionWindow';

/**
 * The dependents graph of each target, read FETCH_CONCURRENCY at a time and keyed by address. A target whose graph
 * has not arrived yet is absent from the map. Nothing is kept past the view.
 */
export function useDependents(targets: readonly ResourceAddress[]): ReadonlyMap<string, Load<DependentsGraph>> {
  const resources = useResourcesApi();
  const [loads, setLoads] = useState<ReadonlyMap<string, Load<DependentsGraph>>>(new Map());
  useEffect(() => {
    const ctl = new AbortController();
    void pool(
      targets,
      FETCH_CONCURRENCY,
      async (t) => {
        let load: Load<DependentsGraph>;
        try {
          load = { status: 'ready', value: await resources.graph(t, ctl.signal) };
        } catch (e) {
          load = { status: 'error', error: toApiError(e) };
        }
        if (!ctl.signal.aborted) setLoads((m) => new Map(m).set(addressKey(t), load));
      },
      () => ctl.signal.aborted,
    );
    return () => ctl.abort();
  }, [targets, resources]);
  return loads;
}
