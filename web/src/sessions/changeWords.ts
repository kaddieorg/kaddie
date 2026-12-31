/* What the parts of a change say: one request's lines, the headline, and what the dry run means for the whole
   change. */
import { arr, obj, splitApiVersion, str } from '../api/decode';
import type { DryRun, ListEntry, LiveOnlyEntry, ProposalView, ReadType, RenderedPreview, RepositoryRequest } from '../api/exec';
import { AGENT_READ_ROLE, type LiveProposal, type RbacRule, type RenderStatus } from '../api/k8s';
import type { ObjectRefData } from '../api/types';
import { plural } from '../ui/words';
import type { RequestResult } from './change';
import { changeRequest, parsedBody, requestFields, type ChangeRequest, type Field } from './fields';

/** The requests of a change. Those of a Git change are the rendered ones: none until it is rendered. */
export const requestsOf = ({ spec, status }: LiveProposal): ChangeRequest[] =>
  arr(spec.type === 'Git' ? status?.render?.requests : spec.api?.requests).map(changeRequest);

/* ---------- One request ---------- */

export type KindOf = (apiVersion: string, resource: string) => string | undefined;

export function kindLookup(types: readonly { group: string; resource: string; kind: string }[]): KindOf {
  const kinds = new Map(types.map((t) => [`${t.group}/${t.resource}`, t.kind]));
  return (apiVersion, resource) => kinds.get(`${splitApiVersion(apiVersion).group}/${resource}`);
}

export function target(r: ChangeRequest, kindOf: KindOf): ObjectRefData {
  const body = obj(parsedBody(r));
  const meta = obj(body.metadata);
  return {
    apiGroup: splitApiVersion(r.apiVersion).group,
    kind: kindOf(r.apiVersion, r.resource) ?? (str(body.kind) || r.resource),
    namespace: r.namespace,
    name: r.name || str(meta.name) || str(meta.generateName),
  };
}

export interface ResultLine {
  outcome: RequestResult['outcome'];
  icon: 'check' | 'close' | 'minus';
  text: string;
}

export interface TestLine {
  tone: 'Succeeded' | 'Wait' | 'Failed';
  icon: 'check' | 'clock' | 'bad';
  /** Drawn bold before the text, or empty. */
  lead: string;
  text: string;
  /** The API server's own words, or null for a request it accepted. */
  message: string | null;
}

export interface Mark {
  tone: 'Succeeded' | 'Failed' | 'Skipped' | 'Wait';
  icon: 'check' | 'close' | 'minus' | 'clock' | 'bad';
  word: string;
}

export interface RequestView {
  /** The request's place in the list, from 0. Requests run in this order. */
  index: number;
  verbWord: 'Create' | 'Change' | 'Delete';
  /** False for an object the request creates and has not created yet: there is nowhere to show it. */
  exists: boolean;
  object: ObjectRefData;
  /** The table has a Now column, and its second column is "Proposed", else "Value". */
  now: boolean;
  valueHeader: 'Proposed' | 'Value';
  fields: Field[];
  /** What a person should know about the request before it is approved, one line each. */
  notes: string[];
  result: ResultLine | null;
  test: TestLine | null;
  /** Drawn on a closed row of a list. */
  mark: Mark | null;
  /**
   * The row's button in a list: "3 fields" or "Details". Null when there is nothing to open.
   */
  toggle: string | null;
  startsOpen: boolean;
}

export const VERBS = { create: 'Create', patch: 'Change', delete: 'Delete' } as const;
export const RESULTS = { Succeeded: ['check', 'Applied'], Failed: ['close', 'Stopped here'], Skipped: ['minus', 'Not run'] } as const;

const FORBIDDEN_WORD = 'You aren’t allowed to do this';
const REFUSED_WORD = 'The cluster would refuse this';

/** What dismissing a started change writes on each step it leaves out (pkg/ui/exec/dismiss.go). */
const STOPPED_BY_PERSON = 'Skipped: an operator stopped the proposal here';

export function resultLine(r: RequestResult): ResultLine {
  const skipped = r.message === STOPPED_BY_PERSON ? 'Not run, because the change was stopped here' : 'Not run, because an earlier step stopped';
  const text = r.outcome === 'Succeeded' ? 'Applied' : r.outcome === 'Skipped' ? skipped : `Refused by the cluster: ${r.message}`;
  return { outcome: r.outcome, icon: RESULTS[r.outcome][0], text };
}

const code = (d: DryRun) => [d.status, d.reason].filter(Boolean).join(' ');

export function testLine(d: DryRun, waiting: boolean, single: boolean): TestLine {
  if (d.ok) return { tone: 'Succeeded', icon: 'check', lead: '', text: 'Dry run passed', message: null };
  const what = single
    ? d.forbidden
      ? 'You aren’t allowed to make this request, so someone who is has to apply it'
      : 'The cluster would refuse this change as it is written'
    : d.forbidden
      ? FORBIDDEN_WORD
      : waiting
        ? 'Can’t be tested yet'
        : REFUSED_WORD;
  return { tone: waiting ? 'Wait' : 'Failed', icon: waiting ? 'clock' : 'bad', lead: single ? 'Dry run failed.' : '', text: `${what} (${code(d)})`, message: d.message ?? '' };
}

/**
 * The icon on a closed row of a list, and the words read for it.
 */
export function mark(res: RequestResult | undefined, d: DryRun | null, waiting: boolean): Mark | null {
  if (res) return { tone: res.outcome, icon: RESULTS[res.outcome][0], word: RESULTS[res.outcome][1] };
  if (!d) return null;
  if (d.ok) return { tone: 'Succeeded', icon: 'check', word: 'Dry run passed' };
  if (waiting) return { tone: 'Wait', icon: 'clock', word: 'Not tested yet' };
  return { tone: 'Failed', icon: 'bad', word: d.forbidden ? FORBIDDEN_WORD : REFUSED_WORD };
}

/* ---------- One request of a render ---------- */

const LIST_WORDS: Record<string, string> = { containers: 'container', initContainers: 'init container', ephemeralContainers: 'ephemeral container' };

const entryWords = (e: ListEntry): string => `${LIST_WORDS[e.list] ?? e.list} ${e.name}`;

/** "env GOMEMLIMIT on container node-exporter". */
const liveOnlyWords = (e: LiveOnlyEntry): string => [entryWords(e), ...e.in.map(entryWords).reverse()].join(' on ');

/** By the reason of a comparison that was not made (pkg/ui/exec NotCompared). */
const NOT_COMPARED: Record<string, string> = {
  Forbidden: 'you can’t read this object',
  Unnamed: 'the cluster chooses this object’s name',
  InvalidRequest: 'the rendered request isn’t valid',
  ReadFailed: 'this object couldn’t be read',
};

/** What comparing a rendered request with the live object found. */
export function liveNotes({ live, valuesWithheld }: RenderedPreview): string[] {
  if (valuesWithheld) return [valuesWithheld];
  switch (live.state) {
    case 'AlreadyExists':
      return ['This object is already in the cluster, but git expects to create it.'];
    case 'Missing':
      return ['This object isn’t in the cluster, though git expects it to be.'];
    case 'NotCompared': {
      const reason = live.reason ?? '';
      return [`Not compared: ${NOT_COMPARED[reason] ?? (reason || 'no reason was given')}.`];
    }
    case 'AsExpected': {
      const notes = [];
      if (live.noEffect) notes.push('This change has no effect: the cluster already holds every value.');
      if (live.liveOnly.length) {
        notes.push(`The cluster has ${andList(live.liveOnly.map(liveOnlyWords))}, and git doesn’t. Syncing this change may remove ${live.liveOnly.length === 1 ? 'it' : 'them'}.`);
      }
      return notes;
    }
  }
}

/* ---------- Words for the whole change ---------- */

const RENDER_FAILED: Record<string, string> = {
  TooLarge: 'The rendered result is too large to show.',
  SandboxLimit: 'Rendering hit a limit of its sandbox.',
};

/** What to do about each reason of a render that waits (pkg/gitadapter/renderstep). */
const RENDER_WAITS: ReadonlyMap<string, string> = new Map([
  ['NoGitCredential', 'Add a token for the git host to the git credentials Secret.'],
  ['GitCredentialRefused', 'Check the token’s scopes and its user’s access.'],
  ['RepositoryNotFound', 'Correct the address in SREConfig, or give the token’s user access to the repository.'],
  ['BranchNotFound', 'Create the branch, or correct the target branch in SREConfig.'],
  ['RepositoryURLNotSupported', 'Set an https address in SREConfig.'],
  ['HostNotSupported', 'Set the host’s kind in gitAdapter.hostKinds: gitea, github or gitlab.'],
  ['UnregisteredRepository', 'Register the repository again, or dismiss this change.'],
]);

/** Why a render does not say everything the change does. `lead` is a reason code, drawn bold, or empty. */
export function renderProblem({ phase, reason = '', message, deployPaths = [] }: RenderStatus): { lead: string; text: string } | null {
  if (phase === 'Rendered') return null;
  if (phase === 'Waiting') return { lead: reason, text: ['Kaddie can’t render this change yet.', message, RENDER_WAITS.get(reason)].filter(Boolean).join(' ') };
  const errors = deployPaths.filter((d) => d.rendered === false).map((d) => `${d.name ?? ''}: ${(d.reason ?? '').replace(/\.$/, '')}`);
  const [lead, text] =
    phase !== 'Unrenderable'
      ? [reason, RENDER_FAILED[reason] ?? 'Rendering this change failed.']
      : reason === 'UnconsumedPath'
        ? [reason, 'Kaddie can’t show what every edited file does.']
        : ['', 'Kaddie couldn’t render this change.'];
  return { lead, text: [text, errors.join('. ')].filter(Boolean).join(' ') };
}

/** The words for a reason the server gives, or `other` and the reason itself. */
export const wordsFor = (known: Record<string, string>, reason: string | undefined, other: string): string => {
  if (!reason) return `${other}.`;
  return (Object.hasOwn(known, reason) ? known[reason] : undefined) ?? `${other}: ${reason}.`;
};

/** By status.pushFailure.reason (pkg/gitpush). */
const NOT_OPENED: Record<string, string> = {
  BaseTooOld: 'The branch moved on.',
  EditsDontApply: 'The edits no longer fit the files.',
  TreeMismatch: 'What would be pushed is not what was reviewed.',
  TooLarge: 'It is too large for one pull request.',
  PushRejected: 'The git host refused the push. Check its branch rules and hooks.',
  ForeignBranch: 'Someone else pushed to the branch for this change.',
  HostNotSupported: 'Kaddie can’t open pull requests on this git host. Check its kind in gitAdapter.hostKinds.',
};

export const notOpenedLine = (reason: string | undefined): string => wordsFor(NOT_OPENED, reason, 'The pull request couldn’t be opened');

/** What "Ask Kaddie for a new change" sends when no pull request was opened. */
export const REDO_PULL_REQUEST = 'The pull request wasn’t opened. Draft a new change.';

const FIELD_NAMES: [RegExp, string][] = [
  [/limits\.memory$/, 'memory limit'],
  [/requests\.memory$/, 'memory request'],
  [/limits\.cpu$/, 'CPU limit'],
  [/requests\.cpu$/, 'CPU request'],
  [/replicas$/, 'number of pods'],
  [/image$/, 'image'],
  [/selector\./, 'selector'],
  [/issuerRef\.name$/, 'issuer'],
  [/spec\.mode$/, 'mode'],
];

interface Named {
  verb: ChangeRequest['verb'];
  object: ObjectRefData;
  paths: string[];
}

/** A patch of the ClusterRole that says what Kaddie can read. */
export const patchesReadRole = (r: ChangeRequest): boolean =>
  r.verb === 'patch' && r.resource === 'clusterroles' && r.name === AGENT_READ_ROLE && splitApiVersion(r.apiVersion).group === 'rbac.authorization.k8s.io';

/** The one type an Api change stops Kaddie reading. */
function removedReadType(requests: readonly ChangeRequest[]): ReadType | undefined {
  const [request] = requests;
  if (requests.length !== 1 || !request || !patchesReadRole(request) || request.patchType !== 'application/json-patch+json') return undefined;
  const ops = arr(parsedBody(request)).map(obj);
  const [test, remove] = ops;
  if (ops.length !== 2 || test?.op !== 'test' || remove?.op !== 'remove' || !/^\/rules\/\d+$/.test(str(remove.path)) || test.path !== remove.path) return undefined;
  const rule = obj(test.value);
  const groups = arr(rule.apiGroups);
  const resources = arr(rule.resources);
  return groups.length === 1 && resources.length === 1 ? { group: str(groups[0]), resource: str(resources[0]) } : undefined;
}

const strings = (v: unknown): string[] => arr(v).map(str);

/** The same for two RBAC rules that allow the same. */
const ruleKey = (rule: unknown): string => {
  const r = obj(rule);
  return JSON.stringify([r.apiGroups, r.resources, r.verbs, r.resourceNames, r.nonResourceURLs].map((list) => strings(list).sort()));
};

/** Whether a change is a Git change whose requests are all that it does to the cluster. */
const isFullyRendered = ({ spec, status }: LiveProposal): boolean => spec.type === 'Git' && status?.render?.phase === 'Rendered';

/**
 * How a Git change differs from `live`, the rules of the read role in the cluster. Its rendered patch holds every rule
 * of the role. Null for a change that does anything else as well, or that may: part of it was not rendered.
 */
function roleChange(p: LiveProposal, live: readonly RbacRule[]) {
  const [request, more] = isFullyRendered(p) ? requestsOf(p) : [];
  if (!request || more || !patchesReadRole(request)) return null;
  const { rules, ...rest } = obj(parsedBody(request));
  if (Object.keys(rest).length > 0) return null;
  const all = arr(rules);
  const had = new Set(live.map(ruleKey));
  const has = new Set(all.map(ruleKey));
  return { added: all.filter((r) => !had.has(ruleKey(r))), dropped: live.filter((r) => !has.has(ruleKey(r))) };
}

/** The one type a Git change lets Kaddie read. `useReadTypes` puts it on a view. */
export function addedReadType(p: LiveProposal, live: readonly RbacRule[]): ReadType | undefined {
  const change = roleChange(p, live);
  if (!change || change.dropped.length > 0) return undefined;
  return change.added.length === 1 ? readRuleType(change.added[0]) : undefined;
}

/** The one type a Git change stops Kaddie reading. `useReadTypes` puts it on a view. */
export function droppedReadType(p: LiveProposal, live: readonly RbacRule[]): ReadType | undefined {
  const change = roleChange(p, live);
  return change?.added.length === 0 && change.dropped.length === 1 ? readRuleType(change.dropped[0]) : undefined;
}

/** The type of a rule that lets Kaddie read one type and nothing else. */
function readRuleType(rule: unknown): ReadType | undefined {
  const [group] = strings(obj(rule).apiGroups);
  const [resource] = strings(obj(rule).resources);
  if (group === undefined || !resource || group === '*' || resource === '*') return undefined;
  const read: RbacRule = { apiGroups: [group], resources: [resource], verbs: ['get', 'list', 'watch'] };
  return ruleKey(rule) === ruleKey(read) ? { group, resource } : undefined;
}

function headlineOf(requests: readonly Named[], readType: string | undefined, removedType?: string): string {
  if (readType) return `Let Kaddie read ${readType}`;
  if (removedType) return `Stop Kaddie reading ${removedType}`;
  const [r, next] = requests;
  if (!r) return '';
  const more = (n: number) => (requests.length > n ? ` and ${plural(requests.length - n, 'more change')}` : '');
  const { kind, name } = r.object;
  if (r.verb === 'delete' && next?.verb === 'create' && next.object.name === name) return `Recreate ${kind} ${name}${more(2)}`;
  if (r.verb !== 'patch') return `${VERBS[r.verb]} ${kind} ${name}${more(1)}`;
  const [only] = r.paths;
  const field = r.paths.length === 1 && only !== undefined ? FIELD_NAMES.find(([re]) => re.test(only)) : undefined;
  return `Change ${field ? `the ${field[1]} of ${name}` : `${kind} ${name}`}${more(1)}`;
}

const repositoryHead = (r: RepositoryRequest): string => `${r.action === 'Add' ? 'Register the repository' : 'Set the deploy paths of'} ${r.name}`;

/** A request about SREConfig/default. */
export const setsConfig = (r: ChangeRequest): boolean => r.resource === 'sreconfigs' && r.name === 'default' && splitApiVersion(r.apiVersion).group === 'kaddie.org';

const RUN_STATE_HEADS: ReadonlyMap<string, string> = new Map([
  ['Enabled', 'Resume Kaddie'],
  ['ExecutionPaused', 'Pause changes'],
  ['Halted', 'Halt Kaddie'],
]);

/** The head of a change that only sets the run state, or only turns automatic sessions on or off. */
function configHead([request, more]: readonly ChangeRequest[]): string | undefined {
  if (request?.verb !== 'patch' || more || !setsConfig(request)) return undefined;
  const [field, another] = requestFields(request, null).filter((f) => !['spec.reason', 'spec.changedBy'].includes(f.path));
  if (!field || another) return undefined;
  const set = field.proposed.kind === 'value' ? field.proposed.text : '';
  if (field.path === 'spec.mode') return RUN_STATE_HEADS.get(set);
  if (field.path !== 'spec.triggersPaused') return undefined;
  return set === 'true' ? 'Pause automatic sessions' : 'Turn automatic sessions on';
}

/** A change as it is named. `useReadTypes` adds the type that a Git change stops Kaddie reading. */
export interface NamedView extends ProposalView {
  removedType?: ReadType;
}

/** The one type a change stops Kaddie reading, however it is made. */
export const removedTypeOf = (view: NamedView): ReadType | undefined => view.removedType ?? removedReadType(requestsOf(view.proposal));

/** The name a change goes by everywhere. SREProposal has no title field. */
export function headline(view: NamedView, kindOf: KindOf): string {
  if (view.repository) return repositoryHead(view.repository);
  const { spec } = view.proposal;
  const requests = requestsOf(view.proposal);
  if (spec.type === 'Git' && requests.length === 0) {
    const edits = arr(spec.git?.edits);
    return edits.length === 1 ? `Edit ${str(obj(edits[0]).path)}` : `Edit ${edits.length} files in ${spec.git?.repository ?? ''}`;
  }
  const settings = (spec.type !== 'Git' || isFullyRendered(view.proposal)) && configHead(requests);
  if (settings) return settings;
  return headlineOf(
    requests.map((r) => ({ verb: r.verb, object: target(r, kindOf), paths: requestFields(r, null).map((f) => f.path) })),
    view.readType?.resource,
    removedTypeOf(view)?.resource,
  );
}

/** "a", "a and b", "a, b and c". */
export const andList = (parts: readonly string[]): string => (parts.length < 2 ? (parts[0] ?? '') : `${parts.slice(0, -1).join(', ')} and ${parts[parts.length - 1]}`);

/** Step numbers in words: "2 and 3", "2 to 13", "2, 4 to 9 and 12". */
export function stepsOf(steps: readonly number[]): string {
  const runs: [number, number][] = [];
  for (const k of steps) {
    const last = runs[runs.length - 1];
    if (last && last[1] === k - 1) last[1] = k;
    else runs.push([k, k]);
  }
  return andList(runs.flatMap(([a, b]) => (b === a ? [`${a}`] : b === a + 1 ? [`${a}`, `${b}`] : [`${a} to ${b}`])));
}

export interface DryRunLine {
  kind: 'checking' | 'passed' | 'waiting' | 'failed';
  /** Drawn bold, or empty. */
  lead: string;
  text: string;
  /** Set only where the request that failed has no row of its own to say it. */
  message: string | null;
}

export interface Failed {
  dryRun: DryRun;
  index: number;
  /** It comes after a request that has yet to run and isn't a 403, so it may only be waiting. */
  waiting: boolean;
}

/** `done` is how many requests are already applied. `whole`: the change is drawn as what it asks for, not as its request. */
export function dryRunLine(fails: readonly Failed[], count: number, done: number, whole: boolean): DryRunLine | null {
  const stuck = fails.find((f) => !f.waiting);
  if (stuck) {
    const i = stuck.index;
    if (count === 1) {
      if (!whole) return null;
      const t = testLine(stuck.dryRun, false, true);
      return { kind: 'failed', lead: t.lead, text: t.text, message: t.message };
    }
    const forbidden = stuck.dryRun.forbidden ? `You aren’t allowed to make the request in step ${i + 1}. ` : '';
    const ran = i === done + 1 ? `step ${done + 1}` : `steps ${done + 1} to ${i}`;
    const then = i === done ? `The cluster would refuse step ${i + 1}, so no step would run.` : `Applying would run ${ran} and stop at step ${i + 1}.`;
    return { kind: 'failed', lead: 'Dry run failed.', text: `${forbidden}${then}`, message: null };
  }
  if (fails.length) {
    const one = fails.length === 1;
    return {
      kind: 'waiting',
      lead: `Step${one ? '' : 's'} ${stepsOf(fails.map((f) => f.index + 1))} can’t be tested yet.`,
      text: `${one ? 'It' : 'They'} may need an earlier step to run first. Applying stops before step ${fails[0]!.index + 1} so it can be tested, and waits for you.`,
      message: null,
    };
  }
  return { kind: 'passed', lead: 'Dry run passed.', text: `The cluster would accept ${whole ? 'this' : plural(count - done, 'request')} with your permissions.`, message: null };
}

/** A dry run the preview really made: not one it skipped or a request already applied. */
export const tested = (d: DryRun) => d.reason !== 'NotPreviewed' && d.reason !== 'Applied';
