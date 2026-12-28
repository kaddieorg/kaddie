/* What each kind shows on its card, as data: the status line, the bars and the facts. Which of them a card of a
   given size draws is `cardParts` in levels.ts. The page never judges health: nothing here ranks, colours or flags
   an object by its status. The only tones are 'chg' (a rollout is running), 'new' (proposed, not in the cluster)
   and 'ok' (anything else). */
import type { ObjectKey } from '../routes';
import { plural } from '../ui/words';
import { childrenOf, metaOf, podRow, replicaSetRow, specOf, usersOf, usesOf, type ClusterModel, type ServedType, type UsageByPod, type Verb } from './model';
import { kindId, type ClusterObject, type PodFacts, type PodRow, type PodTemplate, type Spec } from './types';
import { accessMode, ago, clock, days, inTime, KADDIE_MODE, kindsWord, podStatus, schedule, updates, WORDS } from './words';

export interface CardContext {
  /** Epoch milliseconds, for "9 days ago". */
  now: number;
  usage: UsageByPod;
  /** Pods read in full, because their card was opened. */
  pods: ReadonlyMap<ObjectKey, PodFacts>;
}

export type Tone = 'ok' | 'chg' | 'new';
export interface Status {
  tone: Tone;
  text: string;
}

export type Square = 'ready' | 'changing' | 'off';
export type Bar =
  /** One square for each, up to 20. */
  | { bar: 'squares'; squares: readonly Square[] }
  /** More than 20: one bar, ready filled and the rest hollow. */
  | { bar: 'share'; ready: number; total: number }
  | { bar: 'gauge'; label: 'CPU' | 'Memory' | 'Pods'; percent: number; text: string };

export interface Fact {
  label: string;
  value: string;
}

export interface Card {
  status: Status;
  bars: readonly Bar[];
  facts: readonly Fact[];
  /** A kind the card draws a picture for. It keeps the picture's row even when there is nothing to show in it. */
  pictured?: true;
}

export const MAX_SQUARES = 20;

const fact = (label: string, value: string | number): Fact => ({ label, value: String(value) });

export function squares(states: readonly Square[]): Bar {
  if (states.length <= MAX_SQUARES) return { bar: 'squares', squares: states };
  return { bar: 'share', ready: states.filter((s) => s === 'ready').length, total: states.length };
}

const counted = (ready: number, total: number): Square[] => Array.from({ length: total }, (_, i) => (i < ready ? 'ready' : 'off'));

const gauge = (label: 'CPU' | 'Memory' | 'Pods', used: number, of: number, text?: string): Bar => {
  const percent = of > 0 ? Math.round((used / of) * 100) : 0;
  return { bar: 'gauge', label, percent, text: text ?? `${percent}%` };
};

/* ---------- Reading the model ---------- */

/** Up to `n` names, the short kind put in front where two share a name. */
export function names(list: readonly ClusterObject[], n = 3): string {
  if (!list.length) return WORDS.nothing;
  const shown = list.slice(0, n).map((x) => (list.some((y) => y !== x && y.name === x.name) ? `${x.short} ${x.name}` : x.name));
  return shown.join(', ') + (list.length > n ? ` and ${list.length - n} more` : '');
}

const objectsAt = (m: ClusterModel, keys: readonly { key: ObjectKey }[]) => keys.flatMap((u) => m.objects.get(u.key) ?? []);
const users = (m: ClusterModel, o: ClusterObject, ...verbs: Verb[]) => objectsAt(m, usersOf(m, o.key).filter((u) => verbs.includes(u.verb)));
const used = (m: ClusterModel, o: ClusterObject, ...verbs: Verb[]) => objectsAt(m, usesOf(m, o.key).filter((u) => verbs.includes(u.verb)));
const owned = (m: ClusterModel, o: ClusterObject) => childrenOf(m, o.key).flatMap((k) => m.objects.get(k) ?? []);

/** The pods an object owns, through its ReplicaSets and Jobs. */
export function podsUnder(m: ClusterModel, o: ClusterObject): ClusterObject[] {
  const out: ClusterObject[] = [];
  const walk = (x: ClusterObject) => {
    for (const child of owned(m, x)) {
      if (child.kind === 'Pod' && child.group === '') out.push(child);
      else walk(child);
    }
  };
  walk(o);
  return out;
}

export const podReady = (row: PodRow): boolean => row.status === 'Running' && row.ready === row.containers;

/* Unready pods alone are not a rollout. */
export function rolling(o: ClusterObject): boolean {
  const s = specOf(o, 'Deployment', 'StatefulSet', 'DaemonSet');
  if (!s) return false;
  return s.observedGeneration < (metaOf(o)?.generation ?? 0) || s.updated < s.replicas || s.current > s.replicas || s.revisionPending;
}

/** The workload at the top of a pod's owners. */
export function topOwner(m: ClusterModel, o: ClusterObject): ClusterObject {
  let top = o;
  for (let i = 0; i < 4 && top.owner; i++) top = m.objects.get(top.owner) ?? top;
  return top;
}

function templateOf(m: ClusterModel, pod: ClusterObject): PodTemplate | null {
  let x = pod.owner ? m.objects.get(pod.owner) : undefined;
  for (let i = 0; i < 3 && x; i++) {
    if (x.detail.level === 'full' && 'template' in x.detail.spec) return x.detail.spec.template;
    x = x.owner ? m.objects.get(x.owner) : undefined;
  }
  return null;
}

/* A pod is not read in full until its card is opened, so until then its requests and limits are its workload's pod
   template's. Admission can change them on the pod itself. */
const resourcesOf = (m: ClusterModel, pod: ClusterObject, ctx: CardContext): PodTemplate | null =>
  ctx.pods.get(pod.key)?.template ?? templateOf(m, pod);

/**
 * Which side of a rollout a pod is on.
 */
function podIsNew(m: ClusterModel, pod: ClusterObject, top: ClusterObject): boolean | null {
  if (top.kind === 'Deployment') {
    const set = pod.owner ? m.objects.get(pod.owner) : undefined;
    const revision = set ? metaOf(set)?.revision : '';
    return revision ? revision === metaOf(top)?.revision : null;
  }
  const stateful = specOf(top, 'StatefulSet');
  const hash = pod.labels['controller-revision-hash'];
  return stateful?.updateRevision && hash ? hash === stateful.updateRevision : null;
}

function podStatusLine(m: ClusterModel, o: ClusterObject, row: PodRow): Status {
  const top = topOwner(m, o);
  const ready = podReady(row);
  if (top !== o && rolling(top)) {
    if (row.status === 'Terminating') return { tone: 'chg', text: WORDS.beingReplaced };
    const isNew = podIsNew(m, o, top);
    if (isNew === false) return { tone: 'chg', text: WORDS.waitingToBeReplaced };
    if (isNew && ready) return { tone: 'ok', text: WORDS.readyNew };
  }
  if (ready) return { tone: 'ok', text: WORDS.ready };
  if (row.status === 'Pending') {
    const volume = [...used(m, o, 'mounts'), ...used(m, top, 'mounts')].some((c) => specOf(c, 'PersistentVolumeClaim')?.phase === 'Pending');
    if (volume) return { tone: 'ok', text: WORDS.waitingForVolume };
  }
  return { tone: 'ok', text: row.status === 'Running' ? WORDS.notReady : podStatus(row.status) };
}

/** The word for a kind in a sentence: "pods", "horizontal pod autoscalers" are written as the kind. */
const kindNameOf = (m: ClusterModel, resource: string): string => {
  for (const k of m.kinds.values()) if (k.resource === resource) return kindsWord(k.kind);
  return resource;
};

const selectorText = (labels: Readonly<Record<string, string>>): string =>
  Object.entries(labels).map(([k, v]) => `${k}=${v}`).join(', ') || WORDS.none;

function daemonRevision(m: ClusterModel, o: ClusterObject): string | undefined {
  if (rolling(o)) return undefined;
  const [hash, ...others] = new Set(podsUnder(m, o).map((p) => p.labels['controller-revision-hash']));
  return others.length ? undefined : hash;
}

/* ---------- The status line ---------- */

export function statusOf(m: ClusterModel, o: ClusterObject, ctx: Pick<CardContext, 'now'>): Status {
  const line = (text: string): Status => ({ tone: 'ok', text });
  if (o.detail.level === 'missing') return line(WORDS.notInCluster);
  if (o.detail.level === 'proposed') return { tone: 'new', text: WORDS.proposed };
  if (o.detail.level === 'named') return line(WORDS.knownByName);

  const row = podRow(o);
  if (row) return podStatusLine(m, o, row);
  const set = replicaSetRow(o);
  if (set) {
    const top = o.owner ? m.objects.get(o.owner) : undefined;
    return top && rolling(top) ? { tone: 'chg', text: WORDS.replacingPods } : line(`${set.ready} of ${plural(set.desired, 'pod')} ready`);
  }

  const id = o.kindId;
  if (id === kindId('', 'ServiceAccount')) {
    const run = users(m, o, 'runs as').length;
    return line(run ? `${plural(run, 'workload')} run as it` : WORDS.nothingRunsAs);
  }
  if (id === kindId('apiextensions.k8s.io', 'CustomResourceDefinition')) {
    const kind = crdKind(m, o);
    return line(kind ? `Adds the kind ${kind.kind}` : '');
  }
  if (o.detail.level !== 'full') return line('');
  const s: Spec = o.detail.spec;
  switch (s.of) {
    case 'Deployment':
    case 'StatefulSet':
    case 'DaemonSet':
      return rolling(o) ? { tone: 'chg', text: WORDS.changing } : line(`${s.ready} of ${plural(s.replicas, 'pod')} ready`);
    case 'CronJob':
      if (s.lastSchedule === null) return line(WORDS.neverRun);
      return line(s.active ? `Last run started at ${clock(s.lastSchedule, ctx.now)}, still going` : `Last run finished at ${clock(s.lastSchedule, ctx.now)}`);
    case 'Job': {
      if (s.completed !== null) return line(`Finished at ${clock(s.completed, ctx.now)}`);
      if (s.failed) return line('Failed');
      const restarts = podsUnder(m, o).reduce((n, p) => n + (podRow(p)?.restarts ?? 0), 0);
      return line(restarts ? `Running, restarted ${plural(restarts, 'time')}` : 'Running');
    }
    case 'Node': {
      const state = s.ready ? WORDS.ready : WORDS.notReady;
      return line(m.reads.get(kindId('', 'Pod'))?.state.state === 'ready' ? `${state}, ${plural(users(m, o, 'runs on').length, 'pod')}` : state);
    }
    case 'Service': {
      if (s.externalName) return line(`Points to ${s.externalName}`);
      const { ready, total } = serviceSquares(m, o);
      return line(ready ? `${ready} of ${plural(total, 'pod')} ready behind it` : WORDS.noReadyPods);
    }
    case 'PersistentVolumeClaim':
      return line(s.phase === 'Bound' && s.size ? `Bound, ${s.size}` : s.phase);
    case 'PersistentVolume':
      return line(s.claim ? `Bound to ${s.claim.namespace}/${s.claim.name}` : s.phase);
    case 'Certificate': {
      if (s.notAfter === null) return line(s.ready ? WORDS.ready : WORDS.notReady);
      const left = plural(days(ctx.now, s.notAfter), s.ready ? 'more day' : 'day');
      return line(s.ready ? `Ready, valid for ${left}` : `Not ready, expires in ${left}`);
    }
    case 'SRETrigger':
      if (s.invalid) return line(WORDS.triggerInvalid);
      if (s.mode === 'Shadow') return line(WORDS.shadow);
      return line(`${s.mode || 'Active'}, ${s.lastFired === null ? 'never fired' : `last fired ${ago(s.lastFired, ctx.now).toLowerCase()}`}`);
    case 'Ingress':
      return line(s.hosts.join(', '));
    case 'NetworkPolicy': {
      const n = used(m, o, 'applies to').length;
      const blocks = s.incoming && !s.ingressRules;
      return line(`${blocks ? 'Blocks' : 'Limits'} traffic ${s.incoming ? 'into' : 'out of'} ${plural(n, 'pod')}${blocks ? ' unless another policy allows it' : ''}`);
    }
    case 'IngressClass':
      return line(`Handled by ${s.controller.split('/').pop() ?? ''}`);
    case 'ConfigMap':
      return line(`${plural(s.keys, 'key')}, read by ${names(users(m, o, 'reads'), 2)}`);
    case 'StorageClass':
      return line(`${plural(users(m, o, 'made by').length, 'volume')} made from it`);
    case 'Role':
    case 'ClusterRole': {
      if (s.of === 'ClusterRole') return line(!s.canWrite ? WORDS.readOnlyEverywhere : s.builtin ? WORDS.builtIn : WORDS.changesEverywhere);
      if (!s.canWrite) return line(WORDS.readOnlyHere);
      const what = s.writable.map((r) => kindNameOf(m, r.split('/')[0]!));
      const unique = [...new Set(what)];
      const list = unique.length > 2 ? `${unique.slice(0, 2).join(', ')} and ${unique.length - 2} more` : unique.join(' and ');
      return line(`Can change ${list} here`);
    }
    case 'RoleBinding':
    case 'ClusterRoleBinding': {
      const [only] = s.subjects;
      const to = s.subjects.length !== 1 ? plural(s.subjects.length, 'subject')
        : only!.kind === 'ServiceAccount' ? 'a service account' : `the ${only!.kind.toLowerCase()} ${only!.name}`;
      return line(`Gives ${s.role.name} to ${to}`);
    }
    case 'HorizontalPodAutoscaler':
      return line(`${plural(s.current, 'pod')}, between ${s.min} and ${s.max}`);
    case 'PodDisruptionBudget':
      return line(`Lets ${plural(s.allowed, 'pod')} stop at a time`);
    case 'ResourceQuota': {
      const memory = s.amounts.find((a) => a.name.endsWith('memory'));
      return line(memory && memory.hard > 0 ? `Memory at ${Math.round((memory.used / memory.hard) * 100)}% of what this namespace may reserve` : `${plural(s.amounts.length, 'limit')} set`);
    }
    case 'PriorityClass':
      return line(o.name.startsWith('system-') ? WORDS.builtIn : `Value ${s.value}`);
    case 'ClusterIssuer':
      return line(s.ready ? WORDS.ready : WORDS.notReady);
    case 'SREConfig':
      return line(KADDIE_MODE[s.mode] ?? s.mode);
    case 'custom': {
      const c = s.condition;
      if (!c) return line('');
      if (c.status) return line(c.type);
      return line(`Not ${c.type.toLowerCase()}${c.reason ? `: ${c.reason}` : ''}`);
    }
    case 'EndpointSlice':
      return line('');
  }
}

function serviceSquares(m: ClusterModel, o: ClusterObject): { ready: number; total: number } {
  const slices = m.endpoints.get(o.key);
  if (slices) return slices;
  if (m.reads.get(kindId('discovery.k8s.io', 'EndpointSlice'))?.state.state === 'ready') return { ready: 0, total: 0 };
  const pods = used(m, o, 'selects');
  return { ready: pods.filter((p) => podRow(p) && podReady(podRow(p)!)).length, total: pods.length };
}

/** The kind a CustomResourceDefinition adds. */
function crdKind(m: ClusterModel, o: ClusterObject): ServedType | null {
  return m.served.get(o.name) ?? null;
}

/* ---------- Bars ---------- */

const podSquare = (m: ClusterModel, pod: ClusterObject, ctx: Pick<CardContext, 'now'>): Square => {
  const s = statusOf(m, pod, ctx);
  if (s.tone === 'chg') return 'changing';
  const row = podRow(pod);
  return row && podReady(row) ? 'ready' : 'off';
};

/** One square per owned pod; counts of the workload's own status when its pods were not read. */
function ownPods(m: ClusterModel, o: ClusterObject, ready: number, total: number, ctx: CardContext): Bar {
  const pods = podsUnder(m, o);
  return squares(pods.length ? pods.map((p) => podSquare(m, p, ctx)) : counted(ready, total));
}

function reserved(m: ClusterModel, node: ClusterObject, ctx: CardContext): { cpu: number; memory: number } | null {
  if (m.reads.get(kindId('', 'Pod'))?.state.state !== 'ready') return null;
  let cpu = 0;
  let memory = 0;
  for (const pod of users(m, node, 'runs on')) {
    const status = podRow(pod)?.status;
    if (status === 'Completed' || status === 'Error') continue;
    const t = resourcesOf(m, pod, ctx);
    if (!t) return null;
    cpu += t.requests.cpu ?? 0;
    memory += t.requests.memory ?? 0;
  }
  return { cpu, memory };
}

function barsOf(m: ClusterModel, o: ClusterObject, ctx: CardContext): Bar[] {
  const row = podRow(o);
  if (row) {
    const usage = ctx.usage.get(o.key);
    const limits = resourcesOf(m, o, ctx)?.limits;
    const out: Bar[] = [];
    if (usage?.memory != null && limits?.memory) out.push(gauge('Memory', usage.memory, limits.memory));
    if (usage?.cpu != null && limits?.cpu) out.push(gauge('CPU', usage.cpu, limits.cpu));
    return out;
  }
  const set = replicaSetRow(o);
  if (set) return [ownPods(m, o, set.ready, set.desired, ctx)];
  if (o.detail.level !== 'full') return [];
  const s = o.detail.spec;
  switch (s.of) {
    case 'Deployment':
    case 'StatefulSet':
    case 'DaemonSet':
      return [ownPods(m, o, s.ready, s.replicas, ctx)];
    case 'CronJob': {
      const jobs = owned(m, o)
        .sort((a, b) => (metaOf(a)?.created ?? 0) - (metaOf(b)?.created ?? 0))
        .slice(-3);
      return jobs.length ? [squares(jobs.map((j) => ((specOf(j, 'Job')?.completed ?? null) === null ? 'off' : 'ready')))] : [];
    }
    case 'Node': {
      const sum = reserved(m, o, ctx);
      const out: Bar[] = [];
      if (sum && s.allocatable.cpu) out.push(gauge('CPU', sum.cpu, s.allocatable.cpu));
      if (sum && s.allocatable.memory) out.push(gauge('Memory', sum.memory, s.allocatable.memory));
      return out;
    }
    case 'Service': {
      const { ready, total } = serviceSquares(m, o);
      return total ? [squares(counted(ready, total))] : [];
    }
    case 'HorizontalPodAutoscaler':
      if (s.cpuNow === null || s.cpuGoal === null) return [];
      return [{ bar: 'gauge', label: 'CPU', percent: s.cpuNow, text: `${s.cpuNow}% of ${s.cpuGoal}%` }];
    case 'ResourceQuota':
      return (['memory', 'cpu', 'pods'] as const).flatMap((what): Bar[] => {
        const a = s.amounts.find((x) => x.name === what || x.name === `requests.${what}`) ?? s.amounts.find((x) => x.name.endsWith(what));
        if (!a) return [];
        const label = what === 'memory' ? 'Memory' : what === 'cpu' ? 'CPU' : 'Pods';
        return [gauge(label, a.used, a.hard, what === 'pods' ? `${a.used} of ${a.hard}` : undefined)];
      });
    default:
      return [];
  }
}

/* ---------- Facts ---------- */

const amount = (request: string, limit: string): string =>
  request && limit ? `${request} requested, ${limit} limit` : request ? `${request} requested` : limit ? `${limit} limit` : 'Not set';

const createdFact = (o: ClusterObject, ctx: CardContext): Fact[] => {
  const at = metaOf(o)?.created;
  return at ? [fact('Created', ago(at, ctx.now))] : [];
};

const gib = (memory: string): string => {
  const m = /^(\d+)Ki$/.exec(memory);
  return m ? `${Math.round(Number(m[1]) / 2 ** 20)}Gi` : memory;
};

const RELEASED: Record<string, string> = { Delete: 'Deleted', Retain: 'Kept', Recycle: 'Emptied and reused' };

/**
 * The labelled values of a card.
 */
function factsOf(m: ClusterModel, o: ClusterObject, ctx: CardContext): Fact[] {
  if (o.detail.level === 'missing') return [fact('Asked for by', names(objectsAt(m, usersOf(m, o.key))))];
  if (o.detail.level === 'named') {
    return [fact('Referred to by', names(secretUsers(m, o))), fact('Type and keys', WORDS.notRead), fact('Values', WORDS.neverRead)];
  }
  if (o.detail.level === 'proposed') return [];
  const row = podRow(o);
  if (row) {
    const full = ctx.pods.get(o.key);
    const started = full?.started ?? metaOf(o)?.created ?? null;
    const stop = full?.lastStop;
    return [
      fact('Node', row.node || WORDS.noneYet),
      fact('Restarts', row.restarts),
      ...(row.restarts > 1 && stop ? [fact('Last stop', `${stop.reason}, exit code ${stop.exitCode}`)] : []),
      fact('Containers', row.status === 'Pending' ? `${row.ready} of ${row.containers} started` : `${row.ready} of ${row.containers} ready`),
      fact('Pod IP', row.ip || WORDS.noneYet),
      ...(started === null ? [] : [fact('Started', ago(started, ctx.now))]),
    ];
  }
  const set = replicaSetRow(o);
  if (set) {
    const by = o.owner ? m.objects.get(o.owner) : undefined;
    return [
      ...(by ? [fact('Made by', by.name)] : []),
      ...(set.images.length ? [fact('Image', set.images.map(shortImage).join(', '))] : []),
      ...(metaOf(o)?.revision ? [fact('Revision', metaOf(o)!.revision)] : []),
    ];
  }
  if (o.kindId === kindId('', 'ServiceAccount')) {
    return [
      fact('Used by', names(users(m, o, 'runs as'))),
      fact('Roles', names(users(m, o, 'given to'))),
      ...createdFact(o, ctx),
    ];
  }
  if (o.kindId === kindId('apiextensions.k8s.io', 'CustomResourceDefinition')) {
    const kind = crdKind(m, o);
    return kind
      ? [fact('Kind', kind.kind), fact('Group', kind.group), fact('Lives in', kind.namespaced ? WORDS.aNamespace : WORDS.wholeCluster), fact('Accepted', WORDS.yes)]
      : [];
  }
  if (o.detail.level !== 'full') return [];
  const s = o.detail.spec;
  switch (s.of) {
    case 'Deployment':
    case 'StatefulSet':
    case 'DaemonSet': {
      const revision = s.of === 'Deployment' ? metaOf(o)?.revision : s.of === 'StatefulSet' ? s.updateRevision.split('-').pop() : daemonRevision(m, o);
      return [
        ...(s.template.images.length ? [fact('Image', s.template.images.map(shortImage).join(', '))] : []),
        fact('Memory', amount(s.template.memoryText.request, s.template.memoryText.limit)),
        fact('Updates', updates(s.of, s.strategy, s.maxUnavailable)),
        ...(revision ? [fact('Revision', revision)] : []),
        ...createdFact(o, ctx),
      ];
    }
    case 'CronJob':
      return [
        fact('Schedule', schedule(s.schedule)),
        ...(s.lastSchedule === null ? [] : [fact('Last run', clock(s.lastSchedule, ctx.now))]),
        ...(s.lastSuccess === null ? [] : [fact('Last success', clock(s.lastSuccess, ctx.now))]),
        fact('Paused', s.suspend ? WORDS.yes : WORDS.no),
        ...(s.template.images.length ? [fact('Image', s.template.images.map(shortImage).join(', '))] : []),
      ];
    case 'Job':
      return [
        ...(s.started === null ? [] : [fact('Started', clock(s.started, ctx.now))]),
        fact('Done', `${s.succeeded} of ${s.completions}`),
        fact('Retries allowed', s.backoffLimit),
      ];
    case 'Node': {
      const type = o.labels['node.kubernetes.io/instance-type'];
      const zone = o.labels['topology.kubernetes.io/zone'];
      const machine = [type, s.cpuText && `${s.cpuText} CPU`, gib(s.memoryText)].filter(Boolean).join(', ');
      const running = m.reads.get(kindId('', 'Pod'))?.state.state === 'ready' ? users(m, o, 'runs on').length : null;
      return [
        ...(running === null ? [] : [fact('Pods', s.allocatable.pods ? `${running} of ${s.allocatable.pods}` : running)]),
        ...(zone ? [fact('Zone', zone)] : []),
        ...(machine ? [fact('Machine', machine)] : []),
        fact('Kubelet', s.kubelet),
        fact('Takes new pods', s.unschedulable ? WORDS.no : WORDS.yes),
      ];
    }
    case 'Service': {
      const [port] = s.ports;
      const more = s.ports.length > 1 ? ` and ${s.ports.length - 1} more` : '';
      return [
        fact('Type', s.type),
        ...(port ? [fact('Port', `${port.port} to ${port.targetPort}, ${port.protocol}${more}`)] : []),
        fact('Selector', selectorText(s.selector)),
        fact('Cluster IP', s.clusterIP || WORDS.none),
      ];
    }
    case 'Ingress': {
      return [
        fact('Host', s.hosts.join(', ') || 'Any'),
        fact('Sends to', s.services.join(', ') || WORDS.nothing),
        ...(s.className ? [fact('Class', s.className)] : []),
        fact('Address', s.addresses.join(', ') || WORDS.noneYet),
      ];
    }
    case 'NetworkPolicy': {
      const all = !Object.keys(s.selector.matchLabels).length && !s.selector.matchExpressions.length;
      const direction = s.incoming && s.outgoing ? 'Incoming and outgoing' : s.outgoing ? 'Outgoing' : 'Incoming';
      const rules = (s.incoming ? s.ingressRules : 0) + (s.outgoing ? s.egressRules : 0);
      return [
        fact('Applies to', all ? WORDS.everyPod : selectorText(s.selector.matchLabels)),
        fact('Direction', direction),
        fact('Allowed sources', rules ? plural(rules, 'rule') : WORDS.none),
      ];
    }
    case 'IngressClass':
      return [
        fact('Controller', s.controller),
        fact('Default class', metaOf(o)?.isDefault ? WORDS.yes : WORDS.no),
        fact('Used by', kindsWord('Ingress', users(m, o, 'handled by').length)),
      ];
    case 'ConfigMap': {
      const edited = metaOf(o)?.edited ?? metaOf(o)?.created;
      return [
        fact('Keys', s.keys),
        fact('Size', s.bytes < 1024 ? `${s.bytes} B` : `${(s.bytes / 1024).toFixed(1)} KiB`),
        fact('Read by', names(users(m, o, 'reads'))),
        ...(edited ? [fact('Last edited', ago(edited, ctx.now))] : []),
      ];
    }
    case 'PersistentVolumeClaim':
      return [
        fact('Size', s.size),
        fact('Storage class', s.storageClass || WORDS.none),
        fact('Access', s.accessModes.map(accessMode).join('; ')),
        fact('Mounted by', names(users(m, o, 'mounts'))),
      ];
    case 'PersistentVolume':
      return [
        fact('Size', s.size),
        fact('Claim', s.claim ? `${s.claim.namespace}/${s.claim.name}` : WORDS.none),
        fact('When released', RELEASED[s.reclaimPolicy] ?? s.reclaimPolicy),
        ...(s.driver ? [fact('Driver', s.driver)] : []),
      ];
    case 'StorageClass':
      return [
        fact('Made by', s.provisioner),
        ...(s.diskType ? [fact('Disk type', s.diskType)] : []),
        fact('Default', metaOf(o)?.isDefault ? WORDS.yes : WORDS.no),
        fact('Can grow', s.canGrow ? WORDS.yes : WORDS.no),
        fact('When released', RELEASED[s.reclaimPolicy] ?? s.reclaimPolicy),
      ];
    case 'Role':
    case 'ClusterRole':
      return [fact('Rules', s.rules), fact('Can change things', s.canWrite ? WORDS.yes : WORDS.no), fact('Given by', names(users(m, o, 'grants')))];
    case 'RoleBinding':
    case 'ClusterRoleBinding': {
      const to = s.subjects.map((x) => (x.kind === 'ServiceAccount' ? `${x.namespace}/${x.name}` : `${x.kind} ${x.name}`));
      return [fact('Role', s.role.name), fact('Given to', to.join(', ') || WORDS.nothing)];
    }
    case 'HorizontalPodAutoscaler':
      return [
        fact('Scales', s.target.name),
        fact('Now', plural(s.current, 'pod')),
        fact('Range', `${s.min} to ${s.max}`),
        ...(s.cpuGoal === null ? [] : [fact('Goal', `CPU at ${s.cpuGoal}%`)]),
      ];
    case 'PodDisruptionBudget': {
      const tops = [...new Set(used(m, o, 'protects').map((p) => topOwner(m, p)))];
      return [
        fact('Protects', names(tops)),
        fact('Must stay up', s.desired),
        fact('Healthy now', `${s.healthy} of ${s.expected}`),
      ];
    }
    case 'ResourceQuota':
      return (['memory', 'cpu', 'pods'] as const).flatMap((what) => {
        const a = s.amounts.find((x) => x.name === what || x.name === `requests.${what}`) ?? s.amounts.find((x) => x.name.endsWith(what));
        return a ? [fact(what === 'memory' ? 'Memory' : what === 'cpu' ? 'CPU' : 'Pods', `${a.hardText} allowed`)] : [];
      });
    case 'PriorityClass':
      return [fact('Value', s.value), fact('Default', s.globalDefault ? WORDS.yes : WORDS.no)];
    case 'Certificate': {
      const renews = !s.ready && s.lastFailure !== null ? `Failed ${ago(s.lastFailure, ctx.now).toLowerCase()}` : s.renewal !== null ? inTime(s.renewal, ctx.now) : '';
      return [
        ...(s.host ? [fact('Name', s.host)] : []),
        fact('Signed by', s.issuer.name),
        fact('Kept in', `Secret ${s.secretName}`),
        ...(renews ? [fact('Renews', renews)] : []),
      ];
    }
    case 'ClusterIssuer': {
      const signs = s.acmeServer.includes('letsencrypt.org') ? 'Let’s Encrypt (ACME)' : s.acmeServer ? 'ACME' : s.ca ? 'Its own CA' : '';
      return [...(signs ? [fact('Signs with', signs)] : []), fact('Used by', plural(users(m, o, 'signed by').length, 'certificate'))];
    }
    case 'SRETrigger':
      return [
        s.cron ? fact('Schedule', s.zone ? `${s.cron} (${s.zone})` : s.cron) : fact('Watches', s.watches),
        fact('Mode', s.mode || 'Active'),
        fact('Last fired', s.lastFired === null ? 'Never' : ago(s.lastFired, ctx.now)),
        ...(s.cooldown ? [fact('Quiet time', s.cooldown)] : []),
      ];
    case 'SREConfig':
      return [fact('Mode', s.mode), fact('Triggers paused', s.triggersPaused ? WORDS.yes : WORDS.no), ...(s.changedBy ? [fact('Changed by', s.changedBy)] : [])];
    /* A custom resource the page has never seen: its name and age, under its status line. */
    case 'custom':
      return createdFact(o, ctx);
    case 'EndpointSlice':
      return [];
  }
}

/** What names a Secret: what reads it and an Ingress that ends TLS with it; else the Certificate that writes it. */
function secretUsers(m: ClusterModel, o: ClusterObject): ClusterObject[] {
  const readers = users(m, o, 'reads', 'TLS from');
  return readers.length ? readers : used(m, o, 'issued by');
}

/** The last part of an image reference: "ghcr.io/acme/web:1.2" is "web:1.2". */
export const shortImage = (image: string): string => {
  const [ref = image] = image.split('@');
  return ref.slice(ref.lastIndexOf('/') + 1);
};

/* A card of these kinds draws the picture's row even when it is empty, as for a pod on a cluster with no metrics
   server, which keeps the facts below in the same place. */
const PICTURED: Readonly<Record<string, readonly string[]>> = {
  '': ['Node', 'Pod', 'ResourceQuota', 'Service'],
  apps: ['DaemonSet', 'Deployment', 'ReplicaSet', 'StatefulSet'],
  autoscaling: ['HorizontalPodAutoscaler'],
  batch: ['CronJob'],
};

export function cardOf(m: ClusterModel, o: ClusterObject, ctx: CardContext): Card {
  const plain = o.detail.level !== 'missing' && o.detail.level !== 'proposed';
  const card: Card = { status: statusOf(m, o, ctx), bars: plain ? barsOf(m, o, ctx) : [], facts: factsOf(m, o, ctx) };
  return plain && PICTURED[o.group]?.includes(o.kind) ? { ...card, pictured: true } : card;
}
