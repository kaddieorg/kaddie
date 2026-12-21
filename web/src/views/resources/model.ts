import type { LiveProposal } from '../../api/k8s';
import { addressKey, type GraphNode, type KubeObject, type ResourceAddress, type ResourceType } from '../../api/resources';
import { arr, num, obj, splitApiVersion, str } from '../../components/records/decode';
import type { ObjectRefProps } from '../../components/ObjectRef';
import { addressRef } from '../../components/ObjectRef/resource';
import { formatAge } from '../../format';
import { hasOutcome, proposalType, REQUESTS_OF, requestTarget, type RequestFields } from '../proposals/model';

export const ageOf = (ts: string | undefined, now: number): string => formatAge(ts, now) ?? 'unknown';

export const nodeRef = (n: GraphNode): ObjectRefProps => ({ ...addressRef(n), kind: n.kind, state: n.state });

const n2 = (v: unknown): number => num(v);
const ratio = (a: unknown, b: unknown): string => `${n2(a)}/${n2(b)}`;

function podLine(o: KubeObject): string {
  const status = obj(o.status);
  const statuses = arr(status.containerStatuses).map(obj);
  const ready = statuses.filter((c) => c.ready === true).length;
  const restarts = statuses.reduce((sum, c) => sum + n2(c.restartCount), 0);
  const waiting = statuses.map((c) => str(obj(obj(c.state).waiting).reason)).find((r) => r !== '');
  const parts = [str(status.phase) || 'Unknown phase', `${ready}/${statuses.length} containers ready`, `${restarts} restarts`];
  if (waiting) parts.push(`waiting: ${waiting}`);
  const node = str(obj(o.spec).nodeName);
  if (node) parts.push(`on ${node}`);
  return parts.join(', ');
}

function nodeLine(o: KubeObject): string {
  const conditions = arr(obj(o.status).conditions).map(obj);
  const ready = conditions.find((c) => c.type === 'Ready');
  const parts = [`Ready: ${str(ready?.status) || 'Unknown'}`];
  const v = str(obj(obj(o.status).nodeInfo).kubeletVersion);
  if (v) parts.push(`kubelet ${v}`);
  if (obj(o.spec).unschedulable === true) parts.push('cordoned');
  return parts.join(', ');
}

/** A one-line, kind-specific status. Null for a kind with no specific line: the generic view shows YAML and events. */
export function statusLine(o: KubeObject): string | null {
  const { group } = splitApiVersion(str(o.apiVersion));
  const spec = obj(o.spec);
  const st = obj(o.status);
  const key = `${group}/${str(o.kind)}`;
  switch (key) {
    case 'apps/Deployment':
      return `${ratio(st.readyReplicas, spec.replicas ?? st.replicas)} ready, ${n2(st.updatedReplicas)} updated, ${n2(st.availableReplicas)} available`;
    case 'apps/StatefulSet':
      return `${ratio(st.readyReplicas, spec.replicas)} ready, ${n2(st.updatedReplicas)} updated`;
    case 'apps/DaemonSet':
      return `${ratio(st.numberReady, st.desiredNumberScheduled)} ready, ${n2(st.updatedNumberScheduled)} updated, ${n2(st.numberMisscheduled)} misscheduled`;
    case 'apps/ReplicaSet':
      return `${ratio(st.readyReplicas, spec.replicas)} ready`;
    case '/Pod':
      return podLine(o);
    case 'batch/Job':
      return `${n2(st.active)} active, ${n2(st.succeeded)} succeeded, ${n2(st.failed)} failed${spec.completions === undefined ? '' : ` of ${n2(spec.completions)} completions`}`;
    case 'batch/CronJob':
      return `schedule ${str(spec.schedule)}${spec.suspend === true ? ', suspended' : ''}, ${arr(st.active).length} active${st.lastScheduleTime ? `, last scheduled ${str(st.lastScheduleTime)}` : ''}`;
    case '/Service': {
      const ports = arr(spec.ports)
        .map(obj)
        .map((p) => `${n2(p.port)}/${str(p.protocol) || 'TCP'}`);
      return `${str(spec.type) || 'ClusterIP'}, cluster IP ${str(spec.clusterIP) || 'none'}${ports.length ? `, ports ${ports.join(' ')}` : ''}`;
    }
    case '/Node':
      return nodeLine(o);
    case '/Namespace':
      return str(st.phase) || 'Unknown phase';
    case 'autoscaling/HorizontalPodAutoscaler':
      return `${n2(st.currentReplicas)} current, ${n2(st.desiredReplicas)} desired (min ${n2(spec.minReplicas ?? 1)}, max ${n2(spec.maxReplicas)})`;
    case 'policy/PodDisruptionBudget':
      return `${n2(st.currentHealthy)} healthy of ${n2(st.desiredHealthy)} desired, ${n2(st.disruptionsAllowed)} disruptions allowed`;
  }
  return null;
}

/** Open, actionable Api proposals whose requests name this object. */
export function targetsObject(p: LiveProposal, a: ResourceAddress): boolean {
  if (proposalType(p) !== 'Api' || hasOutcome(p)) return false;
  return REQUESTS_OF(p).some((r) => {
    const t = requestTarget(r);
    return t.resource === a.resource && t.group === a.group && t.namespace === a.namespace && t.name === a.name;
  });
}

/** The objects a proposal's requests change, once each, in request order. Secrets are never read. */
export function proposalTargets(requests: RequestFields[]): ResourceAddress[] {
  const seen = new Set<string>();
  const out: ResourceAddress[] = [];
  for (const r of requests) {
    const t = requestTarget(r);
    if (!t.name || !t.resource || t.resource === 'secrets' || seen.has(addressKey(t))) continue;
    seen.add(addressKey(t));
    out.push(t);
  }
  return out;
}

// ---- finding an object by kind and name ----

const GROUP_ORDER = ['', 'apps', 'batch', 'autoscaling', 'policy', 'networking.k8s.io'];

const groupRank = (g: string): number => {
  const i = GROUP_ORDER.indexOf(g);
  return i === -1 ? GROUP_ORDER.length : i;
};

export type SearchQuery = { kind: string; namespace: string; name: string };

/** `kind namespace/name` or `kind/name`; null when the text is neither. */
export function parseSearch(text: string): SearchQuery | null {
  const parts = text.trim().split(/\s+/);
  if (parts.length === 2) {
    const [kind = '', ref = ''] = parts;
    const [ns, name, ...rest] = ref.split('/');
    if (rest.length > 0 || !ns || !name || !kind || kind.includes('/')) return null;
    return { kind: kind.toLowerCase(), namespace: ns, name };
  }
  if (parts.length === 1 && (parts[0] ?? '').includes('/')) {
    const [kind, name, ...rest] = (parts[0] ?? '').split('/');
    if (rest.length > 0 || !kind || !name) return null;
    return { kind: kind.toLowerCase(), namespace: '', name };
  }
  return null;
}

export type SearchResolution = { ok: true; target: ResourceAddress } | { ok: false; reason: string };

export function resolveSearch(q: SearchQuery, types: ResourceType[]): SearchResolution {
  const ranked = [...types].sort((a, b) => groupRank(a.group) - groupRank(b.group) || a.group.localeCompare(b.group) || a.resource.localeCompare(b.resource));
  const t = ranked.find((x) => x.names.includes(q.kind));
  if (!t) return { ok: false, reason: `The cluster serves no kind called "${q.kind}".` };
  if (t.namespaced && q.namespace === '') return { ok: false, reason: `${t.kind} is namespaced: write "${q.kind} namespace/name".` };
  if (!t.namespaced && q.namespace !== '') return { ok: false, reason: `${t.kind} is cluster-scoped: write "${q.kind}/name".` };
  return { ok: true, target: { group: t.group, version: t.version, resource: t.resource, namespace: q.namespace, name: q.name } };
}

/** The version of a route that carried none ("_"): the preferred version of the group's resource. */
export function versionOf(types: ResourceType[], group: string, resource: string): string | null {
  return types.find((t) => t.group === group && t.resource === resource)?.version ?? null;
}
