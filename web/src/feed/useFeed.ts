/* The reads the Feed is worked out from, and what they make. Every one is shared, polled with inboxRefreshSeconds,
   silent on refresh and paused while the tab is hidden. */
import { useEffect } from 'react';

import type { ApiError } from '../api/errors';
import { useData, useServices } from '../services';
import { useMe } from '../sessions/useChange';
import { addedReadType, patchesReadRole, requestsOf, type KindOf } from '../sessions/changeWords';
import { useWaiting } from '../sessions/parts';
import { useResource, useResources } from '../state/resource';
import { useStore } from '../state/store';
import { useUi } from '../state/ui';
import type { LiveProposal } from '../api/k8s';
import { cardSessions, feedItems, inNamespaces, isShadowFiring, signalsOf, type FeedItem } from './feed';

/** A source that could not be read. The Feed shows what the others gave. */
export interface SourceFailure {
  /** What could not be read, as "Couldn’t read {what}." says it. */
  what: string;
  error: ApiError;
  retry: () => void;
}

export interface Feed {
  /** Every item, newest first, before the namespace choice and the tab. */
  items: FeedItem[];
  /** Every source has answered at least once: the numbers may be shown. */
  ready: boolean;
  /** Cards may be drawn: ready, or slow enough that what has arrived is better than nothing. */
  draw: boolean;
  /** True from 200 ms into the first read: the time for placeholders. */
  loading: boolean;
  /** Ten seconds in: what is still being read. */
  slow: readonly string[];
  failures: SourceFailure[];
  /** A refresh failed: the values on screen are from this time. */
  stale: { readAt: number; retry: () => void } | null;
  /** GET /api/events answers 404: this Kaddie does not collect warnings. */
  kubeAbsent: boolean;
  kindOf: KindOf;
  /** The other changes of GET /api/proposals, for a card's "ask for a new one". */
  siblings: readonly LiveProposal[];
  expirySeconds: number;
  now: number;
}

interface Source {
  what: string;
  value: unknown;
  error: ApiError | null;
  readAt: number | null;
  retry: () => unknown;
}

/** Summaries of GET /api/sessions are followed back to the first warning, and no further than this. */
const MOST_SESSIONS = 1000;

export function useFeed(): Feed {
  const data = useData();
  const { feed: memory, ui } = useServices();
  const me = useMe();
  const now = Date.now();

  const proposals = useResource(data.proposals);
  const events = useResource(data.events);
  const triggers = useResource(data.triggers);
  const kinds = useResource(data.kinds);
  const config = useResource(data.config);
  const list = data.sessionList('all', me);
  const pages = useResource(list.pages);

  const shadows = (triggers.value ?? []).filter(isShadowFiring).map((t) => data.shadowInstances(t.metadata.name));
  const instances = useResources(shadows);

  const writesRole = (proposals.value ?? []).some(({ proposal: p }) => p.spec.type === 'Git' && requestsOf(p).some(patchesReadRole));
  const role = useResource(writesRole ? data.readRole : null);
  const rules = role.value?.rules;
  const views = (proposals.value ?? []).map((view) => {
    const readType = rules && addedReadType(view.proposal, rules);
    return readType ? { ...view, readType } : view;
  });

  const expirySeconds = config.value?.proposalExpirySeconds ?? 0;
  const kindOf: KindOf = kinds.value ?? (() => undefined);
  const listed = pages.value?.sessions ?? [];
  const warnings = events.value?.state === 'read' ? events.value.warnings : [];
  const signals = signalsOf(
    warnings,
    instances.flatMap((r) => r?.value ?? []),
    kindOf,
  );

  const inList = new Set(listed.map((s) => s.id));
  const outside = pages.value || pages.error ? cardSessions(proposals.value ?? [], expirySeconds, now).filter((id) => !inList.has(id)) : [];
  const summaries = outside.map((id) => data.sessionSummary(id));
  const fetched = useResources(summaries);

  // Sessions are listed most recently active first, so the pages reach back far enough once their last is older than every warning.
  const since = Math.min(...signals.map((w) => w.first));
  const last = listed[listed.length - 1];
  const short = !!pages.value?.next && !!last && Date.parse(last.lastActivityAt) >= since && listed.length < MOST_SESSIONS;
  useEffect(() => {
    if (short) list.loadMore();
  }, [short, listed.length, list]);

  const sources: Source[] = [
    { what: 'the changes', ...proposals, retry: proposals.refresh },
    { what: 'the sessions', ...pages, retry: pages.refresh },
    { what: 'the warnings from Kubernetes', ...events, retry: events.refresh },
    { what: 'the triggers', ...triggers, retry: triggers.refresh },
    ...instances.map((r, i) => ({
      what: 'what the triggers in shadow mode match',
      value: r?.value,
      error: r?.error ?? null,
      readAt: r?.readAt ?? null,
      retry: () => shadows[i]?.refresh(),
    })),
    ...fetched.map((r, i) => ({ what: 'the sessions', value: r?.value, error: r?.error ?? null, readAt: r?.readAt ?? null, retry: () => summaries[i]?.refresh() })),
  ];

  const answered = (s: Source) => s.value !== undefined || s.error !== null;
  const pending = [
    ...sources.filter((s) => !answered(s)).map((s) => s.what),
    ...(short && !pages.error ? ['the sessions'] : []),
    ...(answered({ what: '', ...kinds, retry: kinds.refresh }) ? [] : ['the API types']),
    ...(answered({ what: '', ...config, retry: config.refresh }) ? [] : ['the settings']),
    ...(!writesRole || answered({ what: '', ...role, retry: role.refresh }) ? [] : ['what Kaddie can read']),
  ];
  const ready = memory.readOnce || pending.length === 0;
  useEffect(() => {
    if (pending.length === 0) memory.readOnce = true;
  }, [pending.length, memory]);

  const waiting = useWaiting(!ready);

  const failed = sources.filter((s) => s.error && s.value === undefined);
  const failures = [...new Set(failed.map((s) => s.what))].map((what): SourceFailure => {
    const same = failed.filter((s) => s.what === what);
    return { what, error: same[0]!.error!, retry: () => same.forEach((s) => void s.retry()) };
  });
  const old = sources.filter((s) => s.error && s.value !== undefined && s.readAt !== null);
  const stale = old.length ? { readAt: Math.min(...old.map((s) => s.readAt!)), retry: () => old.forEach((s) => void s.retry()) } : null;

  const items = feedItems({
    proposals: views,
    listed,
    fetched: (id) => {
      const i = outside.indexOf(id);
      if (i < 0) return undefined;
      // A session that could not be read for any other reason than being closed is not called closed.
      return fetched[i]?.value;
    },
    signals,
    triggers: triggers.value ?? [],
    kindOf,
    me,
    expirySeconds,
    now,
  });

  // Narrowing the namespaces lets go of a picked card that is no longer listed.
  const namespaces = useUi(ui, (s) => s.ns);
  const pick = useStore(memory.ui, (s) => s.pick);
  const hidden = !!pick && items.some((i) => i.key === pick) && !items.some((i) => i.key === pick && inNamespaces(i, namespaces));
  useEffect(() => {
    if (hidden) memory.ui.set((s) => ({ ...s, pick: null }));
  }, [hidden, memory]);

  return {
    items,
    ready,
    draw: ready || waiting.slow,
    loading: !ready && waiting.loading,
    slow: waiting.slow ? [...new Set(pending)] : [],
    failures,
    stale,
    kubeAbsent: events.value?.state === 'absent',
    kindOf,
    siblings: (proposals.value ?? []).map((v) => v.proposal),
    expirySeconds,
    now,
  };
}
