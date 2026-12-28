/* The boundary: everything the cluster sends becomes the types of types.ts here, or is dropped. Cluster data
   is untrusted, so no shape inside is taken on trust. */
import { arr, isObj, num, obj, splitApiVersion, str, strs, type Obj } from '../api/decode';
import type {
  Amounts,
  LabelSelector,
  Meta,
  NamedRef,
  OwnerRef,
  PodFacts,
  PodRow,
  PodTemplate,
  ReadObject,
  ReplicaSetRow,
  Spec,
  Usage,
} from './types';
import { kindId, type KindInfo } from './types';

/* ---------- Small values ---------- */

const time = (v: unknown): number | null => {
  const t = Date.parse(str(v));
  return Number.isNaN(t) ? null : t;
};

const UNITS: Record<string, number> = {
  n: 1e-9, u: 1e-6, m: 1e-3, '': 1, k: 1e3, M: 1e6, G: 1e9, T: 1e12, P: 1e15, E: 1e18,
  Ki: 2 ** 10, Mi: 2 ** 20, Gi: 2 ** 30, Ti: 2 ** 40, Pi: 2 ** 50, Ei: 2 ** 60,
};

/** A Kubernetes quantity ("250m", "1.5Gi", 4) as cores or bytes. Null when it is not one. */
export function quantity(v: unknown): number | null {
  if (typeof v === 'number') return Number.isFinite(v) ? v : null;
  const m = /^([+-]?[0-9]*\.?[0-9]+(?:e[+-]?[0-9]+)?)([a-zA-Z]{0,2})$/.exec(str(v));
  const unit = m ? UNITS[m[2] ?? ''] : undefined;
  return m && unit !== undefined ? Number(m[1]) * unit : null;
}

/** Bytes written the way a manifest writes them. */
export function bytesText(bytes: number): string {
  if (bytes >= 2 ** 30 && bytes % 2 ** 30 === 0) return `${bytes / 2 ** 30}Gi`;
  return `${Math.round(bytes / 2 ** 20)}Mi`;
}

const stringMap = (v: unknown): Record<string, string> =>
  Object.fromEntries(Object.entries(obj(v)).filter((e): e is [string, string] => typeof e[1] === 'string'));

const textOf = (v: unknown): string => (typeof v === 'number' ? String(v) : str(v));

/* ---------- Metadata ---------- */

const DEFAULT_CLASS = ['storageclass.kubernetes.io/is-default-class', 'ingressclass.kubernetes.io/is-default-class'];

function ownerOf(v: unknown): OwnerRef | null {
  const ref = arr(v).map(obj).find((r) => r.controller === true);
  if (!ref) return null;
  const kind = str(ref.kind);
  const name = str(ref.name);
  return kind && name ? { group: splitApiVersion(str(ref.apiVersion)).group, kind, name } : null;
}

/** An object's metadata, or null when it has no name: nothing can be drawn for it. */
export function parseMeta(v: unknown): Meta | null {
  const m = obj(obj(v).metadata);
  const name = str(m.name);
  if (!name) return null;
  const annotations = obj(m.annotations);
  const edits = arr(m.managedFields).flatMap((f) => time(obj(f).time) ?? []);
  return {
    uid: str(m.uid) || `${str(m.namespace)}/${name}`,
    resourceVersion: str(m.resourceVersion),
    name,
    namespace: str(m.namespace),
    labels: stringMap(m.labels),
    owner: ownerOf(m.ownerReferences),
    created: time(m.creationTimestamp),
    edited: edits.length ? Math.max(...edits) : null,
    generation: num(m.generation),
    revision: str(annotations['deployment.kubernetes.io/revision']),
    isDefault: DEFAULT_CLASS.some((k) => annotations[k] === 'true'),
  };
}

export const listVersion = (body: unknown): string => str(obj(obj(body).metadata).resourceVersion);

/** One page of a metadata-only list. A server that answers with whole objects is read the same way. */
export function parseMetaPage(body: unknown, info: KindInfo): ReadObject[] {
  return arr(obj(body).items).flatMap((v): ReadObject[] => {
    const meta = parseMeta(v);
    return meta ? [{ kind: info.id, detail: { level: 'meta', meta } }] : [];
  });
}

/* ---------- Tables ---------- */

/** "6 (5m ago)" and 6 are both 6. */
const count = (v: unknown): number => (typeof v === 'number' ? num(v) : Number.parseInt(str(v), 10) || 0);
const printed = (v: unknown): string => {
  const s = textOf(v);
  return s === '<none>' || s === '<unknown>' ? '' : s;
};

function podRow(cell: (column: string) => unknown): PodRow {
  const [ready, containers] = str(cell('Ready')).split('/');
  return {
    of: 'pod',
    ready: count(ready),
    containers: count(containers),
    status: str(cell('Status')),
    restarts: count(cell('Restarts')),
    ip: printed(cell('IP')),
    node: printed(cell('Node')),
  };
}

function replicaSetRow(cell: (column: string) => unknown): ReplicaSetRow {
  return {
    of: 'replicaset',
    desired: count(cell('Desired')),
    ready: count(cell('Ready')),
    images: printed(cell('Images')).split(',').filter(Boolean),
  };
}

/** One page of a Table. Cells are found by the column's name, never by its place. */
export function parseTablePage(body: unknown, info: KindInfo): ReadObject[] {
  const at = new Map(arr(obj(body).columnDefinitions).map((c, i) => [str(obj(c).name), i]));
  const make = info.kind === 'Pod' ? podRow : replicaSetRow;
  return arr(obj(body).rows).flatMap((v): ReadObject[] => {
    const row = obj(v);
    const meta = parseMeta(row.object);
    const cells = arr(row.cells);
    if (!meta) return [];
    return [{ kind: info.id, detail: { level: 'row', meta, row: make((c) => cells[at.get(c) ?? -1]) } }];
  });
}

/* ---------- Full objects ---------- */

function sum(values: readonly (number | null)[], needAll: boolean): number | null {
  if (!values.length || (needAll && values.some((v) => v === null))) return null;
  const set = values.filter((v): v is number => v !== null);
  return set.length ? set.reduce((a, b) => a + b, 0) : null;
}

export function podTemplate(spec: unknown): PodTemplate {
  const s = obj(spec);
  const containers = arr(s.containers).map(obj);
  const resources = containers.map((c) => obj(c.resources));
  const written = (kind: 'requests' | 'limits'): string => {
    const all = resources.map((r) => obj(r[kind]).memory);
    if (all.length === 1) return textOf(all[0]);
    const total = sum(all.map(quantity), kind === 'limits');
    return total === null ? '' : bytesText(total);
  };
  const amounts = (kind: 'requests' | 'limits'): Amounts => ({
    cpu: sum(resources.map((r) => quantity(obj(r[kind]).cpu)), kind === 'limits'),
    memory: sum(resources.map((r) => quantity(obj(r[kind]).memory)), kind === 'limits'),
  });
  const volumes = arr(s.volumes).map(obj);
  const projected = volumes.flatMap((v) => arr(obj(v.projected).sources).map(obj));
  const all = [...containers, ...arr(s.initContainers).map(obj)];
  const envFrom = all.flatMap((c) => arr(c.envFrom).map(obj));
  const env = all.flatMap((c) => arr(c.env).map((e) => obj(obj(e).valueFrom)));
  const refs = (list: readonly { ref: unknown; key: 'name' | 'secretName' }[]): NamedRef[] => {
    const out = new Map<string, boolean>();
    for (const { ref, key } of list) {
      const r = obj(ref);
      const name = str(r[key]);
      /* A name is optional only when every place that names it says so. */
      if (name) out.set(name, (out.get(name) ?? true) && r.optional === true);
    }
    return [...out].map(([name, optional]) => ({ name, optional }));
  };
  const named = (ref: unknown) => ({ ref, key: 'name' as const });
  return {
    images: containers.map((c) => str(c.image)).filter(Boolean),
    requests: amounts('requests'),
    limits: amounts('limits'),
    memoryText: { request: written('requests'), limit: written('limits') },
    serviceAccount: str(s.serviceAccountName) || 'default',
    configMaps: refs([
      ...volumes.map((v) => named(v.configMap)),
      ...projected.map((v) => named(v.configMap)),
      ...envFrom.map((e) => named(e.configMapRef)),
      ...env.map((e) => named(e.configMapKeyRef)),
    ]),
    secrets: refs([
      ...volumes.map((v) => ({ ref: v.secret, key: 'secretName' as const })),
      ...projected.map((v) => named(v.secret)),
      ...envFrom.map((e) => named(e.secretRef)),
      ...env.map((e) => named(e.secretKeyRef)),
    ]),
    claims: volumes.map((v) => str(obj(v.persistentVolumeClaim).claimName)).filter(Boolean),
  };
}

const selectorOf = (v: unknown): LabelSelector => {
  const s = obj(v);
  return {
    matchLabels: stringMap(s.matchLabels),
    matchExpressions: arr(s.matchExpressions).map((e) => {
      const x = obj(e);
      return { key: str(x.key), operator: str(x.operator), values: strs(x.values) };
    }),
  };
};

const condition = (status: Obj, type: string): Obj | undefined => arr(status.conditions).map(obj).find((c) => c.type === type);
const isTrue = (status: Obj, type: string) => condition(status, type)?.status === 'True';

const READ_VERBS = new Set(['get', 'list', 'watch']);

function rolePieces(o: Obj, meta: Meta): { rules: number; writable: string[]; canWrite: boolean; builtin: boolean } {
  const rules = arr(o.rules).map(obj);
  const writing = rules.filter((r) => strs(r.verbs).some((v) => !READ_VERBS.has(v)));
  return {
    rules: rules.length,
    writable: [...new Set(writing.flatMap((r) => strs(r.resources)))],
    canWrite: writing.length > 0,
    builtin: meta.labels['kubernetes.io/bootstrapping'] === 'rbac-defaults',
  };
}

const bindingPieces = (o: Obj, namespace: string) => ({
  role: { kind: str(obj(o.roleRef).kind), name: str(obj(o.roleRef).name) },
  subjects: arr(o.subjects).flatMap((v) => {
    const s = obj(v);
    const kind = str(s.kind);
    const name = str(s.name);
    return kind && name ? [{ kind, name, namespace: str(s.namespace) || (kind === 'ServiceAccount' ? namespace : '') }] : [];
  }),
});

/** The metric named cpu of an autoscaling/v2 list, its averageUtilization. */
function cpuUtilization(list: unknown, part: 'current' | 'target'): number | null {
  for (const v of arr(list)) {
    const resource = obj(obj(v).resource);
    if (resource.name !== 'cpu') continue;
    const n = obj(resource[part]).averageUtilization;
    return typeof n === 'number' ? n : null;
  }
  return null;
}

/** What the page keeps of one whole object, by kind. */
export function parseSpec(info: KindInfo, value: unknown, meta: Meta): Spec {
  const o = obj(value);
  const spec = obj(o.spec);
  const status = obj(o.status);
  const is = (group: string, kind: string) => info.id === kindId(group, kind);
  if (is('apps', 'Deployment') || is('apps', 'StatefulSet')) {
    const strategy = obj(spec.strategy);
    const stateful = info.kind === 'StatefulSet';
    return {
      of: stateful ? 'StatefulSet' : 'Deployment',
      replicas: spec.replicas === undefined ? 1 : num(spec.replicas),
      ready: num(status.readyReplicas),
      updated: num(status.updatedReplicas),
      current: num(status.replicas),
      observedGeneration: num(status.observedGeneration),
      revisionPending: stateful && !!str(status.updateRevision) && !!str(status.currentRevision) && status.updateRevision !== status.currentRevision,
      updateRevision: str(status.updateRevision),
      strategy: stateful ? str(obj(spec.updateStrategy).type) || str(spec.podManagementPolicy) : str(strategy.type),
      maxUnavailable: textOf(obj(strategy.rollingUpdate).maxUnavailable),
      claimTemplates: arr(spec.volumeClaimTemplates).map((t) => str(obj(obj(t).metadata).name)).filter(Boolean),
      template: podTemplate(obj(spec.template).spec),
    };
  }
  if (is('apps', 'DaemonSet')) {
    return {
      of: 'DaemonSet',
      replicas: num(status.desiredNumberScheduled),
      ready: num(status.numberReady),
      updated: num(status.updatedNumberScheduled),
      current: num(status.currentNumberScheduled),
      observedGeneration: num(status.observedGeneration),
      revisionPending: false,
      updateRevision: '',
      strategy: str(obj(spec.updateStrategy).type),
      maxUnavailable: textOf(obj(obj(spec.updateStrategy).rollingUpdate).maxUnavailable),
      claimTemplates: [],
      template: podTemplate(obj(spec.template).spec),
    };
  }
  if (is('batch', 'CronJob')) {
    return {
      of: 'CronJob',
      schedule: str(spec.schedule),
      suspend: spec.suspend === true,
      lastSchedule: time(status.lastScheduleTime),
      lastSuccess: time(status.lastSuccessfulTime),
      active: arr(status.active).length,
      template: podTemplate(obj(obj(obj(spec.jobTemplate).spec).template).spec),
    };
  }
  if (is('batch', 'Job')) {
    return {
      of: 'Job',
      completions: spec.completions === undefined ? 1 : num(spec.completions),
      succeeded: num(status.succeeded),
      failed: isTrue(status, 'Failed'),
      active: num(status.active),
      started: time(status.startTime),
      completed: time(status.completionTime),
      backoffLimit: spec.backoffLimit === undefined ? 6 : num(spec.backoffLimit),
      template: podTemplate(obj(spec.template).spec),
    };
  }
  if (is('', 'Node')) {
    const allocatable = obj(status.allocatable);
    const capacity = obj(status.capacity);
    return {
      of: 'Node',
      ready: isTrue(status, 'Ready'),
      unschedulable: spec.unschedulable === true,
      kubelet: str(obj(status.nodeInfo).kubeletVersion),
      allocatable: { cpu: quantity(allocatable.cpu), memory: quantity(allocatable.memory), pods: quantity(allocatable.pods) },
      cpuText: textOf(capacity.cpu),
      memoryText: textOf(capacity.memory),
    };
  }
  if (is('', 'Service')) {
    return {
      of: 'Service',
      type: str(spec.type) || 'ClusterIP',
      clusterIP: str(spec.clusterIP),
      externalName: str(spec.externalName),
      ports: arr(spec.ports).map((v) => {
        const p = obj(v);
        return { port: num(p.port), targetPort: textOf(p.targetPort) || textOf(p.port), protocol: str(p.protocol) || 'TCP' };
      }),
      selector: stringMap(spec.selector),
    };
  }
  if (is('networking.k8s.io', 'Ingress')) {
    const rules = arr(spec.rules).map(obj);
    const backends = [obj(spec.defaultBackend), ...rules.flatMap((r) => arr(obj(r.http).paths).map((p) => obj(obj(p).backend)))];
    return {
      of: 'Ingress',
      hosts: [...new Set(rules.map((r) => str(r.host)).filter(Boolean))],
      services: [...new Set(backends.map((b) => str(obj(b.service).name)).filter(Boolean))],
      tlsSecrets: [...new Set(arr(spec.tls).map((t) => str(obj(t).secretName)).filter(Boolean))],
      className: str(spec.ingressClassName),
      addresses: arr(obj(status.loadBalancer).ingress).map((a) => str(obj(a).ip) || str(obj(a).hostname)).filter(Boolean),
    };
  }
  if (is('networking.k8s.io', 'NetworkPolicy')) {
    const types = strs(spec.policyTypes);
    return {
      of: 'NetworkPolicy',
      selector: selectorOf(spec.podSelector),
      incoming: types.length ? types.includes('Ingress') : true,
      outgoing: types.length ? types.includes('Egress') : arr(spec.egress).length > 0,
      ingressRules: arr(spec.ingress).length,
      egressRules: arr(spec.egress).length,
    };
  }
  if (is('networking.k8s.io', 'IngressClass')) return { of: 'IngressClass', controller: str(spec.controller) };
  if (is('', 'ConfigMap')) {
    const data = stringMap(o.data);
    const binary = stringMap(o.binaryData);
    const utf8 = new TextEncoder();
    /* Only the count and the size are kept: the values themselves are not held. */
    return {
      of: 'ConfigMap',
      keys: Object.keys(data).length + Object.keys(binary).length,
      bytes: Object.values(data).reduce((n, v) => n + utf8.encode(v).length, 0) + Object.values(binary).reduce((n, v) => n + Math.floor((v.replace(/=+$/, '').length * 3) / 4), 0),
    };
  }
  if (is('', 'PersistentVolumeClaim')) {
    return {
      of: 'PersistentVolumeClaim',
      phase: str(status.phase),
      size: textOf(obj(status.capacity).storage) || textOf(obj(obj(spec.resources).requests).storage),
      storageClass: str(spec.storageClassName),
      volume: str(spec.volumeName),
      accessModes: strs(spec.accessModes),
    };
  }
  if (is('', 'PersistentVolume')) {
    const claim = obj(spec.claimRef);
    return {
      of: 'PersistentVolume',
      size: textOf(obj(spec.capacity).storage),
      claim: str(claim.name) ? { namespace: str(claim.namespace), name: str(claim.name) } : null,
      reclaimPolicy: str(spec.persistentVolumeReclaimPolicy),
      storageClass: str(spec.storageClassName),
      driver: str(obj(spec.csi).driver),
      phase: str(status.phase),
    };
  }
  if (is('storage.k8s.io', 'StorageClass')) {
    return {
      of: 'StorageClass',
      provisioner: str(o.provisioner),
      diskType: str(obj(o.parameters).type),
      canGrow: o.allowVolumeExpansion === true,
      reclaimPolicy: str(o.reclaimPolicy) || 'Delete',
    };
  }
  if (is('rbac.authorization.k8s.io', 'Role')) return { of: 'Role', ...rolePieces(o, meta) };
  if (is('rbac.authorization.k8s.io', 'ClusterRole')) return { of: 'ClusterRole', ...rolePieces(o, meta) };
  if (is('rbac.authorization.k8s.io', 'RoleBinding')) return { of: 'RoleBinding', ...bindingPieces(o, meta.namespace) };
  if (is('rbac.authorization.k8s.io', 'ClusterRoleBinding')) return { of: 'ClusterRoleBinding', ...bindingPieces(o, '') };
  if (is('autoscaling', 'HorizontalPodAutoscaler')) {
    const target = obj(spec.scaleTargetRef);
    return {
      of: 'HorizontalPodAutoscaler',
      target: { group: splitApiVersion(str(target.apiVersion)).group, kind: str(target.kind), name: str(target.name) },
      min: spec.minReplicas === undefined ? 1 : num(spec.minReplicas),
      max: num(spec.maxReplicas),
      current: num(status.currentReplicas),
      cpuNow: cpuUtilization(status.currentMetrics, 'current'),
      cpuGoal: cpuUtilization(spec.metrics, 'target'),
    };
  }
  if (is('policy', 'PodDisruptionBudget')) {
    return {
      of: 'PodDisruptionBudget',
      allowed: num(status.disruptionsAllowed),
      healthy: num(status.currentHealthy),
      desired: num(status.desiredHealthy),
      expected: num(status.expectedPods),
      selector: isObj(spec.selector) ? selectorOf(spec.selector) : null,
    };
  }
  if (is('', 'ResourceQuota')) {
    const used = obj(status.used);
    const hard = isObj(status.hard) ? status.hard : obj(spec.hard);
    return {
      of: 'ResourceQuota',
      amounts: Object.entries(hard).flatMap(([name, v]) => {
        const limit = quantity(v);
        return limit === null ? [] : [{ name, used: quantity(used[name]) ?? 0, hard: limit, hardText: textOf(v) }];
      }),
    };
  }
  if (is('scheduling.k8s.io', 'PriorityClass')) return { of: 'PriorityClass', value: num(o.value), globalDefault: o.globalDefault === true };
  if (is('cert-manager.io', 'Certificate')) {
    const issuer = obj(spec.issuerRef);
    return {
      of: 'Certificate',
      ready: isTrue(status, 'Ready'),
      notAfter: time(status.notAfter),
      renewal: time(status.renewalTime),
      lastFailure: time(status.lastFailureTime),
      host: strs(spec.dnsNames)[0] ?? str(spec.commonName),
      issuer: { group: str(issuer.group) || 'cert-manager.io', kind: str(issuer.kind) || 'Issuer', name: str(issuer.name) },
      secretName: str(spec.secretName),
    };
  }
  if (is('cert-manager.io', 'ClusterIssuer')) {
    return { of: 'ClusterIssuer', ready: isTrue(status, 'Ready'), acmeServer: str(obj(spec.acme).server), ca: isObj(spec.ca) };
  }
  if (is('kaddie.org', 'SRETrigger')) {
    const watch = obj(spec.watch);
    const schedule = obj(spec.schedule);
    return {
      of: 'SRETrigger',
      mode: str(spec.mode),
      watches: str(watch.resource) || (isObj(spec.webhook) ? 'webhook' : ''),
      cron: str(schedule.cron),
      zone: str(schedule.timezone),
      cooldown: str(obj(spec.controls).cooldown),
      lastFired: time(status.lastFired),
      invalid: condition(status, 'Valid')?.status === 'False',
    };
  }
  if (is('kaddie.org', 'SREConfig')) {
    return { of: 'SREConfig', mode: str(spec.mode), triggersPaused: spec.triggersPaused === true, changedBy: str(spec.changedBy) };
  }
  if (is('discovery.k8s.io', 'EndpointSlice')) {
    const endpoints = arr(o.endpoints).map(obj);
    return {
      of: 'EndpointSlice',
      service: meta.labels['kubernetes.io/service-name'] ?? '',
      /* An endpoint with no condition is ready (discovery.k8s.io/v1). */
      ready: endpoints.filter((e) => obj(e.conditions).ready !== false).length,
      total: endpoints.length,
    };
  }
  for (const type of ['Ready', 'Available'] as const) {
    const c = condition(status, type);
    if (c) return { of: 'custom', condition: { type, status: c.status === 'True', reason: str(c.reason) } };
  }
  return { of: 'custom', condition: null };
}

/** One page of a whole-object list. */
export function parseFullPage(body: unknown, info: KindInfo): ReadObject[] {
  return arr(obj(body).items).flatMap((v): ReadObject[] => {
    const meta = parseMeta(v);
    return meta ? [{ kind: info.id, detail: { level: 'full', meta, spec: parseSpec(info, v, meta) } }] : [];
  });
}

/* ---------- On demand ---------- */

/** The usage of one pod: its containers added up. Null when the entry names no pod. */
export function parsePodMetrics(v: unknown): { namespace: string; name: string; usage: Usage } | null {
  const o = obj(v);
  const name = str(obj(o.metadata).name);
  if (!name) return null;
  const used = arr(o.containers).map((c) => obj(obj(c).usage));
  return {
    namespace: str(obj(o.metadata).namespace),
    name,
    usage: { cpu: sum(used.map((u) => quantity(u.cpu)), false), memory: sum(used.map((u) => quantity(u.memory)), false) },
  };
}

export function parsePodFacts(value: unknown): PodFacts {
  const status = obj(obj(value).status);
  const worst = arr(status.containerStatuses)
    .map(obj)
    .filter((c) => isObj(obj(c.lastState).terminated))
    .sort((a, b) => num(b.restartCount) - num(a.restartCount))[0];
  const stop = worst ? obj(obj(worst.lastState).terminated) : null;
  return {
    template: podTemplate(obj(value).spec),
    started: time(status.startTime),
    lastStop: stop ? { reason: str(stop.reason), exitCode: num(stop.exitCode) } : null,
  };
}
