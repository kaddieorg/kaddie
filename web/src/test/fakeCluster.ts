/* A small in-memory Kubernetes API as kaddie-ui's proxy serves it, with just what the Cluster page reads, so a
   test goes the whole way: discovery, lists, parsing, model. The objects are testCluster.ts. Test code only. */
import { ApiClient, type FetchFn } from '../api/client';
import { clusterApi } from '../api/cluster';
import { k8sApi } from '../api/k8s';
import { resourcesApi } from '../api/resources';
import { TokenStore } from '../auth/tokens';
import { createClusterStore, type ClusterSnapshot, type ClusterStore } from '../cluster/store';
import { EVENTS, large, METRICS, SMALL, type Obj, type Objects } from './testCluster';

/** What a test can change about the cluster, at the start or later through `state.cluster`. */
export interface FakeControl {
  /** The cluster of 200 namespaces. */
  many?: boolean;
  /** 403 for every list of these, by `resource.group`. */
  forbid?: string[];
  /** 403 for lists of these in these namespaces, and across the cluster. */
  forbidIn?: Record<string, string[]>;
  /** 500 for every list of these. */
  fail?: string[];
  /** 403 for every list across the cluster: only namespace by namespace. */
  noClusterWide?: boolean;
  /** 403 for the list of namespaces. */
  noNamespaceList?: boolean;
  /** No metrics server. */
  noMetrics?: boolean;
}

export interface FakeRequest {
  path: string;
  query: URLSearchParams;
  accept: string;
}

interface State {
  cluster: FakeControl;
  secretReads: number;
}

/* [group, resource, kind, namespaced, shortNames] */
const TYPES: readonly (readonly [string, string, string, boolean, string[]])[] = [
  ['', 'configmaps', 'ConfigMap', true, ['cm']],
  ['', 'nodes', 'Node', false, ['no']],
  ['', 'persistentvolumeclaims', 'PersistentVolumeClaim', true, ['pvc']],
  ['', 'persistentvolumes', 'PersistentVolume', false, ['pv']],
  ['', 'pods', 'Pod', true, ['po']],
  ['', 'secrets', 'Secret', true, []],
  ['', 'serviceaccounts', 'ServiceAccount', true, ['sa']],
  ['', 'services', 'Service', true, ['svc']],
  ['apps', 'deployments', 'Deployment', true, ['deploy']],
  ['apps', 'replicasets', 'ReplicaSet', true, ['rs']],
  ['networking.k8s.io', 'ingresses', 'Ingress', true, ['ing']],
  ['rbac.authorization.k8s.io', 'rolebindings', 'RoleBinding', true, []],
  ['rbac.authorization.k8s.io', 'roles', 'Role', true, []],
  ['storage.k8s.io', 'storageclasses', 'StorageClass', false, ['sc']],
  ['metrics.k8s.io', 'pods', 'PodMetrics', true, []],
];
const version = (group: string) => (group === 'metrics.k8s.io' ? 'v1beta1' : 'v1');

interface Answer {
  status?: number;
  body: unknown;
}

const failure = (status: number, reason: string, message: string): Answer => ({
  status,
  body: { kind: 'Status', apiVersion: 'v1', status: 'Failure', code: status, reason, message },
});
const forbidden = (resource: string, group: string, namespace: string) =>
  failure(403, 'Forbidden', `User "test" cannot list resource "${resource}" in API group "${group}"${namespace ? ` in the namespace "${namespace}"` : ''}`);

function discovery(control: FakeControl, path: readonly string[]): Answer {
  const types = TYPES.filter(([group]) => !(control.noMetrics && group === 'metrics.k8s.io'));
  if (path.join('/') === 'apis') {
    const groups = [...new Set(types.map(([group]) => group).filter(Boolean))];
    return { body: { groups: groups.map((name) => ({ name, preferredVersion: { version: version(name) } })) } };
  }
  const group = path[0] === 'apis' ? path[1] : '';
  const resources = types
    .filter(([g]) => g === group)
    .map(([, name, kind, namespaced, shortNames]) => ({ name, kind, namespaced, shortNames, verbs: ['get', 'list'] }));
  return { body: { resources } };
}

type Container = { image: string };
type PodStatus = { phase: string; containerStatuses?: { ready: boolean; restartCount: number; state: Record<string, { reason?: string }> }[] };

/** The columns `kubectl get` prints, which the API server sends as a Table. */
const PRINTED: Record<string, readonly [columns: string[], cells: (o: Obj) => unknown[]]> = {
  pods: [
    ['Name', 'Ready', 'Status', 'Restarts', 'IP', 'Node'],
    (o) => {
      const spec = o.spec as { containers: Container[]; nodeName?: string };
      const status = o.status as PodStatus;
      const [first] = status.containerStatuses ?? [];
      const reason = first && (first.state.waiting ?? first.state.terminated)?.reason;
      const ready = `${first?.ready ? 1 : 0}/${spec.containers.length}`;
      return [o.metadata.name, ready, reason ?? status.phase, first?.restartCount ?? 0, '<none>', spec.nodeName ?? '<none>'];
    },
  ],
  replicasets: [
    ['Name', 'Desired', 'Ready', 'Images'],
    (o) => {
      const spec = o.spec as { replicas: number; template: { spec: { containers: Container[] } } };
      const status = o.status as { readyReplicas: number };
      return [o.metadata.name, spec.replicas, status.readyReplicas, spec.template.spec.containers.map((c) => c.image).join(',')];
    },
  ],
};

function list(items: readonly Obj[], resource: string, query: URLSearchParams, accept: string): Answer {
  const from = Number(query.get('continue') ?? 0);
  const to = from + Number(query.get('limit') ?? items.length);
  const page = items.slice(from, to);
  const metadata = { resourceVersion: '900', continue: to < items.length ? String(to) : undefined };
  if (accept.includes('as=PartialObjectMetadataList')) {
    return { body: { kind: 'PartialObjectMetadataList', metadata, items: page.map((o) => ({ metadata: o.metadata })) } };
  }
  const printed = PRINTED[resource];
  if (accept.includes('as=Table') && printed) {
    const [columns, cells] = printed;
    const rows = page.map((o) => ({ cells: cells(o), object: { metadata: o.metadata } }));
    return { body: { kind: 'Table', metadata, columnDefinitions: columns.map((name) => ({ name })), rows } };
  }
  return { body: { kind: 'List', metadata, items: page } };
}

let largeObjects: Objects | undefined;

function answer(state: State, url: URL, accept: string): Answer {
  const control = state.cluster;
  const path = url.pathname.replace('/api/k8s/', '').split('/');
  const group = path[0] === 'apis' ? (path[1] ?? '') : '';
  const rest = path.slice(path[0] === 'apis' ? 3 : 2);
  if (!rest.length) return discovery(control, path);
  const inNamespace = rest[0] === 'namespaces' && rest.length > 1;
  const namespace = inNamespace ? rest[1]! : '';
  const [resource = '', name] = inNamespace ? rest.slice(2) : rest;

  if (resource === 'secrets') {
    state.secretReads += 1;
    return failure(403, 'Forbidden', 'secrets are never forwarded');
  }
  const objects = control.many ? (largeObjects ??= large()) : SMALL;
  if (resource === 'namespaces') {
    if (control.noNamespaceList) return forbidden(resource, '', '');
    const names = new Set(Object.values(objects).flatMap((items) => items.flatMap((o) => o.metadata.namespace ?? [])));
    return { body: { items: [...names].map((n) => ({ metadata: { name: n } })) } };
  }
  const inScope = (items: readonly Obj[]) => items.filter((o) => !namespace || o.metadata.namespace === namespace);
  if (group === 'metrics.k8s.io') {
    return control.noMetrics ? failure(404, 'NotFound', 'no metrics server') : { body: { items: inScope(METRICS) } };
  }
  if (resource === 'events') {
    const selector = url.searchParams.get('fieldSelector');
    const about = EVENTS.filter((e) => selector === `involvedObject.name=${e.involvedObject.name},involvedObject.kind=${e.involvedObject.kind}`);
    return { body: { items: about.filter((e) => e.involvedObject.namespace === namespace) } };
  }
  const id = group ? `${resource}.${group}` : resource;
  const items = inScope(objects[id] ?? []);
  if (name) {
    const found = items.find((o) => o.metadata.name === name);
    return found ? { body: found } : failure(404, 'NotFound', `no ${id} ${name}`);
  }
  const refusedIn = control.forbidIn?.[id];
  if (control.forbid?.includes(id) || (namespace ? refusedIn?.includes(namespace) : control.noClusterWide || refusedIn)) {
    return forbidden(resource, group, namespace);
  }
  if (control.fail?.includes(id)) return failure(500, 'InternalError', 'the request timed out');
  return list(items, resource, url.searchParams, accept);
}

export function fakeCluster(control: FakeControl = {}) {
  const state: State = { cluster: { ...control }, secretReads: 0 };
  const requests: FakeRequest[] = [];
  const fetchFn: FetchFn = async (input, init) => {
    const url = new URL(input, 'http://localhost');
    const accept = new Headers(init?.headers).get('accept') ?? '';
    requests.push({ path: url.pathname, query: url.searchParams, accept });
    const { status = 200, body } = answer(state, url, accept);
    return new Response(JSON.stringify(body), { status });
  };
  const tokens = new TokenStore(null);
  tokens.set({ idToken: 'test', expiresAtMs: Date.now() + 86_400_000 });
  const api = new ApiClient(tokens, fetchFn);
  const k8s = k8sApi(api);
  const store = createClusterStore({
    cluster: clusterApi(api),
    resources: resourcesApi(api, k8s),
    namespaces: (signal) => k8s.listNamespaces(signal),
    pollMs: () => 30_000,
  });
  return { store, requests, state };
}

/** The first whole answer. The store is left subscribed until `stop`. */
export function firstRead(store: ClusterStore): Promise<{ value: ClusterSnapshot; stop: () => void }> {
  return new Promise((resolve, reject) => {
    let done = false;
    let stop = () => undefined as void;
    const check = () => {
      const s = store.resource.get();
      if (done || (!s.error && s.value?.phase !== 'ready')) return;
      done = true;
      queueMicrotask(() => (s.error ? reject(s.error) : resolve({ value: s.value!, stop })));
    };
    stop = store.resource.subscribe(check);
    check();
  });
}
