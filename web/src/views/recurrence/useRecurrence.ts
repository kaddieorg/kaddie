import { useEffect, useState } from 'react';

import { ApiError } from '../../api/errors';
import type { SessionSummary } from '../../api/types';
import { useExecApi, useServices, useSessionsApi } from '../../services';
import type { RecurrenceFilters } from '../../routes';
import { FETCH_CONCURRENCY, liveOutcome, pool } from '../timeline/model';
import { DEFAULT_RECURRENCE_THRESHOLD, listWindow, windowFrom } from './model';

export type Loaded =
  | { status: 'loading'; sessions: SessionSummary[] }
  | { status: 'ready'; sessions: SessionSummary[]; partial: boolean }
  | { status: 'error'; sessions: SessionSummary[]; error: ApiError };

/** Proposal outcomes one recurrence view reads live, at most. */
export const MAX_OUTCOME_READS = 60;

export type OutcomeState = 'open' | 'removed' | 'unread' | string;

export function useRecurrence(f: RecurrenceFilters) {
  const sessionsApi = useSessionsApi();
  const [state, setState] = useState<Loaded>({ status: 'loading', sessions: [] });
  const key = JSON.stringify({ object: f.object, namespace: f.namespace, trigger: f.trigger, from: f.from, to: f.to });
  useEffect(() => {
    const ctl = new AbortController();
    const q = JSON.parse(key) as RecurrenceFilters;
    const filters = {
      ...(q.object ? { object: q.object } : {}),
      ...(q.namespace ? { namespace: q.namespace } : {}),
      ...(q.trigger ? { trigger: q.trigger } : {}),
      ...(q.to ? { to: q.to } : {}),
      from: windowFrom({ ...(q.from ? { from: q.from } : {}) }, Date.now()),
    };
    setState({ status: 'loading', sessions: [] });
    listWindow(sessionsApi, filters, {
      signal: ctl.signal,
      onPage: (s) => !ctl.signal.aborted && setState({ status: 'loading', sessions: [...s] }),
    }).then(
      (r) => !ctl.signal.aborted && setState({ status: 'ready', sessions: r.sessions, partial: r.partial }),
      (e: unknown) =>
        !ctl.signal.aborted &&
        setState((s) => ({ status: 'error', sessions: s.sessions, error: e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed') })),
    );
    return () => ctl.abort();
  }, [key, sessionsApi]);
  return state;
}

export function useThreshold(): number {
  const { auth } = useServices();
  const [n, setN] = useState(DEFAULT_RECURRENCE_THRESHOLD);
  useEffect(() => {
    void auth.loadConfig().then(
      (c) => setN(typeof c.recurrenceThreshold === 'number' && c.recurrenceThreshold >= 0 ? c.recurrenceThreshold : DEFAULT_RECURRENCE_THRESHOLD),
      () => undefined,
    );
  }, [auth]);
  return n;
}

/** Live outcomes for a bounded set of proposal names; the rest read as unread. Nothing is kept past the view. */
export function useOutcomes(names: readonly string[]): ReadonlyMap<string, OutcomeState> {
  const exec = useExecApi();
  const [out, setOut] = useState<ReadonlyMap<string, OutcomeState>>(new Map());
  const key = names.join('\n');
  useEffect(() => {
    const ctl = new AbortController();
    const list = key ? key.split('\n').slice(0, MAX_OUTCOME_READS) : [];
    setOut(new Map());
    void pool(list, FETCH_CONCURRENCY, async (name) => {
      let v: OutcomeState = 'unread';
      try {
        const r = await exec.getProposal(name, ctl.signal);
        v = liveOutcome(r.proposal) || 'open';
      } catch (e) {
        if (ctl.signal.aborted) return;
        if (e instanceof ApiError && e.status === 404) v = 'removed';
      }
      setOut((m) => new Map(m).set(name, v));
    });
    return () => ctl.abort();
  }, [key, exec]);
  return out;
}
