import type { LiveProposal } from '../../api/k8s';
import type { SessionsApi } from '../../api/sessions';
import type { SessionSummary, WireRecord } from '../../api/types';
import { arr, num, obj, splitApiVersion, str } from '../../components/records/decode';
import type { ObjectRefFields } from '../../components/ObjectRef/resource';
import { proposalType } from '../proposals/model';

/** Bounds that keep one timeline view's cost per request fixed, whatever is stored. */
export const MAX_PROPOSALS = 300;
export const FETCH_CONCURRENCY = 6;
export const RECORD_PAGE = 1000;
export const MAX_RECORD_PAGES = 5;

export interface Result {
  index: number;
  outcome: string;
  message: string;
}

export interface Actor {
  role: string;
  who: string;
}

export interface FollowUp {
  /** The outcome the signal carried. */
  signalOutcome: string;
  /** The run the proposal-outcome trigger queued; absent when none was queued. */
  run?: { id: string; ended: boolean; outcome: string; summary: string };
  createdProposal: boolean;
}

export interface TimelineEntry {
  key: string;
  proposal: string;
  sessionId: string;
  trigger: string;
  runId: string;
  /** `live`: every field comes from the API server now. `record`: rebuilt from the session's records. */
  provenance: 'live' | 'record';
  time: string;
  type: string;
  outcome: string;
  /** Who acted. Null for a rebuilt entry: the signal does not carry it. */
  actors: Actor[] | null;
  targets: ObjectRefFields[];
  paths: string[];
  results: Result[];
  /** Present on rebuilt entries; live entries load it on request. */
  followUp?: FollowUp | null;
}

export function liveOutcome(p: LiveProposal): string {
  const st = p.status;
  if (st?.execution?.phase) return st.execution.phase;
  if (st?.pr?.state === 'Merged' || st?.pr?.state === 'Closed') return st.pr.state;
  return '';
}

function requestTargets(spec: unknown): ObjectRefFields[] {
  return arr(obj(obj(spec).api).requests).flatMap((q) => {
    const r = obj(q);
    if (!str(r.resource) || !str(r.name)) return [];
    const { group, version } = splitApiVersion(str(r.apiVersion));
    return [{ apiGroup: group, version, resource: str(r.resource), namespace: str(r.namespace), name: str(r.name) }];
  });
}

const editPaths = (spec: unknown): string[] =>
  arr(obj(obj(spec).git).edits)
    .map((e) => str(obj(e).path))
    .filter(Boolean);

const resultsOf = (v: unknown): Result[] =>
  arr(v).map((x, i) => ({ index: num(obj(x).index) || i, outcome: str(obj(x).outcome), message: str(obj(x).message) }));

export function liveEntry(p: LiveProposal, s: SessionSummary): TimelineEntry | null {
  const outcome = liveOutcome(p);
  if (!outcome) return null;
  const st = p.status ?? {};
  const git = proposalType(p) === 'Git';
  const actors: Actor[] = [];
  if (git) {
    if (st.approval?.actedBy) actors.push({ role: `recorded ${st.approval.phase ?? 'approval'}`, who: st.approval.actedBy });
    if (st.pr?.mergedBy) actors.push({ role: 'merged', who: st.pr.mergedBy });
    for (const a of st.pr?.approvedBy ?? []) actors.push({ role: 'approved the PR', who: a });
  } else if (st.execution?.actedBy) {
    actors.push({ role: 'acted', who: st.execution.actedBy });
  }
  return {
    key: `live:${p.metadata.name}`,
    proposal: p.metadata.name,
    sessionId: s.id,
    trigger: s.trigger ?? '',
    runId: p.spec.runId ?? '',
    provenance: 'live',
    time: st.execution?.actedAt ?? st.approval?.actedAt ?? p.metadata.creationTimestamp ?? s.lastActivityAt,
    type: proposalType(p),
    outcome,
    actors,
    targets: requestTargets(p.spec),
    paths: editPaths(p.spec),
    results: resultsOf(st.execution?.results),
  };
}

/** The proposal-outcome signal for a proposal, then what the run it queued did. */
export function followUpFor(records: readonly WireRecord[], proposal: string): { signal: WireRecord; followUp: FollowUp } | null {
  const signal = [...records].reverse().find((r) => r.type === 'signal' && str(obj(obj(r.data).object).name) === proposal && str(obj(obj(r.data).proposal).outcome));
  if (!signal) return null;
  const queued = records.find((r) => r.type === 'run_queued' && r.seq > signal.seq && r.run);
  const out: FollowUp = { signalOutcome: str(obj(obj(signal.data).proposal).outcome), createdProposal: false };
  if (queued) {
    const ended = records.find((r) => r.type === 'run_ended' && r.run === queued.run);
    out.run = {
      id: queued.run,
      ended: !!ended,
      outcome: str(obj(ended?.data).outcome),
      summary: str(obj(ended?.data).summary),
    };
    out.createdProposal = records.some((r) => r.type === 'proposal_created' && r.run === queued.run);
  }
  return { signal, followUp: out };
}

/** Rebuilds an entry for a proposal retention removed, from the records alone. Null when no outcome signal was seen. */
export function recordEntry(s: SessionSummary, records: readonly WireRecord[], proposal: string): TimelineEntry | null {
  const found = followUpFor(records, proposal);
  if (!found) return null;
  const created = records.find((r) => r.type === 'proposal_created' && str(obj(r.data).name) === proposal);
  const spec = obj(obj(created?.data).spec);
  const sig = obj(obj(found.signal.data).proposal);
  return {
    key: `record:${proposal}`,
    proposal,
    sessionId: s.id,
    trigger: s.trigger ?? '',
    runId: created?.run ?? '',
    provenance: 'record',
    time: found.signal.ts,
    type: str(sig.type) || str(spec.type),
    outcome: found.followUp.signalOutcome,
    actors: null,
    targets: requestTargets(spec),
    paths: editPaths(spec),
    results: [],
    followUp: found.followUp,
  };
}

export interface Fetched {
  records: WireRecord[];
  partial: boolean;
}

/** Pages one session's records, at most MAX_RECORD_PAGES pages. */
export async function fetchRecords(api: SessionsApi, id: string, signal?: AbortSignal): Promise<Fetched> {
  const records: WireRecord[] = [];
  let from = 0;
  for (let i = 0; i < MAX_RECORD_PAGES; i++) {
    const r = await api.get(id, from, RECORD_PAGE, signal);
    records.push(...r.records);
    from = r.nextSeq;
    if (!r.more) return { records, partial: false };
  }
  return { records, partial: true };
}

export async function pool<T>(items: readonly T[], size: number, work: (item: T) => Promise<void>, stop: () => boolean = () => false): Promise<void> {
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(size, items.length) }, async () => {
      while (next < items.length && !stop()) await work(items[next++]!);
    }),
  );
}

// ---- filters (client side, over the entries a window produced) ----

export interface EntryFilters {
  namespace?: string | undefined;
  object?: string | undefined;
  type?: string | undefined;
  actor?: string | undefined;
  trigger?: string | undefined;
  outcome?: string | undefined;
}

export function matchesFilters(e: TimelineEntry, f: EntryFilters): boolean {
  if (f.type && e.type !== f.type) return false;
  if (f.outcome && e.outcome !== f.outcome) return false;
  if (f.trigger && e.trigger !== f.trigger) return false;
  if (f.actor) {
    const who = f.actor.toLowerCase();
    if (!e.actors?.some((a) => a.who.toLowerCase().includes(who))) return false;
  }
  if (f.namespace && e.targets.length > 0 && !e.targets.some((t) => t.namespace === f.namespace)) return false;
  if (f.object) {
    const parts = f.object.split('/');
    const [ns, name] = [parts[2] ?? '', parts[3] ?? ''];
    if (e.targets.length > 0 && !e.targets.some((t) => t.name === name && (t.namespace ?? '') === ns)) return false;
  }
  return true;
}

export const targetKey = (t: ObjectRefFields): string => `${t.apiGroup ?? ''}/${t.resource ?? t.kind ?? ''}/${t.namespace ?? ''}/${t.name}`;

export interface EntryGroup {
  key: string;
  target?: ObjectRefFields;
  entries: TimelineEntry[];
}

export function groupByObject(entries: readonly TimelineEntry[]): EntryGroup[] {
  const m = new Map<string, EntryGroup>();
  for (const e of entries) {
    const targets: (ObjectRefFields | undefined)[] = e.targets.length > 0 ? e.targets : [undefined];
    for (const t of targets) {
      const key = t ? targetKey(t) : '';
      let g = m.get(key);
      if (!g) m.set(key, (g = { key, ...(t ? { target: t } : {}), entries: [] }));
      g.entries.push(e);
    }
  }
  return [...m.values()].sort((a, b) => (a.key === '' ? 1 : b.key === '' ? -1 : a.key < b.key ? -1 : 1));
}
