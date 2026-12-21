import { useEffect, useState } from 'react';

import { ApiError } from '../../api/errors';
import type { ProposalView } from '../../api/exec';
import type { SessionSummary } from '../../api/types';
import { useAuth } from '../../auth/AuthProvider';
import { useServices } from '../../services';

export type Load<T> = { status: 'loading' } | { status: 'ready'; value: T } | { status: 'error'; error: ApiError };

const loading = <T,>(): Load<T> => ({ status: 'loading' });
const toError = (e: unknown): ApiError => (e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed'));

export interface ProposalData {
  items: ProposalView[];
  more: boolean;
}

export interface InboxData {
  proposals: Load<ProposalData>;
  all: Load<SessionSummary[]>;
  triggerSessions: Load<SessionSummary[]>;
  mine: Load<SessionSummary[]>;
  /** Names of SRETriggers with a schedule; empty when the viewer can't read triggers. */
  scheduled: ReadonlySet<string>;
  expirySeconds: number;
}

const NONE: ReadonlySet<string> = new Set();

/** Polls every source on its own, so one failing read never blanks another section. */
export function useInbox(): InboxData {
  const { exec, sessions, k8s, auth } = useServices();
  const { whoami } = useAuth();
  const username = whoami?.username ?? null;
  const [proposals, setProposals] = useState<Load<ProposalData>>(loading);
  const [all, setAll] = useState<Load<SessionSummary[]>>(loading);
  const [triggerSessions, setTriggerSessions] = useState<Load<SessionSummary[]>>(loading);
  const [mine, setMine] = useState<Load<SessionSummary[]>>(loading);
  const [scheduled, setScheduled] = useState<ReadonlySet<string>>(NONE);
  const [expirySeconds, setExpiry] = useState(0);

  useEffect(() => {
    const ctl = new AbortController();
    const { signal } = ctl;
    const guard = <T,>(set: (l: Load<T>) => void) => ({
      ok: (value: T) => !signal.aborted && set({ status: 'ready', value }),
      fail: (e: unknown) => !signal.aborted && set({ status: 'error', error: toError(e) }),
    });
    const sessionsOf = (set: (l: Load<SessionSummary[]>) => void, filters: Parameters<typeof sessions.list>[0]) => {
      const g = guard(set);
      return sessions.list(filters, undefined, signal).then((r) => g.ok(r.sessions ?? []), g.fail);
    };

    const poll = () => {
      const gp = guard(setProposals);
      void exec.listProposals({ signal }).then((l) => gp.ok({ items: l.items ?? [], more: !!l.continue }), gp.fail);
      void sessionsOf(setAll, {});
      void sessionsOf(setTriggerSessions, { source: 'Trigger' });
      if (username) void sessionsOf(setMine, { requestedBy: username });
    };

    let timer: ReturnType<typeof setInterval> | undefined;
    void auth.loadConfig().then(
      (c) => c,
      () => null,
    ).then((c) => {
      if (signal.aborted) return;
      setExpiry(c?.proposalExpirySeconds ?? 0);
      const secs = c && c.inboxRefreshSeconds > 0 ? c.inboxRefreshSeconds : 30;
      poll();
      timer = setInterval(poll, secs * 1000);
    });
    // Scheduled-trigger pinning is best effort: a viewer who can't read triggers just gets no pinning.
    k8s.listTriggers(signal).then(
      (l) => !signal.aborted && setScheduled(new Set(l.items.filter((t) => t.spec?.schedule).map((t) => t.metadata.name))),
      () => undefined,
    );
    return () => {
      ctl.abort();
      if (timer) clearInterval(timer);
    };
  }, [exec, sessions, k8s, auth, username]);

  return { proposals, all, triggerSessions, mine, scheduled, expirySeconds };
}
