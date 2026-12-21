import { useCallback, useEffect, useRef, useState } from 'react';

import { ApiError, PermissionError } from '../../api/errors';
import type { SessionSummary } from '../../api/types';
import { useExecApi, useSessionsApi } from '../../services';
import type { SessionFilters } from '../../routes';
import { DAY_MS, DEFAULT_WINDOW_DAYS, listWindow } from '../recurrence/model';
import {
  FETCH_CONCURRENCY,
  MAX_PROPOSALS,
  fetchRecords,
  liveEntry,
  pool,
  recordEntry,
  type Fetched,
  type TimelineEntry,
} from './model';

export interface Progress {
  stage: 'listing' | 'checking' | 'rebuilding' | 'done';
  sessions: number;
  proposalsTotal: number;
  proposalsChecked: number;
  /** Proposals retention removed. */
  removed: number;
  /** Removed proposals whose session holds no proposal-outcome signal, so there is nothing to rebuild. */
  unobserved: number;
  /** Proposals or sessions that could not be read. */
  failed: number;
  sessionsPartial: boolean;
  proposalsCapped: boolean;
  recordsPartial: boolean;
}

const EMPTY: Progress = {
  stage: 'listing',
  sessions: 0,
  proposalsTotal: 0,
  proposalsChecked: 0,
  removed: 0,
  unobserved: 0,
  failed: 0,
  sessionsPartial: false,
  proposalsCapped: false,
  recordsPartial: false,
};

/** The filters the server applies; changing any of them rereads the window. */
export type WindowFilters = Pick<SessionFilters, 'namespace' | 'object' | 'trigger' | 'from' | 'to'>;

/**
 * Lists the window's sessions, reads each session's proposals live and, for the proposals retention removed,
 * reads that session's records. Everything is computed here, per request, and dropped with the view (U7).
 */
export function useTimeline(window: WindowFilters) {
  const sessionsApi = useSessionsApi();
  const exec = useExecApi();
  const [entries, setEntries] = useState<TimelineEntry[]>([]);
  const [progress, setProgress] = useState<Progress>(EMPTY);
  const [error, setError] = useState<ApiError | null>(null);
  const recordCache = useRef(new Map<string, Promise<Fetched>>());
  const key = JSON.stringify(window);

  useEffect(() => {
    const ctl = new AbortController();
    const { signal } = ctl;
    const w = JSON.parse(key) as WindowFilters;
    const filters: SessionFilters = { ...w, from: w.from || new Date(Date.now() - DEFAULT_WINDOW_DAYS * DAY_MS).toISOString() };
    const p: Progress = { ...EMPTY };
    const found: TimelineEntry[] = [];
    const publish = (patch: Partial<Progress> = {}) => {
      Object.assign(p, patch);
      if (!signal.aborted) {
        setProgress({ ...p });
        setEntries([...found]);
      }
    };
    recordCache.current = new Map();
    setEntries([]);
    setError(null);
    setProgress(EMPTY);

    const records = (id: string) => {
      let r = recordCache.current.get(id);
      if (!r) recordCache.current.set(id, (r = fetchRecords(sessionsApi, id, signal)));
      return r;
    };

    void (async () => {
      try {
        const listed = await listWindow(sessionsApi, filters, {
          signal,
          onPage: (s) => !signal.aborted && setProgress((x) => ({ ...x, sessions: s.length })),
        });
        const pairs = listed.sessions.flatMap((s) => s.proposals.map((name) => ({ s, name })));
        const capped = pairs.length > MAX_PROPOSALS;
        const work = pairs.slice(0, MAX_PROPOSALS);
        publish({ stage: 'checking', sessions: listed.sessions.length, sessionsPartial: listed.partial, proposalsTotal: work.length, proposalsCapped: capped });

        const gone = new Map<string, { s: SessionSummary; names: string[] }>();
        const gate: { denied: ApiError | null } = { denied: null };
        await pool(
          work,
          FETCH_CONCURRENCY,
          async ({ s, name }) => {
            try {
              const v = await exec.getProposal(name, signal);
              const e = liveEntry(v.proposal, s);
              if (e) found.push(e);
            } catch (e) {
              if (signal.aborted) return;
              if (e instanceof ApiError && e.status === 404) {
                const g = gone.get(s.id) ?? { s, names: [] };
                g.names.push(name);
                gone.set(s.id, g);
                p.removed++;
              } else if (e instanceof PermissionError) {
                gate.denied = e;
              } else {
                p.failed++;
              }
            }
            p.proposalsChecked++;
            publish();
          },
          () => gate.denied !== null,
        );
        if (gate.denied) {
          if (!signal.aborted) setError(gate.denied);
          publish({ stage: 'done' });
          return;
        }

        publish({ stage: 'rebuilding' });
        await pool([...gone.values()], FETCH_CONCURRENCY, async ({ s, names }) => {
          try {
            const r = await records(s.id);
            if (r.partial) p.recordsPartial = true;
            for (const name of names) {
              const e = recordEntry(s, r.records, name);
              if (e) found.push(e);
              else p.unobserved++;
            }
          } catch {
            if (!signal.aborted) p.failed++;
          }
          publish();
        });
        publish({ stage: 'done' });
      } catch (e) {
        if (signal.aborted) return;
        setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed'));
        publish({ stage: 'done' });
      }
    })();
    return () => ctl.abort();
  }, [key, sessionsApi, exec]);

  const loadRecords = useCallback(
    (id: string) => {
      let r = recordCache.current.get(id);
      if (!r) recordCache.current.set(id, (r = fetchRecords(sessionsApi, id)));
      return r;
    },
    [sessionsApi],
  );

  return { entries, progress, error, loadRecords };
}
