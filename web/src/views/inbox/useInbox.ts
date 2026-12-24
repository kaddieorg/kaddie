import { useEffect, useState } from 'react';

import type { ExecApi, ProposalView } from '../../api/exec';
import type { SessionSummary } from '../../api/types';
import { useAuth } from '../../auth/AuthProvider';
import { toApiError, type Load } from '../../hooks/useLoad';
import { listWindow } from '../../sessionWindow';
import { useServices } from '../../services';

/** Pages of 100 proposals, or 50 sessions, one poll reads of each source before it says the list is partial. */
export const INBOX_MAX_PAGES = 5;

const loading = <T,>(): Load<T> => ({ status: 'loading' });

/** What one source returned, and whether more exists than the pages read. */
export interface Paged<T> {
  items: T[];
  partial: boolean;
}

async function listProposals(exec: ExecApi, signal: AbortSignal): Promise<Paged<ProposalView>> {
  const items: ProposalView[] = [];
  let token: string | undefined;
  for (let page = 0; page < INBOX_MAX_PAGES; page++) {
    const l = await exec.listProposals({ signal, ...(token ? { continueToken: token } : {}) });
    items.push(...(l.items ?? []));
    token = l.continue || undefined;
    if (!token) return { items, partial: false };
  }
  return { items, partial: true };
}

export interface InboxData {
  proposals: Load<Paged<ProposalView>>;
  all: Load<Paged<SessionSummary>>;
  triggerSessions: Load<Paged<SessionSummary>>;
  mine: Load<Paged<SessionSummary>>;
  /** Names of SRETriggers with a schedule; empty when the viewer can't read triggers. */
  scheduled: ReadonlySet<string>;
  expirySeconds: number;
  /** When the last poll finished: every section ages and cuts off its items against this one instant. */
  now: number;
}

const NONE: ReadonlySet<string> = new Set();

/** Polls every source on its own, so one failing read never blanks another section. */
export function useInbox(): InboxData {
  const { exec, sessions, k8s, auth } = useServices();
  const { whoami } = useAuth();
  const username = whoami?.username ?? null;
  const [proposals, setProposals] = useState<Load<Paged<ProposalView>>>(loading);
  const [all, setAll] = useState<Load<Paged<SessionSummary>>>(loading);
  const [triggerSessions, setTriggerSessions] = useState<Load<Paged<SessionSummary>>>(loading);
  const [mine, setMine] = useState<Load<Paged<SessionSummary>>>(loading);
  const [scheduled, setScheduled] = useState<ReadonlySet<string>>(NONE);
  const [expirySeconds, setExpiry] = useState(0);
  const [now, setNow] = useState(() => Date.now());

  useEffect(() => {
    const ctl = new AbortController();
    const { signal } = ctl;
    const read = <T,>(set: (l: Load<T>) => void, get: () => Promise<T>) =>
      get().then(
        (value) => !signal.aborted && set({ status: 'ready', value }),
        (e: unknown) => !signal.aborted && set({ status: 'error', error: toApiError(e) }),
      );
    const sessionsOf = (set: (l: Load<Paged<SessionSummary>>) => void, filters: Parameters<typeof sessions.list>[0]) =>
      read(set, async () => {
        const r = await listWindow(sessions, filters, { maxPages: INBOX_MAX_PAGES, signal });
        return { items: r.sessions, partial: r.partial };
      });

    // A tick that finds the last poll still running is skipped, so slow reads never pile up.
    let polling = false;
    const poll = async () => {
      if (polling) return;
      polling = true;
      try {
        await Promise.all([
          read(setProposals, () => listProposals(exec, signal)),
          sessionsOf(setAll, {}),
          sessionsOf(setTriggerSessions, { source: 'Trigger' }),
          username ? sessionsOf(setMine, { requestedBy: username }) : undefined,
        ]);
      } finally {
        polling = false;
        if (!signal.aborted) setNow(Date.now());
      }
    };

    let timer: ReturnType<typeof setInterval> | undefined;
    void auth.loadConfig().then(
      (c) => c,
      () => null,
    ).then((c) => {
      if (signal.aborted) return;
      setExpiry(c?.proposalExpirySeconds ?? 0);
      const secs = c && c.inboxRefreshSeconds > 0 ? c.inboxRefreshSeconds : 30;
      void poll();
      timer = setInterval(() => void poll(), secs * 1000);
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

  return { proposals, all, triggerSessions, mine, scheduled, expirySeconds, now };
}
