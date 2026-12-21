import type { ResourceAddress } from '../../api/resources';
import { routes, type AppRoute } from '../../routes';

interface Known {
  resource: string;
  version: string;
}

const KNOWN: Record<string, Known> = {
  '/Pod': { resource: 'pods', version: 'v1' },
  '/Service': { resource: 'services', version: 'v1' },
  '/ConfigMap': { resource: 'configmaps', version: 'v1' },
  '/Namespace': { resource: 'namespaces', version: 'v1' },
  '/Node': { resource: 'nodes', version: 'v1' },
  '/Event': { resource: 'events', version: 'v1' },
  '/Endpoints': { resource: 'endpoints', version: 'v1' },
  '/ServiceAccount': { resource: 'serviceaccounts', version: 'v1' },
  '/PersistentVolumeClaim': { resource: 'persistentvolumeclaims', version: 'v1' },
  '/PersistentVolume': { resource: 'persistentvolumes', version: 'v1' },
  '/ResourceQuota': { resource: 'resourcequotas', version: 'v1' },
  '/LimitRange': { resource: 'limitranges', version: 'v1' },
  'apps/Deployment': { resource: 'deployments', version: 'v1' },
  'apps/StatefulSet': { resource: 'statefulsets', version: 'v1' },
  'apps/DaemonSet': { resource: 'daemonsets', version: 'v1' },
  'apps/ReplicaSet': { resource: 'replicasets', version: 'v1' },
  'batch/Job': { resource: 'jobs', version: 'v1' },
  'batch/CronJob': { resource: 'cronjobs', version: 'v1' },
  'autoscaling/HorizontalPodAutoscaler': { resource: 'horizontalpodautoscalers', version: 'v2' },
  'policy/PodDisruptionBudget': { resource: 'poddisruptionbudgets', version: 'v1' },
  'networking.k8s.io/Ingress': { resource: 'ingresses', version: 'v1' },
  'networking.k8s.io/NetworkPolicy': { resource: 'networkpolicies', version: 'v1' },
  'kaddie.org/SREProposal': { resource: 'sreproposals', version: 'v1alpha1' },
  'kaddie.org/SREConfig': { resource: 'sreconfigs', version: 'v1alpha1' },
  'kaddie.org/SRETrigger': { resource: 'sretriggers', version: 'v1alpha1' },
};

export function pluralize(kind: string): string {
  const k = kind.toLowerCase();
  if (k.endsWith('s') || k.endsWith('x')) return `${k}es`;
  if (k.endsWith('y')) return `${k.slice(0, -1)}ies`;
  return `${k}s`;
}

export interface ObjectRefFields {
  apiGroup?: string;
  kind?: string;
  resource?: string;
  version?: string;
  namespace?: string;
  name: string;
}

/** The fields an object reference shows for an address. */
export const addressRef = (a: ResourceAddress): ObjectRefFields => ({
  apiGroup: a.group,
  version: a.version,
  resource: a.resource,
  namespace: a.namespace,
  name: a.name,
});

export function objectRoute(f: ObjectRefFields): AppRoute {
  const group = f.apiGroup ?? '';
  if (group === 'kaddie.org' && (f.kind === 'SREProposal' || f.resource === 'sreproposals')) return routes.proposal(f.name);
  const known = f.kind ? KNOWN[`${group}/${f.kind}`] : undefined;
  const resource = f.resource ?? known?.resource ?? pluralize(f.kind ?? 'object');
  return routes.resource({
    group,
    version: f.version ?? known?.version ?? '',
    resource,
    namespace: f.namespace ?? '',
    name: f.name,
  });
}

export function objectLabel(f: ObjectRefFields): string {
  const what = f.kind ?? f.resource ?? 'object';
  return f.namespace ? `${what} ${f.namespace}/${f.name}` : `${what} ${f.name}`;
}
