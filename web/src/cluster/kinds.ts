/* Which kinds the page draws, the column each sits in, and how each is read. */
import type { ResourceType } from '../api/resources';
import { kindId, type ColumnId, type KindInfo, type ReadMode } from './types';

/** The columns of the page, left to right. */
export const COLUMNS: readonly { id: ColumnId; label: string }[] = [
  { id: 'run', label: 'Compute' },
  { id: 'pod', label: 'Pods' },
  { id: 'net', label: 'Network' },
  { id: 'cfg', label: 'Config' },
  { id: 'sto', label: 'Storage' },
  { id: 'acc', label: 'Access' },
  { id: 'pol', label: 'Policy' },
  { id: 'ext', label: 'Custom' },
];

/* The order of this list is the order of cards inside a cell. */
const DRAWN: readonly (readonly [group: string, kind: string, column: ColumnId, read: ReadMode])[] = [
  ['apps', 'Deployment', 'run', 'full'],
  ['apps', 'StatefulSet', 'run', 'full'],
  ['apps', 'DaemonSet', 'run', 'full'],
  ['batch', 'CronJob', 'run', 'full'],
  ['batch', 'Job', 'run', 'full'],
  ['apps', 'ReplicaSet', 'run', 'table'],
  ['', 'Node', 'run', 'full'],
  ['', 'Pod', 'pod', 'table'],
  ['', 'Service', 'net', 'full'],
  ['networking.k8s.io', 'Ingress', 'net', 'full'],
  ['networking.k8s.io', 'NetworkPolicy', 'net', 'full'],
  ['networking.k8s.io', 'IngressClass', 'net', 'full'],
  ['', 'ConfigMap', 'cfg', 'full'],
  ['', 'Secret', 'cfg', 'named'],
  ['', 'PersistentVolumeClaim', 'sto', 'full'],
  ['', 'PersistentVolume', 'sto', 'full'],
  ['storage.k8s.io', 'StorageClass', 'sto', 'full'],
  ['', 'ServiceAccount', 'acc', 'meta'],
  ['rbac.authorization.k8s.io', 'Role', 'acc', 'full'],
  ['rbac.authorization.k8s.io', 'RoleBinding', 'acc', 'full'],
  ['rbac.authorization.k8s.io', 'ClusterRole', 'acc', 'full'],
  ['rbac.authorization.k8s.io', 'ClusterRoleBinding', 'acc', 'full'],
  ['autoscaling', 'HorizontalPodAutoscaler', 'pol', 'full'],
  ['policy', 'PodDisruptionBudget', 'pol', 'full'],
  ['', 'ResourceQuota', 'pol', 'full'],
  ['scheduling.k8s.io', 'PriorityClass', 'pol', 'full'],
  ['cert-manager.io', 'Certificate', 'ext', 'full'],
  ['cert-manager.io', 'ClusterIssuer', 'ext', 'full'],
  ['kaddie.org', 'SRETrigger', 'ext', 'full'],
  ['kaddie.org', 'SREConfig', 'ext', 'full'],
  /* A CRD's facts come from its name and from discovery, so its schema, often hundreds of kilobytes, is never
     downloaded. */
  ['apiextensions.k8s.io', 'CustomResourceDefinition', 'ext', 'meta'],
];

/** The groups Kubernetes itself serves. A listable kind of any other group is a custom resource. */
const BUILT_IN = new Set([
  '', 'admissionregistration.k8s.io', 'apiextensions.k8s.io', 'apiregistration.k8s.io', 'apps', 'authentication.k8s.io',
  'authorization.k8s.io', 'autoscaling', 'batch', 'certificates.k8s.io', 'coordination.k8s.io', 'discovery.k8s.io',
  'events.k8s.io', 'extensions', 'flowcontrol.apiserver.k8s.io', 'internal.apiserver.k8s.io', 'networking.k8s.io',
  'node.k8s.io', 'policy', 'rbac.authorization.k8s.io', 'resource.k8s.io', 'scheduling.k8s.io', 'storage.k8s.io',
  'storagemigration.k8s.io', 'metrics.k8s.io', 'custom.metrics.k8s.io', 'external.metrics.k8s.io',
]);

/** An SREProposal is a change: the Feed and the conversation show it, the page does not. */
const NOT_DRAWN = new Set([kindId('kaddie.org', 'SREProposal')]);

export const METRICS_GROUP = 'metrics.k8s.io';

/**
 * Whether the page has a card for any object of this kind: a drawn kind, or a custom resource. A Secret is
 * on the page only while another object names it, so its kind alone does not say it has one.
 */
export function canPlace(group: string, kind: string): boolean {
  if (group === '' && kind === 'Secret') return false;
  return DRAWN.some(([g, k]) => g === group && k === kind) || (!BUILT_IN.has(group) && !NOT_DRAWN.has(kindId(group, kind)));
}

export function shortName(kind: string, shortNames: readonly string[]): string {
  return shortNames[0] || (kind.length <= 6 ? kind.toLowerCase() : kind.replace(/[^A-Z]/g, ''));
}

/** A kind that is never listed, in any form, whatever discovery says about it. */
export const isSecret = (group: string, resource: string): boolean => group === '' && resource === 'secrets';

/**
 * Every kind the page reads, from discovery: the drawn kinds the cluster serves, every custom resource,
 * EndpointSlices (for a Service's squares), and Secrets, which are drawn by name and never read.
 */
export function kindsOf(types: readonly ResourceType[]): KindInfo[] {
  const drawn = new Map(DRAWN.map(([group, kind, column, read], order) => [kindId(group, kind), { column, read, order }]));
  const slices = kindId('discovery.k8s.io', 'EndpointSlice');
  const custom: ResourceType[] = [];
  const out: KindInfo[] = [];
  const info = (t: ResourceType, column: ColumnId, read: ReadMode, order: number): KindInfo => ({
    id: kindId(t.group, t.kind),
    group: t.group,
    version: t.version,
    resource: t.resource,
    kind: t.kind,
    namespaced: t.namespaced,
    short: shortName(t.kind, t.shortNames),
    column,
    order,
    read,
  });
  for (const t of types) {
    const id = kindId(t.group, t.kind);
    const known = drawn.get(id);
    if (isSecret(t.group, t.resource)) out.push(info(t, 'cfg', 'named', drawn.get(kindId('', 'Secret'))!.order));
    else if (!t.listable || NOT_DRAWN.has(id)) continue;
    else if (known) out.push(info(t, known.column, known.read, known.order));
    else if (id === slices) out.push(info(t, 'net', 'support', DRAWN.length));
    else if (!BUILT_IN.has(t.group)) custom.push(t);
  }
  custom.sort((a, b) => a.kind.localeCompare(b.kind) || a.group.localeCompare(b.group));
  custom.forEach((t, i) => out.push(info(t, 'ext', 'full', DRAWN.length + 1 + i)));
  /* Secrets are known by name only, so they are on the page even when discovery does not show the type. */
  if (!out.some((k) => k.id === kindId('', 'Secret'))) {
    out.push(info({ group: '', version: 'v1', resource: 'secrets', kind: 'Secret', namespaced: true, names: [], shortNames: [], listable: false, preferred: true }, 'cfg', 'named', drawn.get(kindId('', 'Secret'))!.order));
  }
  return out.sort((a, b) => a.order - b.order);
}
