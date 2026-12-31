/* The list of sessions and the header of one.

   The title box narrows the pages already loaded: GET /api/sessions has no ?q= filter. */
import type { SessionFilters } from '../api/sessions';
import type { SessionSummary } from '../api/types';
import { plural } from '../ui/words';
import { isUndecided, type OpenStage } from './change';
import { GIT_STAGES } from './gitStage';
import { dayOf, momentOf, stamp, when, type Day, type Moment } from './time';

export type ListFilter = 'all' | 'mine' | 'trig';

export const LIST_FILTERS: readonly { id: ListFilter; label: string }[] = [
  { id: 'all', label: 'All' },
  { id: 'mine', label: 'Yours' },
  { id: 'trig', label: 'Triggers' },
];

/** The query GET /api/sessions takes for a tab. */
export function serverFilters(filter: ListFilter, me: string): SessionFilters {
  if (filter === 'mine') return { source: 'Human', requestedBy: me };
  return filter === 'trig' ? { source: 'Trigger' } : {};
}

export interface SessionRow {
  id: string;
  title: string;
  startedBy: { kind: 'trigger' } | { kind: 'person'; name: string };
  time: { iso: string; text: string };
  run: 'Queued' | 'Working' | 'Run failed' | 'Stopped' | null;
  toReview: string | null;
  pullRequest: string | null;
}

export interface SessionList {
  groups: { day: Day; rows: SessionRow[] }[];
  /** The namespaces the app is narrowed to, as the line above the list says them. Null for all. */
  scope: { kind: 'count'; text: string } | { kind: 'names'; names: string[] } | null;
  /** Shown instead of the groups when nothing is listed, else null. */
  empty: string | null;
  /** Shown under a list that has rows and no further page, else null. */
  end: 'That’s every session you can see.' | null;
}

export interface ListInput {
  sessions: readonly SessionSummary[];
  more: boolean;
  filter: ListFilter;
  namespaces: readonly string[];
  query: string;
  me: string;
  openChanges: ReadonlyMap<string, OpenStage>;
  now: number;
}

function runWord(s: SessionSummary): SessionRow['run'] {
  if (s.currentRun) return s.currentRun.state === 'Queued' ? 'Queued' : 'Working';
  if (s.lastRun && s.lastRun.outcome !== 'Completed') return s.lastRun.outcome === 'Failed' ? 'Run failed' : 'Stopped';
  return null;
}

function row(s: SessionSummary, input: ListInput, at: number): SessionRow {
  const open = s.proposals.flatMap((p) => input.openChanges.get(p) ?? []);
  const undecided = open.filter(isUndecided).length;
  return {
    id: s.id,
    title: s.title,
    startedBy: s.source === 'Trigger' ? { kind: 'trigger' } : { kind: 'person', name: s.requestedBy === input.me ? 'You' : s.requestedBy },
    time: { iso: new Date(at).toISOString(), text: when(at, input.now) },
    run: runWord(s),
    toReview: undecided ? `${plural(undecided, 'change')} to review` : null,
    pullRequest: open.includes('open') ? GIT_STAGES.open.strip : null,
  };
}

function matches(s: SessionSummary, input: ListInput, query: string): boolean {
  if (input.filter === 'mine' && !(s.source === 'Human' && s.requestedBy === input.me)) return false;
  if (input.filter === 'trig' && s.source !== 'Trigger') return false;
  /* A session that touched no namespace always stays. */
  if (input.namespaces.length && s.namespaces.length && !s.namespaces.some((n) => input.namespaces.includes(n))) return false;
  return !query || s.title.toLowerCase().includes(query);
}

export function sessionList(input: ListInput): SessionList {
  const typed = input.query.trim();
  const listed = input.sessions
    .filter((s) => matches(s, input, typed.toLowerCase()))
    .map((s) => ({ s, at: Date.parse(s.lastActivityAt) || 0 }))
    .sort((a, b) => b.at - a.at);
  const groups = (['Today', 'Yesterday', 'Earlier'] as const)
    .map((day) => ({ day, rows: listed.filter((l) => dayOf(l.at, input.now) === day).map((l) => row(l.s, input, l.at)) }))
    .filter((g) => g.rows.length > 0);
  const ns = input.namespaces;
  return {
    groups,
    scope: ns.length === 0 ? null : ns.length > 2 ? { kind: 'count', text: `Only ${ns.length} namespaces` } : { kind: 'names', names: [...ns] },
    /* Nothing is said to be missing while pages are unread: the list has no title filter on the server, so the
       session asked for may be on a later page (Rail.tsx reads on until the list fills or ends). */
    empty: listed.length || input.more ? null : typed ? `No session has “${typed}” in its title.` : input.filter === 'mine' ? 'You haven’t started a session yet.' : 'No sessions here yet.',
    end: listed.length && !input.more ? 'That’s every session you can see.' : null,
  };
}

export interface SessionHeader {
  title: string;
  startedBy: { kind: 'trigger'; trigger: string } | { kind: 'person'; name: string };
  created: Moment | null;
}

export function sessionHeader(s: SessionSummary, me: string, now: number): SessionHeader {
  const created = momentOf(s.createdAt, now);
  const at = Date.parse(s.createdAt);
  return {
    title: s.title,
    startedBy: s.source === 'Trigger' ? { kind: 'trigger', trigger: s.trigger ?? '' } : { kind: 'person', name: s.requestedBy === me ? 'you' : s.requestedBy },
    created: created && { ...created, text: dayOf(at, now) === 'Today' ? when(at, now).toLowerCase() : stamp(at) },
  };
}
