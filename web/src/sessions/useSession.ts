import { useCallback, useEffect, useReducer, useRef } from 'react';

import { ApiError, isApiError } from '../api/errors';
import { followSession } from '../api/sse';
import type { FollowEndReason, SessionSummary, WireRecord } from '../api/types';
import { useApi, useSessionsApi } from '../services';

export type FollowStatus =
  | { state: 'idle' }
  | { state: 'connecting' }
  | { state: 'live' }
  | { state: 'reconnecting'; because: string }
  | { state: 'stopped'; error: ApiError };

/** Why there is nothing of a session to show: it is gone, or this person may not read it. */
export type Lost = 'deleted' | 'hidden';

function lostBy(e: ApiError): Lost | null {
  if (e.status === 404 && e.code === 'NotFound') return 'deleted';
  return e.status === 403 && e.code === 'VisibilityDenied' ? 'hidden' : null;
}

export interface SessionState {
  /** Which session this is the state of. Null before there is one. */
  id: string | null;
  loading: boolean;
  error: ApiError | null;
  summary: SessionSummary | null;
  records: WireRecord[];
  follow: FollowStatus;
  /** Nothing of the session is kept once this is set. */
  lost: Lost | null;
}

type Action =
  | { type: 'reset'; id: string | null }
  | { type: 'page'; summary: SessionSummary; records: WireRecord[] }
  | { type: 'loaded' }
  | { type: 'error'; error: ApiError }
  | { type: 'lost'; why: Lost }
  | { type: 'record'; record: WireRecord }
  | { type: 'summary'; summary: SessionSummary }
  | { type: 'follow'; follow: FollowStatus };

const initial = (id: string | null): SessionState => ({ id, loading: id !== null, error: null, summary: null, records: [], follow: { state: 'idle' }, lost: null });

function reducer(s: SessionState, a: Action): SessionState {
  switch (a.type) {
    case 'reset':
      return initial(a.id);
    case 'page': {
      const lastSeq = s.records[s.records.length - 1]?.seq ?? 0;
      const fresh = a.records.filter((r) => r.seq > lastSeq);
      return { ...s, summary: a.summary, records: fresh.length > 0 ? [...s.records, ...fresh] : s.records };
    }
    case 'lost':
      return { ...initial(s.id), loading: false, lost: a.why };
    case 'loaded':
      return { ...s, loading: false };
    case 'error':
      return { ...s, loading: false, error: a.error };
    case 'record': {
      const lastSeq = s.records[s.records.length - 1]?.seq ?? 0;
      return a.record.seq > lastSeq ? { ...s, records: [...s.records, a.record] } : s;
    }
    case 'summary':
      return { ...s, summary: a.summary };
    case 'follow':
      return { ...s, follow: a.follow };
  }
}

const PAGE = 500;
const BACKOFF_MS = [500, 1000, 2000, 5000, 10000];

export interface UseSessionOptions {
  reconnectDelay?: (attempt: number) => number;
}

export function endAction(reason: FollowEndReason): 'stop' | 'reconnect' {
  return reason === 'VisibilityLost' || reason === 'Deleted' ? 'stop' : 'reconnect';
}

/** One session's records, loaded a page at a time and then followed. With no session it reads nothing. */
export function useSession(sessionId: string | null, opts: UseSessionOptions = {}): SessionState & { reload: () => void } {
  const api = useApi();
  const sessions = useSessionsApi();
  const [state, dispatch] = useReducer(reducer, sessionId, initial);
  const [epoch, reload] = useReducer((n: number) => n + 1, 0);
  const delay = opts.reconnectDelay ?? ((n: number) => BACKOFF_MS[Math.min(n, BACKOFF_MS.length - 1)] ?? 10000);

  const delayRef = useRef(delay);
  delayRef.current = delay;

  useEffect(() => {
    const ctl = new AbortController();
    dispatch({ type: 'reset', id: sessionId });
    if (sessionId === null) return;
    const id = sessionId;
    let held = 0;

    const sleep = (ms: number) =>
      new Promise<void>((resolve) => {
        const t = setTimeout(resolve, ms);
        ctl.signal.addEventListener('abort', () => (clearTimeout(t), resolve()), { once: true });
      });

    async function load(): Promise<boolean> {
      let from = 0;
      for (;;) {
        const page = await sessions.get(id, from, PAGE, ctl.signal);
        if (ctl.signal.aborted) return false;
        dispatch({ type: 'page', summary: page.summary, records: page.records });
        const last = page.records[page.records.length - 1];
        if (last) held = Math.max(held, last.seq);
        from = page.nextSeq;
        if (!page.more) return true;
      }
    }

    async function follow(): Promise<void> {
      let attempt = 0;
      while (!ctl.signal.aborted) {
        dispatch({ type: 'follow', follow: attempt === 0 ? { state: 'connecting' } : { state: 'reconnecting', because: 'the stream ended' } });
        try {
          const result = await followSession(
            api,
            id,
            held,
            {
              onRecord: (rec) => {
                if (rec.seq <= held) return;
                if (rec.seq !== held + 1) throw new GapError();
                held = rec.seq;
                dispatch({ type: 'record', record: rec });
              },
              onSummary: (summary) => dispatch({ type: 'summary', summary }),
            },
            ctl.signal,
            () => {
              attempt = 0;
              dispatch({ type: 'follow', follow: { state: 'live' } });
            },
          );
          if (ctl.signal.aborted) return;
          if (result.kind === 'end' && endAction(result.reason) === 'stop') {
            dispatch({ type: 'lost', why: result.reason === 'Deleted' ? 'deleted' : 'hidden' });
            return;
          }
        } catch (e) {
          if (ctl.signal.aborted) return;
          if (isApiError(e) && (e.status === 401 || e.status === 403 || e.status === 404)) {
            const why = lostBy(e);
            if (why) dispatch({ type: 'lost', why });
            else if (e.status !== 401) dispatch({ type: 'follow', follow: { state: 'stopped', error: e } });
            return;
          }
        }
        dispatch({ type: 'follow', follow: { state: 'reconnecting', because: 'the stream ended' } });
        await sleep(delayRef.current(attempt));
        attempt += 1;
      }
    }

    void (async () => {
      try {
        if (!(await load())) return;
        dispatch({ type: 'loaded' });
      } catch (e) {
        if (ctl.signal.aborted) return;
        const error = isApiError(e) ? e : new ApiError(0, 'Unknown', 'the request failed');
        const why = lostBy(error);
        dispatch(why ? { type: 'lost', why } : { type: 'error', error });
        return;
      }
      await follow();
    })();

    return () => ctl.abort();
  }, [api, sessions, sessionId, epoch]);

  // Between a change of session and the effect above, the state is still the last one's.
  const own = state.id === sessionId ? state : initial(sessionId);
  return { ...own, reload: useCallback(() => reload(), []) };
}

class GapError extends Error {
  constructor() {
    super('a record was missing from the stream');
  }
}
