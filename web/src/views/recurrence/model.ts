import type { SessionsApi } from '../../api/sessions';
import type { ObjectRefData, SessionSummary, WireRecord } from '../../api/types';
import { arr, obj, objectRefs, splitApiVersion, str } from '../../components/records/decode';
import type { SessionFilters } from '../../routes';

export const DAY_MS = 86_400_000;
export const DEFAULT_WINDOW_DAYS = 30;
export const DEFAULT_RECURRENCE_THRESHOLD = 2;
/** Pages of 50 sessions one view reads before it says the list is partial. */
export const MAX_SESSION_PAGES = 10;

export const objectKey = (o: ObjectRefData): string => `${o.apiGroup}/${o.kind}/${o.namespace}/${o.name}`;

export interface Listed {
  sessions: SessionSummary[];
  /** True when the pages ran out before the server did. */
  partial: boolean;
}

/** Pages ListSessions for one filter set, stopping at maxPages. Nothing is kept past the call. */
export async function listWindow(
  api: SessionsApi,
  filters: SessionFilters,
  opts: { maxPages?: number; signal?: AbortSignal; onPage?: (sessions: SessionSummary[]) => void } = {},
): Promise<Listed> {
  const maxPages = opts.maxPages ?? MAX_SESSION_PAGES;
  const sessions: SessionSummary[] = [];
  let token: string | undefined;
  for (let page = 0; page < maxPages; page++) {
    const r = await api.list(filters, token, opts.signal);
    sessions.push(...r.sessions);
    opts.onPage?.(sessions);
    token = r.nextPageToken || undefined;
    if (!token) return { sessions, partial: false };
  }
  return { sessions, partial: true };
}

export interface Group {
  key: string;
  /** Set for the object grouping. */
  object?: ObjectRefData;
  sessions: SessionSummary[];
  byTrigger: Map<string, number>;
  bySource: Map<string, number>;
  first: string;
  last: string;
  proposals: string[];
  /** The session whose run ended last; absent when no session in the group has finished a run. */
  latest?: SessionSummary;
  possiblyUndercounted: boolean;
}

export type Grouping = 'object' | 'namespace' | 'trigger';
export const GROUPINGS: readonly Grouping[] = ['object', 'namespace', 'trigger'];

export const NO_TRIGGER = '(started by a person)';

function tally(m: Map<string, number>, k: string) {
  m.set(k, (m.get(k) ?? 0) + 1);
}

export function groupSessions(sessions: readonly SessionSummary[], by: Grouping): Group[] {
  const groups = new Map<string, Group>();
  for (const s of sessions) {
    const keys: { key: string; object?: ObjectRefData }[] =
      by === 'object'
        ? s.objects.map((o) => ({ key: objectKey(o), object: o }))
        : by === 'namespace'
          ? s.namespaces.map((n) => ({ key: n }))
          : [{ key: s.trigger || NO_TRIGGER }];
    for (const { key, object } of keys) {
      let g = groups.get(key);
      if (!g) {
        g = {
          key,
          ...(object ? { object } : {}),
          sessions: [],
          byTrigger: new Map(),
          bySource: new Map(),
          first: s.createdAt,
          last: s.createdAt,
          proposals: [],
          possiblyUndercounted: false,
        };
        groups.set(key, g);
      }
      g.sessions.push(s);
      tally(g.byTrigger, s.trigger || NO_TRIGGER);
      tally(g.bySource, s.source);
      if (s.createdAt < g.first) g.first = s.createdAt;
      if (s.createdAt > g.last) g.last = s.createdAt;
      for (const p of s.proposals) if (!g.proposals.includes(p)) g.proposals.push(p);
      if (s.lastRun && (!g.latest?.lastRun || s.lastRun.endedAt > g.latest.lastRun.endedAt)) g.latest = s;
      if (s.objectsTruncated) g.possiblyUndercounted = true;
    }
  }
  return [...groups.values()].sort((a, b) => b.sessions.length - a.sessions.length || (a.key < b.key ? -1 : 1));
}

/** Objects with more than `threshold` sessions in the window. */
export const recurring = (groups: readonly Group[], threshold: number): Group[] => groups.filter((g) => g.sessions.length > threshold);

export function windowFrom(filters: SessionFilters, now: number): string {
  return filters.from || new Date(now - DEFAULT_WINDOW_DAYS * DAY_MS).toISOString();
}

// ---- the session header strip ----

/** At most this many ListSessions queries per session view (ui §6.2). */
export const STRIP_QUERY_BUDGET = 5;

function pluralOf(kind: string): string {
  const k = kind.toLowerCase();
  if (k.endsWith('s') || k.endsWith('x')) return `${k}es`;
  if (k.endsWith('y')) return `${k.slice(0, -1)}ies`;
  return `${k}s`;
}

/** The trigger signal's object, then the targets of the session's proposals, each once. */
export function stripCandidates(summary: SessionSummary, records: readonly WireRecord[]): ObjectRefData[] {
  const out = new Map<string, ObjectRefData>();
  const add = (o: ObjectRefData) => {
    if (o.kind && o.name && !out.has(objectKey(o))) out.set(objectKey(o), o);
  };
  for (const r of records) {
    if (r.type !== 'signal') continue;
    const o = obj(obj(r.data).object);
    if (str(o.kind) && str(o.name)) {
      add({ apiGroup: str(o.apiGroup) || splitApiVersion(str(o.apiVersion)).group, kind: str(o.kind), namespace: str(o.namespace), name: str(o.name) });
    }
  }
  for (const r of records) {
    if (r.type !== 'proposal_created') continue;
    const d = obj(r.data);
    for (const q of arr(obj(obj(d.spec).api).requests)) {
      const req = obj(q);
      const group = splitApiVersion(str(req.apiVersion)).group;
      const hit = summary.objects.find(
        (o) => o.apiGroup === group && o.namespace === str(req.namespace) && o.name === str(req.name) && pluralOf(o.kind) === str(req.resource),
      );
      if (hit) add(hit);
    }
    for (const e of objectRefs(d.evidence)) add(e);
  }
  return [...out.values()];
}
