/* The block a change is reviewed and applied in, inside the conversation that drafted it.

   Pure: the live SREProposal, its preview and the objects it names go in, and what the block says comes out.
   Nothing here is a judgement by the page: the first request to fail stops a change, a 403 is the viewer's own
   permissions, and execute pauses before a later step whose dry run had not passed, leaving the change open for the
   person to continue or stop. */
import { arr, obj, str } from '../api/decode';
import type { ExecuteResponse, Preview, ProposalView, Refusal } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import { plural } from '../ui/words';
import {
  VERBS,
  dryRunLine,
  headlineOf,
  mark,
  removedReadType,
  resultLine,
  target,
  testLine,
  tested,
  type DryRunLine,
  type Failed,
  type KindOf,
  type RequestView,
} from './changeWords';
import { changeRequest, requestFields, type LiveRead } from './fields';
import { momentOf, type Moment } from './time';

/* ---------- What happened to a change ---------- */

export interface RequestResult {
  outcome: 'Succeeded' | 'Failed' | 'Skipped';
  /** The API server's message. */
  message: string;
}

export interface Execution {
  /** Empty while the change is still open, even when some requests are applied. */
  phase: string;
  actedBy: string;
  actedAt: string;
  /** In request order. */
  results: RequestResult[];
}

const result = (v: unknown): RequestResult => {
  const o = obj(v);
  return { outcome: o.outcome === 'Succeeded' || o.outcome === 'Skipped' ? o.outcome : 'Failed', message: str(o.message) };
};

export function executionOf(p: LiveProposal): Execution | null {
  const e = p.status?.execution;
  return e ? { phase: e.phase ?? '', actedBy: e.actedBy ?? '', actedAt: e.actedAt ?? '', results: arr(e.results).map(result) } : null;
}

/** What one call of execute answered. */
export type AfterExecute =
  /** `paused` is set when it stopped before a request and left the change open. */
  | { kind: 'ran'; execution: Execution; paused: { before: number; reason: string } | null }
  /** The object moved since the preview: draw this one and ask again. */
  | { kind: 'changed'; preview: Preview }
  | { kind: 'refused'; refusals: Refusal[] };

export function afterExecute(response: ExecuteResponse, me: string, at: string): AfterExecute {
  if (response.result === 'Changed') return { kind: 'changed', preview: response.preview };
  if (response.result === 'Refused') return { kind: 'refused', refusals: response.refusals };
  const results = response.results.map(result);
  return response.result === 'Paused'
    ? { kind: 'ran', execution: { phase: '', actedBy: me, actedAt: at, results }, paused: { before: response.stoppedBefore, reason: response.stopReason } }
    : { kind: 'ran', execution: { phase: response.phase, actedBy: me, actedAt: at, results }, paused: null };
}

/** How many leading requests are recorded as applied (pkg/apis/v1alpha1 Applied). */
function applied(execution: Execution | null): number {
  const results = execution?.results ?? [];
  const stop = results.findIndex((r) => r.outcome !== 'Succeeded');
  return stop < 0 ? results.length : stop;
}

function expired(p: LiveProposal, execution: Execution | null, expirySeconds: number, now: number): boolean {
  const created = Date.parse(p.metadata.creationTimestamp ?? '');
  return expirySeconds > 0 && applied(execution) === 0 && now >= created + expirySeconds * 1000;
}

/** Whether a change still waits for someone: no outcome and not expired. */
export function isOpenChange(p: LiveProposal, expirySeconds: number, now: number): boolean {
  const execution = executionOf(p);
  return p.spec.type !== 'Git' && !execution?.phase && !expired(p, execution, expirySeconds, now);
}

/** Whether a newer change from the same session already took this one's place. */
export function replaced(p: LiveProposal, actedAt: string, siblings: readonly LiveProposal[]): boolean {
  const session = p.spec.sessionId;
  return !!session && siblings.some((s) => s.spec.sessionId === session && Date.parse(s.metadata.creationTimestamp ?? '') > Date.parse(actedAt));
}

/* ---------- The block ---------- */

interface Base {
  name: string;
  headline: string;
  /**
   * The strip: label, icon and tone.
   */
  label: string;
  icon: 'edit' | 'key' | 'check' | 'close' | 'bad' | 'clock';
  tone: 'ask' | 'ok' | 'calm' | 'bad';
  time: Moment | null;
  justification: string;
  access: { resource: string; allows: 'get, list, watch'; where: 'Every namespace' } | null;
  requests: RequestView[];
  /** Above a list of more than three: "13 steps · 68 fields", with a button that opens or closes every row. */
  count: string | null;
}

/** The words of the button beside `count`: `hide` once every row that can open is open. */
export const STEPS_TOGGLE = { show: 'Show all fields', hide: 'Hide all fields' } as const;

export type ChangeBlock =
  | { state: 'gone'; name: string; lead: 'Kaddie drafted the change '; tail: '. It is no longer stored.' }
  /** A Git proposal, which this page has nothing to draw for. */
  | { state: 'git'; name: string }
  | (Base & {
      state: 'open';
      /** "High risk." and these sentences. */
      risk: string | null;
      dryRun: DryRunLine | null;
      refusals: Refusal[];
      paused: { before: number; reason: string } | null;
      started: boolean;
      /** A started change is stopped, not dismissed. */
      dismissLabel: 'Dismiss' | 'Stop here';
      /**
       * The message the button "Ask Kaddie for a new change" writes, when the change cannot run as written.
       */
      fix: string | null;
      apply: {
        label: 'Apply anyway' | 'Grant this access' | 'Apply this change' | 'Continue';
        primary: boolean;
        /** Execute needs the preview's hash. */
        enabled: boolean;
        /** Asked before a high-risk change is sent with confirmHighRisk. */
        confirm: { lead: 'Apply a high-risk change?'; risk: string } | null;
      };
    })
  | (Base & {
      state: 'closed';
      outcome: 'Executed' | 'PartiallyExecuted' | 'Failed' | 'Dismissed' | 'Expired';
      by: string;
      /** The message "Ask Kaddie to undo" writes, or null. */
      undo: string | null;
      /** The message "Ask Kaddie for a new change" sends, or null. */
      redo: string | null;
    });

export type OpenBlock = Extract<ChangeBlock, { state: 'open' }>;
export type ClosedBlock = Extract<ChangeBlock, { state: 'closed' }>;

export interface ChangeInput {
  name: string;
  drafted?: string;
  view: ProposalView | null;
  preview: Preview | null;
  ran: Extract<AfterExecute, { kind: 'ran' }> | null;
  live: (index: number) => LiveRead;
  kindOf: KindOf;
  siblings: readonly LiveProposal[];
  me: string;
  expirySeconds: number;
  now: number;
}

export { headline, kindLookup, stepsOf, type DryRunLine, type KindOf, type Mark, type RequestView, type ResultLine, type TestLine } from './changeWords';

const STEPS_OPEN = 3;
const STEPS_CUT = 6;

/**
 * The rows of a list of requests on a Feed card, and the words of the button under it. A list longer than
 * seven rows shows six and a button for the rest: the conversation that drafted the change has the whole list.
 */
export function cutSteps(count: number, all: boolean): { shown: number; toggle: string | null } {
  if (count <= STEPS_CUT + 1) return { shown: count, toggle: null };
  return all ? { shown: count, toggle: `Show the first ${STEPS_CUT} steps` } : { shown: STEPS_CUT, toggle: `Show all ${count} steps` };
}

export const REDO_MESSAGE = 'Part of this change was refused. Draft a new change for the rest.';

/** The strip of a change that is closed, by status.execution.phase; Expired is worked out by `expired`. */
const CLOSED = {
  Executed: ['Change applied', 'check', 'ok'],
  Dismissed: ['Change dismissed', 'close', 'calm'],
  PartiallyExecuted: ['Change partly applied', 'bad', 'bad'],
  Failed: ['Change failed', 'bad', 'bad'],
  Expired: ['Change expired', 'clock', 'calm'],
} as const;

const closedOutcome = (phase: string) => (phase === 'Executed' || phase === 'Dismissed' || phase === 'PartiallyExecuted' ? phase : 'Failed');

function actedBy(outcome: ClosedBlock['outcome'], execution: Execution | null, me: string): string {
  if (!execution || outcome === 'Expired') return 'Nobody acted on it in time. Ask Kaddie for a new one.';
  const who = execution.actedBy === me ? 'you' : execution.actedBy;
  if (outcome === 'Executed') return `Applied by ${who}.`;
  if (outcome === 'Dismissed') return `Dismissed by ${who}. Nothing was changed.`;
  const k = execution.results.findIndex((r) => r.outcome !== 'Succeeded');
  const tail = 'A change runs once, so the rest needs a new one.';
  if (outcome === 'PartiallyExecuted' && k > 0) {
    const done = k === 1 ? 'Step 1 was' : `Steps 1 to ${k} were`;
    return `Stopped at step ${k + 1} of ${execution.results.length}. ${done} applied by ${who} and ${k === 1 ? 'stays' : 'stay'} in place. ${tail}`;
  }
  return `${outcome === 'Failed' ? 'Tried' : 'Partly applied'} by ${who}. ${tail}`;
}

export function changeBlock(input: ChangeInput): ChangeBlock {
  const { name, view } = input;
  /* A change deleted and made again under the same name is another change: it has another metadata.uid. What
     Kaddie drafted in this conversation is no longer stored, and nothing here may apply the one that replaced it. */
  const another = !!view && !!input.drafted && view.proposal.metadata.uid !== input.drafted;
  if (!view || another) return { state: 'gone', name, lead: 'Kaddie drafted the change ', tail: '. It is no longer stored.' };
  const p = view.proposal;
  if (p.spec.type === 'Git') return { state: 'git', name };

  const execution = input.ran?.execution ?? executionOf(p);
  const phase = execution?.phase ?? '';
  const outcome: ClosedBlock['outcome'] | null = phase ? closedOutcome(phase) : expired(p, execution, input.expirySeconds, input.now) ? 'Expired' : null;
  const open = outcome === null;
  const done = applied(execution);

  const requests = arr(p.spec.api?.requests).map(changeRequest);
  const preview = open ? input.preview : null;
  const refusals = preview?.canAct ?? [];
  const dryRuns = preview && refusals.length === 0 ? requests.map((_, i) => preview.requests[i]?.dryRun ?? null).map((d) => (d && tested(d) ? d : null)) : [];
  const fails: Failed[] = dryRuns.flatMap((d, index) => (d && !d.ok ? [{ dryRun: d, index, waiting: index > done && !d.forbidden }] : []));

  const single = requests.length === 1;
  const big = requests.length > STEPS_OPEN;
  const views = requests.map((r, index): RequestView => {
    const res = execution?.results[index];
    const d = fails.length ? (dryRuns[index] ?? null) : null;
    const waiting = fails.some((f) => f.index === index && f.waiting);
    const now = open && r.verb !== 'create';
    const fields = requestFields(r, now ? input.live(index) : null);
    const test = d ? testLine(d, waiting, single) : null;
    // A change of one request that succeeded says so in its header ("Applied by …"); the row does not say it again.
    const line = res && !(single && res.outcome === 'Succeeded') ? resultLine(res) : null;
    const hasBody = fields.length > 0 || line !== null || test !== null;
    const stops = res?.outcome === 'Failed' || (!!d && !d.ok && !waiting);
    return {
      index,
      verbWord: VERBS[r.verb],
      object: target(r, input.kindOf),
      exists: r.verb !== 'create' || res?.outcome === 'Succeeded',
      now,
      valueHeader: r.verb === 'create' ? 'Value' : 'Proposed',
      fields,
      result: line,
      test,
      mark: mark(res, d, waiting),
      toggle: single || !hasBody ? null : fields.length ? plural(fields.length, 'field') : 'Details',
      startsOpen: single || !hasBody || !big || stops,
    };
  });

  const readType = view.readType?.resource;
  const title = headlineOf(
    requests.map((r, i) => ({ verb: r.verb, object: views[i]?.object ?? target(r, input.kindOf), paths: views[i]?.fields.map((f) => f.path) ?? [] })),
    readType,
    removedReadType(requests)?.resource,
  );
  const fieldCount = views.reduce((t, v) => t + v.fields.length, 0);
  const base: Omit<Base, 'label' | 'icon' | 'tone' | 'time'> = {
    name,
    headline: title,
    justification: p.spec.justification ?? '',
    access: readType ? { resource: readType, allows: 'get, list, watch', where: 'Every namespace' } : null,
    requests: views,
    count: big && !readType ? `${requests.length} steps · ${plural(fieldCount, 'field')}` : null,
  };
  const time = momentOf(execution?.actedAt || p.metadata.creationTimestamp, input.now);

  if (outcome !== null) {
    const [label, icon, tone] = CLOSED[outcome];
    const stopped = outcome === 'Failed' || outcome === 'PartiallyExecuted';
    return {
      ...base,
      label,
      icon,
      tone,
      time,
      state: 'closed',
      outcome,
      by: actedBy(outcome, execution, input.me),
      undo: outcome === 'Executed' ? `Draft a change that undoes ${name}` : null,
      redo: stopped && !replaced(p, execution?.actedAt ?? '', input.siblings) ? REDO_MESSAGE : null,
    };
  }

  const access = !!readType;
  // The row it stopped before says why, in the server's words.
  const paused = input.ran?.paused ?? null;
  const stoppedAt = paused ? views[paused.before] : undefined;
  if (paused && stoppedAt) {
    views[paused.before] = {
      ...stoppedAt,
      result: { outcome: 'Failed', icon: 'close', text: `Stopped here. ${paused.reason}` },
      mark: { tone: 'Failed', icon: 'close', word: 'Stopped here' },
      toggle: stoppedAt.toggle ?? (single ? null : 'Details'),
      startsOpen: true,
    };
  }
  const started = done > 0;
  const highRisk = preview ? preview.highRisk : view.highRisk;
  const findings = preview ? preview.reasons : view.static;
  const risk = [...new Set(findings.map((f) => f.explanation))].join(' ');
  const blocked = fails.some((f) => !f.waiting);
  const first = fails[0];
  const failedAt = first && !single ? ` at step ${first.index + 1}` : '';
  return {
    ...base,
    label: access ? 'Access request' : 'Change to review',
    icon: access ? 'key' : 'edit',
    tone: 'ask',
    time: momentOf(p.metadata.creationTimestamp, input.now),
    state: 'open',
    risk: risk || null,
    dryRun: !input.preview
      ? { kind: 'checking', lead: '', text: 'Checking…', message: null }
      : refusals.length
        ? null
        : dryRunLine(fails, requests.length, done, access),
    refusals,
    paused,
    started,
    dismissLabel: started ? 'Stop here' : 'Dismiss',
    fix: blocked && first ? `The dry run of ${name} failed${failedAt}: ${first.dryRun.message ?? ''}. Draft a change that works.` : null,
    apply: {
      label: started ? 'Continue' : blocked ? 'Apply anyway' : access ? 'Grant this access' : 'Apply this change',
      primary: !blocked,
      enabled: !!preview && refusals.length === 0,
      confirm: highRisk ? { lead: 'Apply a high-risk change?', risk } : null,
    },
  };
}

/** One line of Details > Changes: the headline, then the first field's values and where the change stands. */
export function changeSummary(block: OpenBlock | ClosedBlock): { name: string; headline: string; detail: string } {
  const field = block.requests[0]?.fields[0];
  const values = field?.now?.kind === 'value' && field.proposed.kind === 'value' ? `${field.now.text} to ${field.proposed.text} · ` : '';
  const words = { Executed: 'Applied', Dismissed: 'Dismissed', Failed: 'Failed', PartiallyExecuted: 'Partly applied', Expired: 'Expired' };
  return { name: block.name, headline: block.headline, detail: `${values}${block.state === 'open' ? 'Waiting for review' : words[block.outcome]}` };
}
