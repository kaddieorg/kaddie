import { useEffect, useMemo } from 'react';

import { arr, splitApiVersion } from '../api/decode';
import type { Preview, ProposalView } from '../api/exec';
import type { ResourceAddress } from '../api/resources';
import { useAuth } from '../auth/AuthProvider';
import { useData } from '../services';
import { useResource, useResources, type ReadView, type Resource } from '../state/resource';
import { changeBlock, executionOf, gitEdits, isOpenChange, isPreviewed, openStage, type AfterExecute, type ChangeBlock, type OpenStage } from './change';
import { changeRequest, type ChangeRequest, type LiveRead } from './fields';
import type { GitEdit } from './GitEdits';
import { gitStage } from './gitStage';
import { useReadType } from './useReadType';

export type Ran = Extract<AfterExecute, { kind: 'ran' }>;

export const useMe = (): string => useAuth().whoami?.username ?? '';

/** The changes that hold their session, by name. */
export function useOpenChanges(): ReadonlyMap<string, OpenStage> {
  const data = useData();
  const all = useResource(data.proposals).value;
  const expiry = useResource(data.config).value?.proposalExpirySeconds ?? 0;
  const now = Date.now();
  return new Map(
    (all ?? []).flatMap(({ proposal }): [string, OpenStage][] => {
      const stage = openStage(proposal, expiry, now);
      return stage ? [[proposal.metadata.name, stage]] : [];
    }),
  );
}

const addressOf = (r: ChangeRequest): ResourceAddress => {
  const { group, version } = splitApiVersion(r.apiVersion);
  return { group, version, resource: r.resource, namespace: r.namespace, name: r.name };
};

/** What this page's execute call answered still adds to the stored status. */
function stillTrue(ran: Ran | null, view: ProposalView | null | undefined): Ran | null {
  if (!ran || !view) return ran;
  const stored = executionOf(view.proposal);
  if (!stored) return ran;
  return stored.phase || stored.results.length > ran.execution.results.length ? null : ran;
}

/**
 * What the objects a change edits hold now, one entry per request.
 */
export function useLiveObjects(name: string, version: string, requests: readonly ChangeRequest[], open: boolean) {
  const data = useData();
  const objects = requests.map((r) => (open && r.verb !== 'create' && r.resource !== 'secrets' && r.name ? data.liveObject(addressOf(r), `${name}@${version}`) : null));
  const reads = useResources<LiveRead>(objects);
  return {
    live: (i: number): LiveRead => reads[i]?.value ?? { state: reads[i] ? 'loading' : 'unreadable' },
    reread: (): Promise<unknown> => Promise.all(objects.map((o) => o?.refresh())),
  };
}

export interface Change {
  /** Null until the proposal and the API types are read. */
  block: ChangeBlock | null;
  view: ReadView<ProposalView | null>;
  preview: ReadView<Preview>;
  previewResource: Resource<Preview> | null;
  requests: ChangeRequest[];
  /** The files a Git change edits. The same array until the change is read again. */
  edits: GitEdit[];
  /** Reads the objects the change edits again, so the table shows what they hold now. */
  rereadObjects: () => Promise<unknown>;
}

/**
 * One change with everything its block is drawn from. `previewing` is true once the block has been
 * on screen: only then is a dry run asked for.
 */
export function useChange(name: string, previewing: boolean, ran: Ran | null, drafted = ''): Change {
  const data = useData();
  const me = useMe();
  const view = useResource(data.proposal(name));
  const typed = useReadType(view.value);
  const all = useResource(data.proposals).value;
  const kinds = useResource(data.kinds);
  const config = useResource(data.config).value;
  const run = useResource(data.runState);
  const runKnown = run.value !== undefined || run.error !== null;
  const now = Date.now();
  const expirySeconds = config?.proposalExpirySeconds ?? 0;

  /* The change under this name is read as absent when it is not the one the record drafted (changeBlock). */
  const stored = view.value?.proposal;
  const proposal = stored && drafted && stored.metadata.uid !== drafted ? undefined : stored;
  const version = proposal?.metadata.resourceVersion ?? '';
  const applied = stillTrue(ran, view.value);
  const open = !!proposal && !applied?.execution.phase && isOpenChange(proposal, expirySeconds, now);
  const previewed = proposal?.spec.type === 'Git' ? isPreviewed(gitStage(proposal, expirySeconds, now)) : open;
  /* The run state is part of the key: what may be done with a change changes with it. */
  const previewResource = previewed && previewing && runKnown ? data.preview(name, `${version}\n${run.value?.resourceVersion ?? ''}`) : null;
  const preview = useResource(previewResource);

  /* The server previews the change as it is now. One that moved since it was read here is read again. */
  const { refresh } = view;
  const moved = proposal?.spec.type === 'Git' && preview.value?.resourceVersion !== version ? preview.value : undefined;
  useEffect(() => {
    if (moved) void refresh();
  }, [moved, refresh]);

  const requests = arr(proposal?.spec.api?.requests).map(changeRequest);
  const { live, reread: rereadObjects } = useLiveObjects(name, version, requests, open);
  const rawEdits = proposal?.spec.git?.edits;
  const edits = useMemo(() => gitEdits(rawEdits), [rawEdits]);
  /* The server reads the objects a Git change is compared with, for its preview. */
  const liveOf = proposal?.spec.type === 'Git' ? (): LiveRead => ({ state: preview.error ? 'unreadable' : 'loading' }) : live;

  const known = kinds.value !== undefined || kinds.error !== null;
  const block =
    typed.view === undefined || !typed.known || !known || config === undefined
      ? null
      : changeBlock({
          name,
          drafted,
          view: typed.view,
          preview: preview.value ?? null,
          ran: applied,
          live: liveOf,
          kindOf: kinds.value ?? (() => undefined),
          siblings: (all ?? []).map((v) => v.proposal),
          me,
          expirySeconds,
          now,
        });
  return { block, view, preview, previewResource, requests, edits, rereadObjects };
}

export { addressOf };
