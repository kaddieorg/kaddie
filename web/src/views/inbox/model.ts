import type { ProposalView } from '../../api/exec';
import type { SessionSummary } from '../../api/types';
import type { Reason } from '../../components/HighRiskFlag';
import { hasOutcome, isExpired, proposalType, riskReasons } from '../proposals/model';

export const DAY_MS = 24 * 3600 * 1000;

/** End reasons that mean a run was stopped rather than finished (harness run end reasons, Session Store §5.2). */
export const STOPPED_REASONS: ReadonlySet<string> = new Set([
  'ContextExhausted',
  'ResumeLimit',
  'Halted',
  'MaxTurns',
  'MaxToolCalls',
  'MaxInputTokens',
  'WallClock',
]);

const ms = (iso: string | undefined): number => (iso ? Date.parse(iso) : NaN);
const within24h = (iso: string | undefined, now: number): boolean => {
  const t = ms(iso);
  return !Number.isNaN(t) && now - t < DAY_MS && t <= now + 60_000;
};

export interface ProposalRow {
  view: ProposalView;
  name: string;
  created: number;
  type: 'Api' | 'Git' | 'Unknown';
  highRisk: boolean;
  reasons: Reason[];
}

const byNewest = (a: ProposalRow, b: ProposalRow) => b.created - a.created;

function rowOf(v: ProposalView): ProposalRow {
  const created = ms(v.proposal.metadata.creationTimestamp);
  return {
    view: v,
    name: v.proposal.metadata.name,
    created: Number.isNaN(created) ? 0 : created,
    type: proposalType(v.proposal),
    highRisk: v.highRisk,
    reasons: riskReasons(v),
  };
}

export function waitingProposals(items: ProposalView[], expirySeconds: number, now: number): ProposalRow[] {
  return items
    .filter((v) => !hasOutcome(v.proposal) && !isExpired(v.proposal, expirySeconds, now))
    .map(rowOf)
    .sort(byNewest);
}

export function recentHighRisk(items: ProposalView[], now: number): ProposalRow[] {
  return items
    .filter((v) => v.highRisk && within24h(v.proposal.metadata.creationTimestamp, now))
    .map(rowOf)
    .sort(byNewest);
}

export interface FindingGroup {
  trigger: string;
  scheduled: boolean;
  /** Scheduled and ran today: pinned at the top. */
  pinned: boolean;
  sessions: SessionSummary[];
}

const endedAt = (s: SessionSummary): number => ms(s.lastRun?.endedAt);
const sameDay = (a: number, b: number) => new Date(a).toDateString() === new Date(b).toDateString();

export function newFindings(sessions: SessionSummary[], scheduledTriggers: ReadonlySet<string>, now: number): FindingGroup[] {
  const fresh = sessions
    .filter((s) => s.source === 'Trigger' && within24h(s.lastRun?.endedAt, now))
    .sort((a, b) => endedAt(b) - endedAt(a));
  const groups = new Map<string, FindingGroup>();
  for (const s of fresh) {
    const trigger = s.trigger ?? '';
    let g = groups.get(trigger);
    if (!g) {
      const scheduled = scheduledTriggers.has(trigger);
      g = { trigger, scheduled, pinned: false, sessions: [] };
      groups.set(trigger, g);
    }
    g.sessions.push(s);
  }
  const out = [...groups.values()];
  for (const g of out) g.pinned = g.scheduled && g.sessions.some((s) => sameDay(endedAt(s), now));
  // Array.sort is stable, so groups keep their most-recent-first order within each class.
  return out.sort((a, b) => Number(b.pinned) - Number(a.pinned));
}

export const findingCount = (groups: FindingGroup[]): number => groups.reduce((n, g) => n + g.sessions.length, 0);

export function mySessions(sessions: SessionSummary[], username: string): SessionSummary[] {
  return sessions
    .filter((s) => s.requestedBy === username)
    .sort((a, b) => ms(b.lastActivityAt) - ms(a.lastActivityAt));
}

export function stoppedRuns(sessions: SessionSummary[], now: number): SessionSummary[] {
  return sessions
    .filter((s) => {
      const r = s.lastRun;
      return !!r && (r.outcome === 'Failed' || r.outcome === 'Aborted') && STOPPED_REASONS.has(r.reason) && within24h(r.endedAt, now);
    })
    .sort((a, b) => endedAt(b) - endedAt(a));
}

export function runState(s: SessionSummary): string {
  if (s.currentRun) return `${s.currentRun.state}, attempt ${s.currentRun.attempt}`;
  if (s.lastRun) return `${s.lastRun.outcome} (${s.lastRun.reason})`;
  return 'No run yet';
}

export function ageText(iso: string | undefined, now: number): string {
  const t = ms(iso);
  if (Number.isNaN(t)) return 'unknown age';
  const s = Math.max(0, Math.round((now - t) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

export function inboxTitle(count: number): string {
  return count > 0 ? `(${count}) Inbox · Kaddie` : 'Inbox · Kaddie';
}
