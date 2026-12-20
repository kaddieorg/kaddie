import { parse, stringify } from 'yaml';

import type { TriggerCondition, TriggerItem } from '../../api/k8s';
import type { TriggerInstanceSubject } from '../../api/types';

export type TriggerSource = 'watch' | 'schedule' | 'webhook';
export type TriggerMode = 'Shadow' | 'Active';

export const SOURCES: readonly TriggerSource[] = ['watch', 'schedule', 'webhook'];

export const triggerPermission = (verb: string, name?: string) =>
  ({ verb, group: 'kaddie.org', resource: 'sretriggers', ...(name ? { name } : {}) }) as const;

export function sourceOf(t: TriggerItem): TriggerSource | 'unknown' {
  const spec = t.spec;
  if (spec?.watch) return 'watch';
  if (spec?.schedule) return 'schedule';
  if (spec?.webhook) return 'webhook';
  return 'unknown';
}

export function sourceDetail(t: TriggerItem): string {
  const spec = t.spec;
  if (spec?.watch) return `${spec.watch.apiVersion ?? ''} ${spec.watch.resource ?? ''}`.trim();
  if (spec?.schedule) return `${spec.schedule.cron ?? ''} ${spec.schedule.timezone ?? 'UTC'}`.trim();
  if (spec?.webhook) return `/webhooks/${spec.webhook.path ?? ''}`;
  return '';
}

/** An absent mode is Shadow: the CRD defaults it. */
export const modeOf = (t: TriggerItem): TriggerMode => (t.spec?.mode === 'Active' ? 'Active' : 'Shadow');

export type Validity =
  | { state: 'valid' }
  | { state: 'invalid'; reason: string; message: string }
  | { state: 'unknown' };

export function validityOf(t: TriggerItem): Validity {
  const c: TriggerCondition | undefined = t.status?.conditions?.find((x) => x.type === 'Valid');
  if (!c) return { state: 'unknown' };
  if (c.status === 'True') return { state: 'valid' };
  if (c.status === 'False') return { state: 'invalid', reason: c.reason ?? '', message: c.message ?? '' };
  return { state: 'unknown' };
}

export const UNREADABLE = 'Unreadable';

export function validityLabel(v: Validity): string {
  if (v.state === 'valid') return 'Valid';
  if (v.state === 'invalid') return v.reason ? `Invalid (${v.reason})` : 'Invalid';
  return 'Not evaluated yet';
}

export type PromoteVerdict = { ok: true } | { ok: false; reason: string };

/** A trigger can be promoted only while kaddie-sessions says it is valid. */
export function promoteVerdict(t: TriggerItem): PromoteVerdict {
  const v = validityOf(t);
  if (v.state === 'valid') return { ok: true };
  if (v.state === 'invalid') {
    return { ok: false, reason: `The trigger is not valid${v.reason ? ` (${v.reason})` : ''}${v.message ? `: ${v.message}` : ''}.` };
  }
  return { ok: false, reason: 'kaddie-sessions has not reported whether this trigger is valid yet.' };
}

export function suppressionText(s: Record<string, number> | undefined): string {
  const entries = Object.entries(s ?? {}).filter(([, n]) => n > 0);
  return entries.length === 0 ? 'none' : entries.map(([reason, n]) => `${reason} ${n}`).join(', ');
}

/** How many Shadow instances would start a session the moment the trigger is promoted. */
export const firingCount = (t: TriggerItem): number => t.status?.firingInstances ?? 0;

export type SubjectView =
  | { kind: 'object'; apiGroup: string; version: string; resource: string; namespace: string; name: string }
  | { kind: 'name'; name: string }
  | { kind: 'schedule' };

export function subjectView(s: TriggerInstanceSubject): SubjectView {
  if (s === null || s === undefined) return { kind: 'schedule' };
  if (typeof s === 'string') return { kind: 'name', name: s };
  const [first = '', second] = (s.apiVersion ?? '').split('/');
  const [apiGroup, version] = second === undefined ? ['', first] : [first, second];
  return { kind: 'object', apiGroup, version, resource: s.resource, namespace: s.namespace, name: s.name };
}

export function signalText(signal: unknown): string {
  if (signal === undefined || signal === null) return '';
  return typeof signal === 'string' ? signal : (JSON.stringify(signal) ?? '');
}

// YAML and diff

const dropped = ['managedFields', 'generation', 'selfLink'] as const;

/** The trigger as an operator edits it: the live object without bookkeeping and without status, which only the evaluator writes. */
export function triggerToYaml(t: TriggerItem): string {
  const { status: _status, ...rest } = t;
  void _status;
  const metadata: Record<string, unknown> = { ...t.metadata };
  for (const k of dropped) delete metadata[k];
  return stringify({ ...rest, metadata });
}

export type ParsedTrigger = { ok: true; trigger: Record<string, unknown> } | { ok: false; error: string };

export function parseTrigger(text: string): ParsedTrigger {
  let v: unknown;
  try {
    v = parse(text);
  } catch (e) {
    return { ok: false, error: `The YAML is not valid: ${e instanceof Error ? e.message.split('\n')[0] : 'parse error'}` };
  }
  if (typeof v !== 'object' || v === null || Array.isArray(v)) {
    return { ok: false, error: 'The trigger must be a YAML mapping: a whole SRETrigger.' };
  }
  return { ok: true, trigger: v as Record<string, unknown> };
}

export const specModeOf = (o: Record<string, unknown> | undefined): string | undefined => {
  const spec = o?.spec;
  return typeof spec === 'object' && spec !== null ? ((spec as { mode?: unknown }).mode as string | undefined) : undefined;
};

export interface SpecChange {
  path: string;
  before: unknown;
  after: unknown;
  /** The API server changed it from what the operator sent, by defaulting or admission. */
  byServer: boolean;
}

const isMap = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v);

function leaves(v: unknown, path: string, out: Map<string, unknown>): void {
  if (isMap(v) && Object.keys(v).length > 0) {
    for (const [k, x] of Object.entries(v)) leaves(x, path ? `${path}.${k}` : k, out);
  } else {
    out.set(path, v);
  }
}

function leafMap(o: unknown): Map<string, unknown> {
  const m = new Map<string, unknown>();
  if (isMap(o)) {
    const { status: _s, ...rest } = o;
    void _s;
    const meta = isMap(rest.metadata) ? { ...rest.metadata } : {};
    for (const k of [...dropped, 'resourceVersion', 'uid', 'creationTimestamp']) delete meta[k];
    leaves({ ...rest, metadata: meta }, '', m);
  }
  return m;
}

const same = (a: unknown, b: unknown): boolean => JSON.stringify(a) === JSON.stringify(b);

/** What a dry run would change: the live object (or nothing, for a create) against the object the API server returned. */
export function diffTrigger(before: unknown, submitted: unknown, result: unknown): SpecChange[] {
  const b = leafMap(before);
  const a = leafMap(result);
  const s = leafMap(submitted);
  const out: SpecChange[] = [];
  for (const path of new Set([...b.keys(), ...a.keys()])) {
    const had = b.has(path);
    const has = a.has(path);
    if (had && has && same(b.get(path), a.get(path))) continue;
    out.push({
      path,
      before: had ? b.get(path) : undefined,
      after: has ? a.get(path) : undefined,
      byServer: has && !same(s.get(path), a.get(path)),
    });
  }
  return out.sort((x, y) => x.path.localeCompare(y.path));
}

// Examples

export const EXAMPLES: Record<TriggerSource, string> = {
  watch: `apiVersion: kaddie.org/v1alpha1
kind: SRETrigger
metadata:
  name: example-crashloop
spec:
  mode: Shadow
  watch:
    apiVersion: v1
    resource: pods
    when: >-
      has(object.status.containerStatuses) &&
      object.status.containerStatuses.exists(c, has(c.state.waiting) && c.state.waiting.reason == "CrashLoopBackOff")
    for: 5m
    subject: owner(object)
  session:
    goal: Find out why this workload keeps crashing and propose a fix.
  controls:
    cooldown: 1h
`,
  schedule: `apiVersion: kaddie.org/v1alpha1
kind: SRETrigger
metadata:
  name: example-daily-digest
spec:
  mode: Shadow
  schedule:
    cron: "0 8 * * 1-5"
    timezone: UTC
  session:
    goal: Summarize what changed in the cluster since yesterday and what needs attention.
`,
  webhook: `apiVersion: kaddie.org/v1alpha1
kind: SRETrigger
metadata:
  name: example-alert
spec:
  mode: Shadow
  webhook:
    path: example-alert
    auth:
      type: Bearer
      secretName: kaddie-webhook-example
    when: payload.status == "firing"
    subject: payload.name
    expireAfter: 24h
  session:
    goal: Investigate the alert in the payload and propose a fix if one is warranted.
  controls:
    cooldown: 30m
`,
};

export const SOURCE_NOTES: Record<TriggerSource, string> = {
  watch: 'Watches a resource the agent can read. owner(object) keys one instance on the pod’s topmost owner instead of one per pod.',
  schedule: 'Fires on a five-field cron expression, with one instance per mode that never stays firing.',
  webhook: 'Fires on an authenticated POST. It works only when webhooks are enabled in the Helm values, and the Secret must be mounted.',
};
