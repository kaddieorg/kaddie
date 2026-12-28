/* The Cluster page's reads for the React frame: subscribes while mounted, and hands the store the things that
   come from elsewhere in the app. */
import { useEffect, useRef } from 'react';

import { useFeedMarks } from '../feed/cluster';
import { useData } from '../services';
import { executionOf } from '../sessions/change';
import { useNamespaces } from '../shell/useNamespaces';
import { useResource, type ReadView } from '../state/resource';
import { holdFed } from './find';
import { proposedObjects } from './proposed';
import type { ClusterSnapshot, ClusterStore } from './store';

export function useCluster(): { read: ReadView<ClusterSnapshot>; store: ClusterStore } {
  const data = useData();
  const store = data.cluster;
  const { ns } = useNamespaces();
  const read = useResource(store.resource);
  const proposals = useResource(data.proposals);
  const config = useResource(data.config);
  const { byObject } = useFeedMarks();

  useEffect(() => store.setPicked(ns), [store, ns]);
  useEffect(() => holdFed(byObject), [byObject]);

  const expiry = config.value?.proposalExpirySeconds;
  const kinds = read.value?.model.kinds;
  useEffect(() => {
    if (!proposals.value || !kinds || expiry === undefined) return;
    store.setProposed(proposedObjects(proposals.value, [...kinds.values()], expiry, Date.now()));
  }, [store, proposals.value, kinds, expiry]);

  const wrote = proposals.value?.reduce((newest, v) => {
    const at = executionOf(v.proposal)?.actedAt ?? '';
    return at > newest ? at : newest;
  }, '');
  const seen = useRef(wrote);
  useEffect(() => {
    if (wrote === undefined || wrote === seen.current) return;
    /* The first answer about changes is history, not news. */
    if (seen.current !== undefined) void store.resource.refresh();
    seen.current = wrote;
  }, [store, wrote]);

  return { read, store };
}
