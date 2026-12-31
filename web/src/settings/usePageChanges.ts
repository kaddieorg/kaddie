import type { ProposalView } from '../api/exec';
import { rolloutOf } from '../data';
import type { SettingsPage } from '../routes';
import { useData } from '../services';
import { requestsOf } from '../sessions/changeWords';
import { justMerged } from '../sessions/merged';
import { justApplied, useAfterMerges } from '../sessions/rollout';
import { useReadTypes } from '../sessions/useReadType';
import { useResource, useResources, type ReadView } from '../state/resource';
import { isAbout, newestFirst, waitingChanges, type PageChange } from './waiting';

export interface PageChanges {
  proposals: ReadView<ProposalView[]>;
  /** The changes about the page that wait or are rolling out, newest first. None until all they are worked out from is read. */
  changes: PageChange[];
}

export function usePageChanges(page: SettingsPage): PageChanges {
  const data = useData();
  const proposals = useResource(data.proposals);
  const config = useResource(data.config).value;
  const { views, known } = useReadTypes(proposals.value ?? []);
  const now = Date.now();

  const applied = views.flatMap((view) => {
    const execution = view.proposal.status?.execution;
    const workload = isAbout(view, page) ? justApplied(execution?.phase, execution?.actedAt, requestsOf(view.proposal)) : null;
    return workload ? [{ view, workload }] : [];
  });
  const workloads = useResources(applied.map((a) => data.workload(a.workload)));
  const merged = views.filter((view) => justMerged(view.proposal, now) && isAbout(view, page));
  const after = useAfterMerges(merged.map((view) => view.proposal));

  if (config === undefined || !known) return { proposals, changes: [] };
  const rolling: PageChange[] = [
    ...applied.filter((_, i) => rolloutOf(workloads[i]?.value)).map(({ view }): PageChange => ({ view, stage: 'api', rolling: true })),
    ...merged.filter((_, i) => after[i]?.sync || after[i]?.rollout).map((view): PageChange => ({ view, stage: 'merged', rolling: true })),
  ];
  return { proposals, changes: [...waitingChanges(views, page, config.proposalExpirySeconds ?? 0, now), ...rolling].sort((a, b) => newestFirst(a.view, b.view)) };
}
