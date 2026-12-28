/* The objects the fake API serves to the Cluster page's tests (fakeCluster.ts): seven namespaces written by
   hand, and a cluster of 200 made from them in code. Test code only. */

export interface Obj {
  metadata: { name: string; namespace?: string; [field: string]: unknown };
  [field: string]: unknown;
}
/** Objects by `resource.group`, the core group by its resource alone. */
export type Objects = Record<string, Obj[]>;

const object = (namespace: string, name: string, fields: object = {}, meta: object = {}): Obj => ({
  metadata: { name, namespace: namespace || undefined, resourceVersion: '1', creationTimestamp: '2026-01-01T00:00:00Z', ...meta },
  ...fields,
});
const ownedBy = (kind: string, name: string) => ({ ownerReferences: [{ apiVersion: 'apps/v1', kind, name, controller: true }] });
const revision = { generation: 1, annotations: { 'deployment.kubernetes.io/revision': '1' } };

interface Uses {
  serviceAccount?: string;
  configMap?: string;
  secret?: string;
  claim?: string;
}

const podSpec = (app: string, uses: Uses) => ({
  serviceAccountName: uses.serviceAccount,
  containers: [
    {
      name: app,
      image: `registry.test/${app}:1`,
      resources: { requests: { cpu: '100m', memory: '64Mi' }, limits: { cpu: '200m', memory: '128Mi' } },
      envFrom: uses.secret ? [{ secretRef: { name: uses.secret } }] : [],
    },
  ],
  volumes: [
    ...(uses.configMap ? [{ name: 'config', configMap: { name: uses.configMap } }] : []),
    ...(uses.claim ? [{ name: 'data', persistentVolumeClaim: { claimName: uses.claim } }] : []),
  ],
});

type PodState = 'running' | 'starting' | 'pending' | 'oom';
const OOM = { terminated: { reason: 'OOMKilled', exitCode: 137 } };
const POD_STATUS: Record<PodState, object> = {
  running: { phase: 'Running', containerStatuses: [{ ready: true, restartCount: 0, state: { running: {} } }] },
  starting: { phase: 'Pending', containerStatuses: [{ ready: false, restartCount: 0, state: { waiting: { reason: 'ContainerCreating' } } }] },
  pending: { phase: 'Pending' },
  oom: { phase: 'Running', containerStatuses: [{ ready: false, restartCount: 4, state: OOM, lastState: OOM }] },
};

const deployment = (namespace: string, name: string, replicas: number, ready: number, updated: number, uses: Uses = {}): Obj =>
  object(
    namespace,
    name,
    {
      spec: { replicas, template: { metadata: { labels: { app: name } }, spec: podSpec(name, uses) } },
      status: { observedGeneration: 1, replicas, readyReplicas: ready, updatedReplicas: updated },
    },
    revision,
  );

/** A Deployment that has settled, its ReplicaSet `{name}-1` and one pod per state, `{name}-1-0` and on. */
function app(namespace: string, name: string, states: readonly PodState[], uses: Uses = {}, nodes: readonly string[] = ['node-a']): Objects {
  const set = `${name}-1`;
  const ready = states.filter((s) => s === 'running').length;
  const spec = podSpec(name, uses);
  return {
    'deployments.apps': [deployment(namespace, name, states.length, ready, states.length, uses)],
    'replicasets.apps': [
      object(
        namespace,
        set,
        { spec: { replicas: states.length, template: { spec } }, status: { replicas: states.length, readyReplicas: ready } },
        { ...revision, ...ownedBy('Deployment', name) },
      ),
    ],
    pods: states.map((state, i) =>
      object(
        namespace,
        `${set}-${i}`,
        { spec: { ...spec, nodeName: state === 'pending' ? undefined : nodes[i % nodes.length] }, status: POD_STATUS[state] },
        { labels: { app: name }, ...ownedBy('ReplicaSet', set) },
      ),
    ),
  };
}

const merge = (parts: readonly Objects[]): Objects => {
  const out: Objects = {};
  for (const part of parts) for (const [resource, items] of Object.entries(part)) (out[resource] ||= []).push(...items);
  return out;
};

const node = (name: string) =>
  object('', name, { status: { conditions: [{ type: 'Ready', status: 'True' }], allocatable: { cpu: '4', memory: '8Gi', pods: '110' } } });
const claim = (namespace: string, name: string, storageClassName: string, volumeName?: string) =>
  object(namespace, name, { spec: { storageClassName, volumeName }, status: { phase: volumeName ? 'Bound' : 'Pending' } });

export const SMALL: Objects = merge([
  /* bank: a workload tied to one of everything, with a pod that ran out of memory. */
  app('bank', 'api', ['running', 'running', 'oom'], { serviceAccount: 'api', configMap: 'api-config', secret: 'api-db', claim: 'ledger' }),
  {
    /* The revision before, scaled to 0. */
    'replicasets.apps': [
      object('bank', 'api-0', { spec: { replicas: 0, template: { spec: podSpec('api', {}) } }, status: { replicas: 0 } }, ownedBy('Deployment', 'api')),
    ],
    services: [object('bank', 'api', { spec: { selector: { app: 'api' }, ports: [{ port: 80 }] } })],
    'ingresses.networking.k8s.io': [
      object('bank', 'api', { spec: { defaultBackend: { service: { name: 'api' } }, tls: [{ secretName: 'api-db' }] } }),
    ],
    configmaps: [object('bank', 'api-config', { data: { mode: 'live' } }), ...['dev', 'lab', 'qa'].map((ns) => object(ns, 'settings'))],
    serviceaccounts: [object('bank', 'api'), object('shop', 'default')],
    persistentvolumeclaims: [claim('bank', 'ledger', 'standard', 'pv-ledger'), claim('data', 'backup-data', 'fast')],
    persistentvolumes: [object('', 'pv-ledger', { spec: { storageClassName: 'standard' } })],
    /* There is no StorageClass "fast". */
    'storageclasses.storage.k8s.io': [object('', 'standard', { provisioner: 'disk.test' })],
    nodes: [node('node-a'), node('node-b')],
  },
  /* data: a pod that waits for a volume. */
  app('data', 'backup', ['pending'], { claim: 'backup-data' }),
  /* ops: a rollout that is running. */
  { 'deployments.apps': [deployment('ops', 'worker', 2, 1, 1)] },
  /* shop: enough alike pods to fold into a stack, the last three still starting. */
  app('shop', 'web', Array.from({ length: 45 }, (_, i) => (i < 42 ? 'running' : 'starting')), {}, ['node-a', 'node-b']),
]);

/** SMALL and 193 more namespaces, `team-000` to `team-192`, of six pods each: 200 namespaces, 1207 pods. */
export const large = (): Objects =>
  merge([SMALL, ...Array.from({ length: 193 }, (_, i) => app(`team-${String(i).padStart(3, '0')}`, 'app', Array<PodState>(6).fill('running')))]);

/** The events of the Deployment bank/api, four of them and not in order of time. */
export const EVENTS = [
  ['Pulled', '2026-01-02T10:02:00Z'],
  ['Scheduled', '2026-01-02T10:00:00Z'],
  ['BackOff', '2026-01-02T10:03:00Z'],
  ['ScalingReplicaSet', '2026-01-02T10:01:00Z'],
].map(([reason, lastTimestamp]) => ({ type: 'Normal', reason, lastTimestamp, involvedObject: { kind: 'Deployment', namespace: 'bank', name: 'api' } }));

export const METRICS = [0, 1, 2].map((i) => ({
  metadata: { namespace: 'bank', name: `api-1-${i}` },
  containers: [{ usage: { cpu: '50m', memory: '64Mi' } }],
}));
