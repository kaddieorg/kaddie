/* The Feed. Everything on it is worked out from what the API already returns: SREProposals, Kubernetes warnings and
   SRETriggers. Session summaries only say where a change came from and whether Kaddie has looked at a warning. No
   model writes any of it.

   Pure: what was read goes in, and the cards, their order, their groups and their counts come out. The rule for the
   whole page: a card is here only while there is something for you to do about it. Sessions, and changes that are
   applied, merged, closed, dismissed or expired, have no card. */
import { arr, obj, splitApiVersion, str } from '../api/decode';
import type { WarningEvent } from '../api/events';
import type { ProposalView } from '../api/exec';
import type { LiveProposal, TriggerItem } from '../api/k8s';
import type { ObjectRefData, SessionSummary, TriggerInstance } from '../api/types';
import { executionOf, isOpenChange, replaced } from '../sessions/change';
import { headline, target, type KindOf } from '../sessions/changeWords';
import { changeRequest, type ChangeRequest } from '../sessions/fields';
import { GIT_STAGES, gitStage, type GitStage } from '../sessions/gitStage';
import { dayOf, type Day } from '../sessions/time';
import type { IconName } from '../ui/icons';
import { plural } from '../ui/words';
import { repositoryHead, warningHead } from './words';

/* ---------- The shapes ---------- */

export type FeedKind = 'review' | 'access' | 'repo' | 'pr' | 'failed' | 'warning' | 'broken';
/** The tabs over the Feed. */
export type FeedFilter = 'all' | 'changes' | 'warnings';
export const FEED_FILTERS: readonly { id: FeedFilter; label: string }[] = [
  { id: 'all', label: 'All' },
  { id: 'changes', label: 'Changes' },
  { id: 'warnings', label: 'Warnings' },
];

/** The colour strip of a card: what its label says, its icon and its colour. */
export interface Face {
  label: string;
  icon: IconName;
  tone: 'ask' | 'bad' | 'warn' | 'alarm' | 'info';
}

/**
 * One rule per card type. Which type a card is (standing, signalsOf, feedItems):
 *   review   an SREProposal with no status.execution.phase, not expired
 *   access   the same, where GET /api/proposals also returns readType
 *   repo     the same, where GET /api/proposals also returns repository
 *   pr       a Git proposal whose pull request is open
 *   failed   status.execution.phase Failed or PartiallyExecuted, or a Git proposal whose pull request was not opened,
 *            until the same spec.sessionId makes a newer one
 *   warning  an entry of GET /api/events, or a current instance of a trigger in shadow mode, that no change covers
 *            and no running session is looking at
 *   broken   an SRETrigger whose Valid condition is False
 * A Git proposal is a review or access card until someone decides on it (gitStanding). `waits`: it is in the group
 * "Waiting for you".
 */
const KINDS: Record<FeedKind, Face & { tab: 'changes' | 'warnings'; waits: boolean }> = {
  review: { label: 'Change to review', icon: 'edit', tone: 'ask', tab: 'changes', waits: true },
  access: { label: 'Access request', icon: 'key', tone: 'ask', tab: 'changes', waits: true },
  repo: { label: 'Repository request', icon: 'edit', tone: 'ask', tab: 'changes', waits: true },
  pr: { label: GIT_STAGES.open.strip, icon: GIT_STAGES.open.icon, tone: 'ask', tab: 'changes', waits: true },
  failed: { label: 'Change failed', icon: 'bad', tone: 'bad', tab: 'changes', waits: false },
  warning: { label: 'Warning from Kubernetes', icon: 'bad', tone: 'warn', tab: 'warnings', waits: false },
  broken: { label: 'Trigger not working', icon: 'bad', tone: 'alarm', tab: 'warnings', waits: false },
};

const FAILED = { failed: KINDS.failed.label, partly: 'Change partly applied', notopened: GIT_STAGES.notopened.strip } as const;

/**
 * Something that is wrong with an object. Two sources say so: Kubernetes, and a trigger in shadow mode that
 * matches right now. Both become the same card. An active trigger has none: it starts a session, which ends in
 * a change or leaves the warning.
 */
export type Signal = {
  owner: ObjectRefData;
  first: number;
  last: number;
  count: number;
} & (
  | {
      source: 'kubernetes';
      about: ObjectRefData;
      reason: string;
      message: string;
      component: string;
    }
  | {
      source: 'shadow';
      trigger: string;
    }
);

/** The newest session that looked at a warning and has finished a run. */
export interface LastLook {
  session: string;
  endedAt: number;
  completed: boolean;
}

/** Who a change came from. */
export type Origin =
  | { from: 'trigger'; trigger: string }
  | { from: 'person'; who: string; title: string }
  /** The session is gone, closed to this person, or the change names none. */
  | { from: 'unknown' }
  | { from: 'reading' };

interface ItemBase {
  /** Names the card: the card picked in the Feed and the card pinned above a conversation. */
  key: string;
  /**
   * The card's time.
   */
  at: number;
  /**
   * The namespaces the card is about. Empty belongs to none, so every choice shows it.
   */
  spaces: readonly string[];
  /**
   * The objects the card names and the Cluster page can ring and number.
   */
  marks: readonly ObjectRefData[];
  /** The objects an open change would create. The Cluster page draws each as a proposed card, which the item marks. */
  creates?: readonly ObjectRefData[];
  /**
   * Built from stored fields by fixed rules. SREProposal has no title field.
   */
  head: string;
}

interface ChangeFields {
  name: string;
  view: ProposalView;
  session: string;
  origin: Origin;
  /** Null for a change that is applied to the cluster directly. */
  stage: GitStage | null;
  /** A warning this change covers: the card says one line about it. Null once the change was applied or tried. */
  warned: Signal | null;
}

export type FeedItem = ItemBase &
  (
    | (ChangeFields & {
        kind: 'review' | 'access' | 'repo' | 'pr';
      })
    | (ChangeFields & {
        kind: 'failed';
        how: keyof typeof FAILED;
      })
    | { kind: 'warning'; signal: Signal; looked: LastLook | null }
    | {
        kind: 'broken';
        trigger: string;
        reason: string;
        message: string;
      }
  );

export type ChangeItem = Extract<FeedItem, { name: string }>;

/**
 * The strip of a card.
 */
export function faceOf(item: FeedItem): Face {
  if (item.kind === 'warning' && item.signal.source === 'shadow') return { label: 'Trigger fired in shadow mode', icon: 'eye', tone: 'info' };
  const { label, icon, tone } = KINDS[item.kind];
  return { label: item.kind === 'failed' ? FAILED[item.how] : label, icon, tone };
}

/** What waits for someone: an open change, a request and an open pull request. Warnings are never in this group. */
export const isWaiting = (item: FeedItem): boolean => KINDS[item.kind].waits;

/** Whether the card has a Dismiss button. A pull request is closed on the git host. */
export const canDismiss = (item: FeedItem): boolean =>
  (item.kind === 'review' || item.kind === 'access' || item.kind === 'repo') && (item.stage === null || item.stage === 'review');

/* ---------- Signals ---------- */

const time = (ts: string | undefined): number => Date.parse(ts ?? '');

/**
 * The object a trigger instance is about.
 */
export function subjectOf(n: TriggerInstance, kindOf: KindOf): ObjectRefData | null {
  if (typeof n.subject !== 'object' || n.subject === null) return null;
  const { apiVersion, resource, namespace, name } = n.subject;
  return { apiGroup: splitApiVersion(apiVersion).group, kind: kindOf(apiVersion, resource) ?? resource, namespace, name };
}

export function signalsOf(events: readonly WarningEvent[], instances: readonly TriggerInstance[], kindOf: KindOf): Signal[] {
  const warnings = events.map(
    (e): Signal => ({
      source: 'kubernetes',
      owner: e.owner,
      about: e.involvedObject,
      first: time(e.firstTimestamp),
      last: time(e.lastTimestamp),
      count: e.count,
      reason: e.reason,
      message: e.message,
      component: e.reportingComponent,
    }),
  );
  const shadows = instances.flatMap((n): Signal[] => {
    const owner = n.currentlyFiring ? subjectOf(n, kindOf) : null;
    const at = time(n.lastFired);
    if (!owner || Number.isNaN(at)) return [];
    return [{ source: 'shadow', trigger: n.trigger, owner, first: at, last: at, count: n.countFired }];
  });
  return [...warnings, ...shadows];
}

/** A trigger in shadow mode that matches right now: only its instances are read. */
export const isShadowFiring = (t: TriggerItem): boolean => t.spec?.mode === 'Shadow' && (t.status?.firingInstances ?? 0) > 0;

/* ---------- Has Kaddie looked at it ---------- */

const sameObject = (a: ObjectRefData, b: ObjectRefData) => a.kind === b.kind && a.namespace === b.namespace && a.name === b.name;

/** Did this session look at the object after the warning began? */
const looked = (s: SessionSummary, w: Signal): boolean => s.objects.some((o) => sameObject(o, w.owner)) && (!!s.currentRun || time(s.lastRun?.endedAt) >= w.first);

export function lastLook(sessions: readonly SessionSummary[], w: Signal): LastLook | null {
  let newest: LastLook | null = null;
  for (const s of sessions) {
    if (!s.lastRun || !looked(s, w)) continue;
    const endedAt = time(s.lastRun.endedAt);
    if (!newest || endedAt > newest.endedAt) newest = { session: s.id, endedAt, completed: s.lastRun.outcome === 'Completed' };
  }
  return newest;
}

/** A warning Kaddie has investigated stays off the Feed until Kubernetes reports it again: until its newest event is later than the end of that run. */
const settled = (look: LastLook | null, w: Signal): boolean => !!look && look.completed && w.last <= look.endedAt;

/* ---------- Changes ---------- */

type Standing = 'review' | 'access' | 'repo' | 'pr' | 'failed' | null;

const isGit = (p: LiveProposal): boolean => p.spec.type === 'Git';

/** The requests of a change. Those of a Git proposal are the rendered ones: none until it is rendered. */
const requestsOf = (p: LiveProposal): ChangeRequest[] => arr(isGit(p) ? p.status?.render?.requests : p.spec.api?.requests).map(changeRequest);

/** When a Git proposal last moved. Its status has no time for a pull request being opened. */
const movedAt = (p: LiveProposal): string => p.status?.pushFailure?.at || p.status?.approval?.actedAt || p.metadata.creationTimestamp || '';

function gitStanding(view: ProposalView, stage: GitStage, siblings: readonly LiveProposal[]): Standing {
  switch (stage) {
    case 'rendering':
    case 'review':
      return view.readType ? 'access' : 'review';
    case 'open':
      return 'pr';
    case 'notopened':
      return replaced(view.proposal, movedAt(view.proposal), siblings) ? null : 'failed';
    case 'opening':
    case 'merged':
    case 'closed':
    case 'dismissed':
    case 'expired':
      return null;
  }
}

/** Whether a change has a card, and which: the rules of KINDS. */
function standing(view: ProposalView, siblings: readonly LiveProposal[], expirySeconds: number, now: number): Standing {
  const p = view.proposal;
  if (isGit(p)) return gitStanding(view, gitStage(p, expirySeconds, now), siblings);
  const execution = executionOf(p);
  if (execution?.phase) {
    const stopped = execution.phase === 'Failed' || execution.phase === 'PartiallyExecuted';
    return stopped && !replaced(p, execution.actedAt, siblings) ? 'failed' : null;
  }
  if (!isOpenChange(p, expirySeconds, now)) return null;
  return view.readType ? 'access' : view.repository ? 'repo' : 'review';
}

/** The sessions the changes with a card came from: any that is not in the pages of the list is read on its own. */
export function cardSessions(proposals: readonly ProposalView[], expirySeconds: number, now: number): string[] {
  const siblings = proposals.map((v) => v.proposal);
  const ids = proposals.flatMap((v) => (v.proposal.spec.sessionId && standing(v, siblings, expirySeconds, now) ? [v.proposal.spec.sessionId] : []));
  return [...new Set(ids)].sort();
}

function originOf(session: SessionSummary | null | undefined, id: string, me: string): Origin {
  if (!id || session === null) return { from: 'unknown' };
  if (!session) return { from: 'reading' };
  if (session.source === 'Trigger') return { from: 'trigger', trigger: session.trigger ?? '' };
  return { from: 'person', who: session.requestedBy === me ? 'You' : session.requestedBy, title: session.title };
}

/** How many changes that wait for someone touch each namespace: the numbers in the namespace picker. */
export function openByNamespace(proposals: readonly ProposalView[], expirySeconds: number, now: number): Record<string, number> {
  const counts: Record<string, number> = {};
  const siblings = proposals.map((v) => v.proposal);
  for (const v of proposals) {
    const kind = standing(v, siblings, expirySeconds, now);
    if (!kind || !KINDS[kind].waits) continue;
    for (const n of spacesOf(requestsOf(v.proposal).map((r) => r.namespace))) counts[n] = (counts[n] ?? 0) + 1;
  }
  return counts;
}

const spacesOf = (namespaces: readonly string[]): string[] => [...new Set(namespaces.filter(Boolean))];

/* ---------- Triggers that can't run ---------- */

/** When a trigger's spec was last written: the newest metadata.managedFields[].time outside status, because the Valid condition has no time. */
function editedAt(t: TriggerItem): number {
  const times = arr(t.metadata.managedFields)
    .map(obj)
    .filter((f) => f.subresource !== 'status')
    .map((f) => time(str(f.time)))
    .filter((n) => !Number.isNaN(n));
  return times.length ? Math.max(...times) : time(str(t.metadata.creationTimestamp)) || 0;
}

/* ---------- The items ---------- */

export interface FeedInput {
  proposals: readonly ProposalView[];
  listed: readonly SessionSummary[];
  fetched: (id: string) => SessionSummary | null | undefined;
  signals: readonly Signal[];
  triggers: readonly TriggerItem[];
  kindOf: KindOf;
  me: string;
  expirySeconds: number;
  now: number;
}

export function feedItems(input: FeedInput): FeedItem[] {
  const { kindOf, expirySeconds, now } = input;
  const byId = new Map(input.listed.map((s) => [s.id, s]));
  const sessionOf = (id: string) => byId.get(id) ?? input.fetched(id);

  const siblings = input.proposals.map((v) => v.proposal);
  const changes = input.proposals
    .map((view) => {
      const p = view.proposal;
      const execution = executionOf(p);
      // An execution without a phase is a change that stopped before a step and is still open.
      const acted = execution?.phase ? execution : null;
      return {
        view,
        acted,
        execution,
        stage: isGit(p) ? gitStage(p, expirySeconds, now) : null,
        standing: standing(view, siblings, expirySeconds, now),
        at: time(isGit(p) ? movedAt(p) : acted?.actedAt || p.metadata.creationTimestamp) || 0,
        warned: null as Signal | null,
      };
    })
    .sort((a, b) => b.at - a.at);

  const known = [...input.listed];
  for (const id of new Set(siblings.map((p) => p.spec.sessionId ?? ''))) {
    const s = id && !byId.has(id) ? input.fetched(id) : null;
    if (s) known.push(s);
  }

  const warnings: FeedItem[] = [];
  for (const w of input.signals) {
    // An open change covers a warning its session looked at, also while its pull request is being opened and it has no
    // card. A closed one covers it until the warning is seen again.
    const covering = changes.find((c) => {
      const id = c.view.proposal.spec.sessionId;
      const s = id ? sessionOf(id) : null;
      return !!s && looked(s, w) && (c.acted ? w.last <= time(c.acted.actedAt) : c.standing !== null || c.stage === 'opening');
    });
    if (covering) {
      covering.warned = w;
      continue;
    }
    if (known.some((s) => s.currentRun && looked(s, w))) continue;
    const look = lastLook(known, w);
    if (settled(look, w)) continue;
    const about = w.source === 'kubernetes' ? w.about : w.owner;
    const id = `${w.owner.namespace}/${w.owner.kind}/${w.owner.name}`;
    warnings.push({
      kind: 'warning',
      key: w.source === 'shadow' ? `warning:${w.trigger}:${id}` : `warning:${id}`,
      at: w.last,
      spaces: spacesOf([w.owner.namespace]),
      marks: sameObject(about, w.owner) ? [w.owner] : [w.owner, about],
      head: warningHead(w),
      signal: w,
      looked: look,
    });
  }

  const cards = changes.flatMap((c): FeedItem[] => {
    if (!c.standing) return [];
    const p = c.view.proposal;
    const requests = requestsOf(p);
    const session = p.spec.sessionId ?? '';
    const covered = c.warned ? (c.warned.source === 'kubernetes' ? [c.warned.owner, c.warned.about] : [c.warned.owner]) : [];
    const base = {
      key: `${c.standing}:${p.metadata.name}`,
      at: c.at,
      spaces: spacesOf(requests.map((r) => r.namespace)),
      // An object a change would create is not in the cluster until that request has run.
      marks: [...requests.flatMap((r, i) => (r.verb !== 'create' || c.execution?.results[i]?.outcome === 'Succeeded' ? [target(r, kindOf)] : [])), ...covered],
      head: c.view.repository ? repositoryHead(c.view.repository) : headline(c.view, kindOf),
      name: p.metadata.name,
      view: c.view,
      session,
      origin: originOf(session ? sessionOf(session) : null, session, input.me),
      stage: c.stage,
      warned: c.acted ? null : c.warned,
    };
    if (c.standing === 'failed') return [{ ...base, kind: 'failed', how: c.stage ? 'notopened' : c.acted?.phase === 'PartiallyExecuted' ? 'partly' : 'failed' }];
    const creates = requests.flatMap((r, i) => (r.verb === 'create' && c.execution?.results[i]?.outcome !== 'Succeeded' ? [target(r, kindOf)] : []));
    return [{ ...base, creates, kind: c.standing }];
  });

  const broken = input.triggers.flatMap((t): FeedItem[] => {
    const valid = t.status?.conditions?.find((c) => c.type === 'Valid' && c.status === 'False');
    if (!valid) return [];
    const name = t.metadata.name;
    return [
      {
        kind: 'broken',
        key: `broken:${name}`,
        at: editedAt(t),
        spaces: [],
        marks: [{ apiGroup: 'kaddie.org', kind: 'SRETrigger', namespace: '', name }],
        head: `${name} can’t run`,
        trigger: name,
        reason: valid.reason ?? '',
        message: valid.message ?? '',
      },
    ];
  });

  return [...cards, ...warnings, ...broken].sort((a, b) => b.at - a.at);
}

/* ---------- What is drawn ---------- */

export const inNamespaces = (item: FeedItem, namespaces: readonly string[]): boolean =>
  !namespaces.length || !item.spaces.length || item.spaces.some((n) => namespaces.includes(n));

export interface FeedView {
  /** The number on each tab. All is also the number on the Feed button. */
  counts: Record<FeedFilter, number>;
  /** "Waiting for you": the items of `isWaiting`, newest first, whatever their age. */
  waiting: FeedItem[];
  /** Everything else, newest first, split by the day of the card's own time. */
  days: { day: Day; items: FeedItem[] }[];
  /** The line above the first card while namespaces are picked. `nowhere`: a card that belongs to none is listed too. */
  scope: (({ count: string } | { names: readonly string[] }) & { nowhere: boolean }) | null;
  /** The line under the last card. It is also what an empty Feed says. */
  end: string;
}

export function feedView(items: readonly FeedItem[], namespaces: readonly string[], filter: FeedFilter, now: number): FeedView {
  const all = items.filter((i) => inNamespaces(i, namespaces));
  const of = (f: FeedFilter) => (f === 'all' ? all : all.filter((i) => KINDS[i.kind].tab === f));
  const list = of(filter);
  const rest = list.filter((i) => !isWaiting(i));
  const nowhere = list.some((i) => !i.spaces.length);
  return {
    counts: { all: all.length, changes: of('changes').length, warnings: of('warnings').length },
    waiting: list.filter(isWaiting),
    days: (['Today', 'Yesterday', 'Earlier'] as const).map((day) => ({ day, items: rest.filter((i) => dayOf(i.at, now) === day) })).filter((g) => g.items.length > 0),
    scope: !namespaces.length
      ? null
      : namespaces.length > 3
        ? { count: plural(namespaces.length, 'namespace'), nowhere }
        : { names: namespaces, nowhere },
    end: `${list.length ? 'That’s everything you can act on' : 'There’s nothing to act on'}${namespaces.length ? ' in those namespaces' : ''}.`,
  };
}
