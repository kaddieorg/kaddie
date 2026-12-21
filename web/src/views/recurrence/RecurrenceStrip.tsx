import { useEffect, useRef, useState } from 'react';

import type { ObjectRefData, SessionSummary, WireRecord } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { ObjectRef } from '../../components/ObjectRef';
import { routes } from '../../routes';
import { useSessionsApi } from '../../services';
import { DAY_MS } from '../../format';
import { DEFAULT_WINDOW_DAYS } from '../../sessionWindow';
import { stripCandidates, STRIP_QUERY_BUDGET } from './model';
import { objectFilter } from '../sessions/filters';

interface Count {
  others: number;
  more: boolean;
}

/**
 * "N other sessions touched this object in the last 30 days" (ui §6.2). Display only: nothing here is sent
 * to the model. One view spends at most STRIP_QUERY_BUDGET list calls, however many objects or records arrive.
 */
export function RecurrenceStrip({ summary, records }: { summary: SessionSummary; records: readonly WireRecord[] }) {
  const sessions = useSessionsApi();
  const [counts, setCounts] = useState<ReadonlyMap<string, Count>>(new Map());
  const asked = useRef(new Set<string>());
  const abort = useRef<AbortController | null>(null);
  const candidates = stripCandidates(summary, records);
  const candidateKey = candidates.map(objectFilter).join('\n');
  const sessionId = summary.id;

  // A new session starts a new budget and drops what the last one asked.
  useEffect(() => {
    const ctl = new AbortController();
    abort.current = ctl;
    asked.current = new Set();
    setCounts(new Map());
    return () => ctl.abort();
  }, [sessionId]);

  useEffect(() => {
    const from = new Date(Date.now() - DEFAULT_WINDOW_DAYS * DAY_MS).toISOString();
    for (const o of candidates) {
      const k = objectFilter(o);
      if (asked.current.has(k) || asked.current.size >= STRIP_QUERY_BUDGET) continue;
      asked.current.add(k);
      sessions.list({ object: k, from }, undefined, abort.current?.signal).then(
        (r) => {
          const others = r.sessions.filter((s) => s.id !== sessionId).length;
          setCounts((m) => new Map(m).set(k, { others, more: !!r.nextPageToken }));
        },
        () => undefined,
      );
    }
    // The budget is spent once per object, so the effect reruns only when the candidate set changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [candidateKey, sessions, sessionId]);

  const shown = candidates.filter((o) => (counts.get(objectFilter(o))?.others ?? 0) > 0);
  if (shown.length === 0) return null;
  return (
    <ul className="recurrence-strip" aria-label="Recurrence">
      {shown.map((o: ObjectRefData) => {
        const c = counts.get(objectFilter(o))!;
        return (
          <li key={objectFilter(o)}>
            {c.others}
            {c.more ? '+' : ''} other session{c.others === 1 && !c.more ? '' : 's'} touched this object in the last 30 days: <ObjectRef {...o} />{' '}
            (<AppLink to={routes.recurrence({ object: objectFilter(o) })}>recurrence view</AppLink>)
          </li>
        );
      })}
    </ul>
  );
}
