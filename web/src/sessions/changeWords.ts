/* What the parts of a change say: one request's lines, the headline, and what the dry run means for the whole
   change. */
import { arr, obj, splitApiVersion, str } from '../api/decode';
import type { DryRun, ProposalView, ReadType } from '../api/exec';
import { AGENT_READ_ROLE } from '../api/k8s';
import type { ObjectRefData } from '../api/types';
import { plural } from '../ui/words';
import type { RequestResult } from './change';
import { changeRequest, parsedBody, requestFields, type ChangeRequest, type Field } from './fields';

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

/* ---------- Words for the whole change ---------- */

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

/**
 * The one type a change stops Kaddie reading.
 */
export function removedReadType(requests: readonly ChangeRequest[]): ReadType | undefined {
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

export function headlineOf(requests: readonly Named[], readType: string | undefined, removedType?: string): string {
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

/** The name a change goes by everywhere. SREProposal has no title field. */
export function headline(view: ProposalView, kindOf: KindOf): string {
  const requests = arr(view.proposal.spec.api?.requests).map(changeRequest);
  return headlineOf(
    requests.map((r) => ({ verb: r.verb, object: target(r, kindOf), paths: requestFields(r, null).map((f) => f.path) })),
    view.readType?.resource,
    removedReadType(requests)?.resource,
  );
}

/** Step numbers in words: "2 and 3", "2 to 13", "2, 4 to 9 and 12". */
export function stepsOf(steps: readonly number[]): string {
  const runs: [number, number][] = [];
  for (const k of steps) {
    const last = runs[runs.length - 1];
    if (last && last[1] === k - 1) last[1] = k;
    else runs.push([k, k]);
  }
  const parts = runs.flatMap(([a, b]) => (b === a ? [`${a}`] : b === a + 1 ? [`${a}`, `${b}`] : [`${a} to ${b}`]));
  return parts.length < 2 ? (parts[0] ?? '') : `${parts.slice(0, -1).join(', ')} and ${parts[parts.length - 1]}`;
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

/** `done` is how many requests are already applied. */
export function dryRunLine(fails: readonly Failed[], count: number, done: number, access: boolean): DryRunLine | null {
  const stuck = fails.find((f) => !f.waiting);
  if (stuck) {
    const i = stuck.index;
    if (count === 1) {
      if (!access) return null;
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
  return { kind: 'passed', lead: 'Dry run passed.', text: `The cluster would accept ${access ? 'this' : plural(count - done, 'request')} with your permissions.`, message: null };
}

/** A dry run the preview really made: not one it skipped or a request already applied. */
export const tested = (d: DryRun) => d.reason !== 'NotPreviewed' && d.reason !== 'Applied';
