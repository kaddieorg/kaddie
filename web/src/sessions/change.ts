/* The block a change is reviewed and applied in, inside the conversation that drafted it.

   Pure: the live SREProposal, its preview and the objects it names go in, and what the block says comes out.
   Nothing here is a judgement by the page: the first request to fail stops a change, a 403 is the viewer's own
   permissions, and execute pauses before a later step whose dry run had not passed, leaving the change open for the
   person to continue or stop. */
import { arr, obj, str } from '../api/decode';
import type { ApproveRequest, ExecuteResponse, Finding, Preview, ProposalView, Refusal, StaticFinding } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import { objectLabel } from '../components/ObjectRef/resource';
import type { IconName } from '../ui/icons';
import { plural } from '../ui/words';
import {
  VERBS,
  dryRunLine,
  headline,
  liveNotes,
  mark,
  renderProblem,
  resultLine,
  target,
  testLine,
  tested,
  type DryRunLine,
  type Failed,
  type KindOf,
  type RequestView,
} from './changeWords';
import { changeRequest, renderedFields, requestFields, type LiveRead } from './fields';
import type { GitEdit } from './GitEdits';
import { GIT_STAGES, gitStage, isApproved, isRendered, type GitStage } from './gitStage';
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

/** Where a change is that still holds its session: an Api change that waits for someone, or a Git change at a held stage. */
export type OpenStage = 'api' | GitStage;

/** Null once nothing more is to come for the change. */
export function openStage(p: LiveProposal, expirySeconds: number, now: number): OpenStage | null {
  if (p.spec.type !== 'Git') return isOpenChange(p, expirySeconds, now) ? 'api' : null;
  const stage = gitStage(p, expirySeconds, now);
  return GIT_STAGES[stage].held ? stage : null;
}

/** Whether a person still has to decide on it in the session. */
export const isUndecided = (stage: OpenStage): boolean => stage === 'api' || !isApproved(stage);

const accessOf = ({ readType }: ProposalView): Base['access'] => (readType ? { group: readType.group || 'core', resource: readType.resource, allows: 'get, list, watch', where: 'Every namespace' } : null);

/** What an open change says it is. */
const openStrip = (view: ProposalView) =>
  view.readType
    ? ({ strip: 'Access request', icon: 'key', tone: 'ask' } as const)
    : ({ strip: view.repository ? 'Repository request' : 'Change to review', icon: 'edit', tone: 'ask' } as const);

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
  icon: IconName;
  tone: 'ask' | 'ok' | 'calm' | 'bad';
  time: Moment | null;
  justification: string;
  access: { group: string; resource: string; allows: 'get, list, watch'; where: 'Every namespace' } | null;
  requests: RequestView[];
  /** Above a list of more than three: "13 steps · 68 fields", with a button that opens or closes every row. */
  count: string | null;
}

/** Something to confirm, with everything that it holds for. */
export interface Reason {
  text: string;
  about: 'object' | 'file';
  /** One for each request or edit. Empty for a reason about the whole change. */
  names: string[];
}

/** What a person may decide about a Git change that nobody decided on. */
export interface GitReview {
  uid: string;
  /** Why no pull request may be opened. */
  refusals: Refusal[];
  /** Why it may not be dismissed. */
  cannotDismiss: Refusal[];
  /** What to confirm before a pull request is opened, each once, whether or not its request is on screen. */
  reasons: Reason[];
  /** Approves what is shown, and confirms only what `reasons` lists. Null while there is nothing to approve. */
  approval: ApproveRequest | null;
}

/** The words of the button beside `count`: `hide` once every row that can open is open. */
export const STEPS_TOGGLE = { show: 'Show all fields', hide: 'Hide all fields' } as const;

export type ChangeBlock =
  | { state: 'gone'; name: string; lead: 'Kaddie drafted the change '; tail: '. It is no longer stored.' }
  /** A change that goes through a pull request. */
  | (Base & {
      state: 'git';
      stage: GitStage;
      /** Who decided on it, or that nobody did. */
      by: string | null;
      risk: string | null;
      repository: string;
      /** Null for a change that closed before it was rendered. */
      render: { state: 'working' } | { state: 'done' } | { state: 'problem'; lead: string; text: string } | null;
      /** Null at any other stage. */
      review: GitReview | null;
    })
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
        label: 'Apply anyway' | 'Grant this access' | 'Register this repository' | 'Set these deploy paths' | 'Apply this change' | 'Continue';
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

export type GitBlock = Extract<ChangeBlock, { state: 'git' }>;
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
/** The most rows a conversation starts with. A render holds up to 200 requests. */
export const STEPS_MOST = 20;

/**
 * The rows of a list of requests, and the words of the button under it. A list longer than `most` + 1 rows
 * shows `most` and a button for the rest. `most` is six on a Feed card.
 */
export function cutSteps(count: number, all: boolean, most = STEPS_CUT): { shown: number; toggle: string | null } {
  if (count <= most + 1) return { shown: count, toggle: null };
  return all ? { shown: count, toggle: `Show the first ${most} steps` } : { shown: most, toggle: `Show all ${count} steps` };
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

const EXPIRED = 'Nobody acted on it in time. Ask Kaddie for a new one.';
const dismissedBy = (who: string) => `Dismissed by ${who}. Nothing was changed.`;

function actedBy(outcome: ClosedBlock['outcome'], execution: Execution | null, me: string): string {
  if (!execution || outcome === 'Expired') return EXPIRED;
  const who = execution.actedBy === me ? 'you' : execution.actedBy;
  if (outcome === 'Executed') return `Applied by ${who}.`;
  if (outcome === 'Dismissed') return dismissedBy(who);
  const k = execution.results.findIndex((r) => r.outcome !== 'Succeeded');
  const tail = 'A change runs once, so the rest needs a new one.';
  if (outcome === 'PartiallyExecuted' && k > 0) {
    const done = k === 1 ? 'Step 1 was' : `Steps 1 to ${k} were`;
    return `Stopped at step ${k + 1} of ${execution.results.length}. ${done} applied by ${who} and ${k === 1 ? 'stays' : 'stay'} in place. ${tail}`;
  }
  return `${outcome === 'Failed' ? 'Tried' : 'Partly applied'} by ${who}. ${tail}`;
}

const distinct = (sentences: readonly string[]): string[] => [...new Set(sentences)];
const explanations = (findings: readonly Finding[]): string => distinct(findings.map((f) => f.explanation)).join(' ');

function countOf(requests: readonly RequestView[]): string | null {
  const fields = requests.reduce((t, r) => t + r.fields.length, 0);
  return requests.length > STEPS_OPEN ? `${requests.length} steps · ${plural(fields, 'field')}` : null;
}

/* ---------- A change that goes through a pull request ---------- */

export function gitEdits(raw: unknown): GitEdit[] {
  return arr(raw).map((v) => {
    const e = obj(v);
    const path = str(e.path);
    if (e.operation === 'Create') return { operation: 'Create', path, content: str(e.content) };
    if (e.operation === 'Delete') return { operation: 'Delete', path };
    return { operation: 'Edit', path, oldText: str(e.oldText), newText: str(e.newText) };
  });
}

/** The checks that kept a pull request from being opened, one a line, each with the file it is about. */
export function failedChecks({ spec, status }: LiveProposal): string {
  const edits = gitEdits(spec.git?.edits);
  return (status?.pushFailure?.details ?? [])
    .map(({ edit, check = '' }) => (edit === undefined ? check : `${edits[edit]?.path ?? `edit ${edit + 1}`}: ${check}`))
    .join('\n');
}

/** Whether a person may still decide on a Git change at this stage. */
const isWaiting = (stage: GitStage): boolean => stage === 'rendering' || stage === 'review';

/** Whether a change at this stage is drawn beside what the cluster holds now. */
export const comparesLive = (stage: GitStage): boolean => stage === 'review' || stage === 'opening' || stage === 'open';

/** Whether the preview of a change at this stage is read: for the comparison, or for who may dismiss the change. */
export const isPreviewed = (stage: GitStage): boolean => comparesLive(stage) || isWaiting(stage);

/** What each finding and note is about, with those that say the same as one reason. */
function reasonsOf(findings: readonly StaticFinding[], views: readonly RequestView[], edits: readonly GitEdit[]): Reason[] {
  const objects = views.map(({ object }) => `${object.kind} ${objectLabel(object)}`);
  const said = [
    ...findings.map(({ explanation: text, edit, request }) =>
      edit === undefined ? { text, about: 'object' as const, index: request, name: objects[request] } : { text, about: 'file' as const, index: edit, name: edits[edit]?.path },
    ),
    ...views.flatMap(({ index, notes }) => notes.map((text) => ({ text, about: 'object' as const, index, name: objects[index] }))),
  ];
  const reasons = new Map<string, Reason>();
  const listed = new Set<string>();
  for (const { text, about, index, name } of said) {
    const key = `${about}\n${text}`;
    const reason = reasons.get(key) ?? { text, about, names: [] };
    reasons.set(key, reason);
    const place = `${index}\n${key}`;
    if (name !== undefined && !listed.has(place)) reason.names.push(name);
    listed.add(place);
  }
  return [...reasons.values()];
}

function gitReview(p: LiveProposal, stage: GitStage, preview: Preview | null, views: readonly RequestView[], problem: { text: string } | null): GitReview {
  const uid = p.metadata.uid;
  const cannotDismiss = preview?.git?.canDismiss ?? [];
  if (stage === 'rendering') return { uid, refusals: cannotDismiss, cannotDismiss, reasons: [], approval: null };
  const refusals = preview?.canAct ?? [];
  const risks = preview?.reasons ?? [];
  return {
    uid,
    refusals,
    cannotDismiss,
    reasons: [...reasonsOf(risks, views, gitEdits(p.spec.git?.edits)), ...(problem ? [{ text: problem.text, about: 'object' as const, names: [] }] : [])],
    approval:
      preview?.git && refusals.length === 0
        ? {
            uid,
            headTreeSHA: preview.git.render?.headTreeSHA ?? '',
            previewHash: preview.previewHash,
            confirmHighRisk: risks.length > 0,
            confirmUnrenderable: problem !== null,
            confirmLiveDiffers: preview.git.liveDiffers > 0,
          }
        : null,
  };
}

function gitBlock(input: ChangeInput, view: ProposalView): GitBlock {
  const { proposal: p } = view;
  const stage = gitStage(p, input.expirySeconds, input.now);
  const compares = comparesLive(stage);
  // One version of the change is drawn and approved, so the preview of another one is left out until the two agree.
  const preview = isPreviewed(stage) && input.preview?.resourceVersion === p.metadata.resourceVersion ? input.preview : null;
  const render = p.status?.render;

  const requests = arr(render?.requests).map(changeRequest);
  const single = requests.length === 1;
  const views = requests.map((r, index): RequestView => {
    const compared = preview?.git?.requests[index];
    const now = compares && r.verb !== 'create';
    const fields = compared ? renderedFields(r, compared) : requestFields(r, now ? input.live(index) : null);
    const notes = compared ? liveNotes(compared) : [];
    const hasBody = fields.length > 0 || notes.length > 0;
    return {
      index,
      verbWord: VERBS[r.verb],
      object: target(r, input.kindOf),
      exists: r.verb === 'create' ? compared?.live.state === 'AlreadyExists' : compared?.live.state !== 'Missing',
      now,
      valueHeader: r.verb === 'create' ? 'Value' : 'Proposed',
      fields,
      notes,
      result: null,
      test: null,
      mark: null,
      toggle: single || !hasBody ? null : fields.length ? plural(fields.length, 'field') : 'Details',
      startsOpen: single || !hasBody || requests.length <= STEPS_OPEN || notes.length > 0,
    };
  });

  const approval = p.status?.approval;
  const who = approval?.actedBy === input.me ? 'you' : approval?.actedBy;
  const approved = isApproved(stage);
  const by = stage === 'expired' ? EXPIRED : !who ? null : approved ? `Approved by ${who} for a pull request.` : stage === 'dismissed' ? dismissedBy(who) : null;
  const waiting = isWaiting(stage);
  const { strip, icon, tone } = approved ? ({ strip: 'Change approved', icon: 'check', tone: 'ok' } as const) : waiting ? openStrip(view) : GIT_STAGES[stage];
  const rendered = isRendered(render);
  // What a render waits for no longer matters once the change is decided on or expired.
  const problem = render?.phase && (rendered || stage === 'rendering') ? renderProblem(render) : null;
  return {
    state: 'git',
    stage,
    name: input.name,
    headline: headline(view, input.kindOf),
    label: strip,
    icon,
    tone,
    time: momentOf(approval?.actedAt || p.metadata.creationTimestamp, input.now),
    by,
    justification: p.spec.justification ?? '',
    risk: (waiting && explanations(preview ? preview.reasons : view.static)) || null,
    access: accessOf(view),
    repository: p.spec.git?.repository ?? '',
    render: problem ? { state: 'problem', ...problem } : rendered ? { state: 'done' } : stage === 'rendering' ? { state: 'working' } : null,
    requests: views,
    count: countOf(views),
    review: waiting ? gitReview(p, stage, preview, views, problem) : null,
  };
}

export function changeBlock(input: ChangeInput): ChangeBlock {
  const { name, view } = input;
  /* A change deleted and made again under the same name is another change: it has another metadata.uid. What
     Kaddie drafted in this conversation is no longer stored, and nothing here may apply the one that replaced it. */
  const another = !!view && !!input.drafted && view.proposal.metadata.uid !== input.drafted;
  if (!view || another) return { state: 'gone', name, lead: 'Kaddie drafted the change ', tail: '. It is no longer stored.' };
  const p = view.proposal;
  if (p.spec.type === 'Git') return gitBlock(input, view);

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
      notes: [],
      result: line,
      test,
      mark: mark(res, d, waiting),
      toggle: single || !hasBody ? null : fields.length ? plural(fields.length, 'field') : 'Details',
      startsOpen: single || !hasBody || !big || stops,
    };
  });

  const base: Omit<Base, 'label' | 'icon' | 'tone' | 'time'> = {
    name,
    headline: headline(view, input.kindOf),
    justification: p.spec.justification ?? '',
    access: accessOf(view),
    requests: views,
    count: view.readType ? null : countOf(views),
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
      // Nothing in Kaddie removes a registered repository.
      undo: outcome === 'Executed' && view.repository?.action !== 'Add' ? `Draft a change that undoes ${name}` : null,
      redo: stopped && !replaced(p, execution?.actedAt ?? '', input.siblings) ? REDO_MESSAGE : null,
    };
  }

  const access = !!view.readType;
  const { strip, icon, tone } = openStrip(view);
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
  const risk = explanations(preview ? preview.reasons : view.static);
  const blocked = fails.some((f) => !f.waiting);
  const first = fails[0];
  const failedAt = first && !single ? ` at step ${first.index + 1}` : '';
  return {
    ...base,
    label: strip,
    icon,
    tone,
    time: momentOf(p.metadata.creationTimestamp, input.now),
    state: 'open',
    risk: risk || null,
    dryRun: !input.preview
      ? { kind: 'checking', lead: '', text: 'Checking…', message: null }
      : refusals.length
        ? null
        : dryRunLine(fails, requests.length, done, access || !!view.repository),
    refusals,
    paused,
    started,
    dismissLabel: started ? 'Stop here' : 'Dismiss',
    fix: blocked && first ? `The dry run of ${name} failed${failedAt}: ${first.dryRun.message ?? ''}. Draft a change that works.` : null,
    apply: {
      label: started ? 'Continue' : blocked ? 'Apply anyway' : access ? 'Grant this access' : applyWords(view.repository),
      primary: !blocked,
      enabled: !!preview && refusals.length === 0,
      confirm: highRisk ? { lead: 'Apply a high-risk change?', risk } : null,
    },
  };
}

/** A repository request's button says what applying it does. */
const applyWords = (r: ProposalView['repository']) => (!r ? 'Apply this change' : r.action === 'Add' ? 'Register this repository' : 'Set these deploy paths');

/** One line of Details > Changes: the headline, then the first field's values and where the change stands. */
export function changeSummary(block: OpenBlock | ClosedBlock | GitBlock): { name: string; headline: string; detail: string } {
  const field = block.requests[0]?.fields[0];
  const values = field?.now?.kind === 'value' && field.proposed.kind === 'value' ? `${field.now.text} to ${field.proposed.text} · ` : '';
  const words = { Executed: 'Applied', Dismissed: 'Dismissed', Failed: 'Failed', PartiallyExecuted: 'Partly applied', Expired: 'Expired' };
  const word = block.state === 'git' ? GIT_STAGES[block.stage].details : block.state === 'open' ? 'Waiting for review' : words[block.outcome];
  return { name: block.name, headline: block.headline, detail: `${values}${word}` };
}
