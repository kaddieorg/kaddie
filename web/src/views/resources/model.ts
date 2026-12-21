import type { LiveProposal } from '../../api/k8s';
import type { GraphNode, KubeObject, ResourceAddress } from '../../api/resources';
import { arr, num, obj, splitApiVersion, str } from '../../components/records/decode';
import type { ObjectRefProps } from '../../components/ObjectRef';
import { hasOutcome, proposalType, REQUESTS_OF, type RequestFields } from '../proposals/model';

export function ageOf(ts: string | undefined, now: number): string {
  const t = ts ? Date.parse(ts) : NaN;
  if (Number.isNaN(t)) return 'unknown';
  let s = Math.max(0, Math.floor((now - t) / 1000));
  if (s < 60) return `${s}s`;
  s = Math.floor(s / 60);
  if (s < 60) return `${s}m`;
  const h = Math.floor(s / 60);
  if (h < 48) return `${h}h`;
  return `${Math.floor(h / 24)}d`;
}

export function nodeRef(n: GraphNode): ObjectRefProps {
  return {
    apiGroup: n.group,
    kind: n.kind,
    resource: n.resource,
    version: n.version,
    namespace: n.namespace,
    name: n.name,
    state: n.state === 'noAccess' ? 'no-access' : n.state === 'notFound' ? 'not-found' : 'unknown',
  };
}

export const nodeKey = (n: GraphNode): string => `${n.group}/${n.resource}/${n.namespace}/${n.name}`;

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
    const { group } = splitApiVersion(r.apiVersion);
    return r.resource === a.resource && group === a.group && r.namespace === a.namespace && r.name === a.name;
  });
}

/** The objects a proposal's requests change, once each, in request order. Secrets are never read. */
export function proposalTargets(requests: RequestFields[]): ResourceAddress[] {
  const seen = new Set<string>();
  const out: ResourceAddress[] = [];
  for (const r of requests) {
    if (!r.name || !r.resource || r.resource === 'secrets') continue;
    const { group, version } = splitApiVersion(r.apiVersion);
    const a = { group, version, resource: r.resource, namespace: r.namespace, name: r.name };
    const key = `${group}/${version}/${r.resource}/${r.namespace}/${r.name}`;
    if (!seen.has(key)) {
      seen.add(key);
      out.push(a);
    }
  }
  return out;
}

export function sessionObjectFilter(group: string, kind: string, namespace: string, name: string): string {
  return `${group}/${kind}/${namespace}/${name}`;
}
