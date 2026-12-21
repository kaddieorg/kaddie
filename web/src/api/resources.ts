import type { ApiClient } from './client';
import type { K8sApi } from './k8s';

const seg = encodeURIComponent;

/** A reference the viewer may or may not be able to read; the graph says which. */
export type NodeState = 'ok' | 'noAccess' | 'notFound';

export interface ResourceAddress {
  /** The API group; empty for the core group. */
  group: string;
  version: string;
  resource: string;
  /** Empty for a cluster-scoped object. */
  namespace: string;
  name: string;
}

export interface GraphNode extends ResourceAddress {
  kind: string;
  state: NodeState;
}

export interface GraphGap {
  what: string;
  reason: string;
}

/** What kaddie-ui's graph endpoint returns (pkg/ui/graph). Every list is present, possibly empty. */
export interface DependentsGraph {
  root: GraphNode;
  owners: GraphNode[];
  controlled: GraphNode[];
  services: GraphNode[];
  podDisruptionBudgets: GraphNode[];
  horizontalPodAutoscalers: GraphNode[];
  gaps: GraphGap[];
}

export interface KubeObject {
  apiVersion?: string;
  kind?: string;
  metadata?: {
    name?: string;
    namespace?: string;
    uid?: string;
    labels?: Record<string, string>;
    creationTimestamp?: string;
    ownerReferences?: { kind?: string; name?: string; controller?: boolean }[];
    managedFields?: unknown[];
  } & Record<string, unknown>;
  spec?: Record<string, unknown>;
  status?: Record<string, unknown>;
}

export interface KubeEvent {
  metadata?: { name?: string; uid?: string };
  type?: string;
  reason?: string;
  message?: string;
  count?: number;
  firstTimestamp?: string;
  lastTimestamp?: string;
  eventTime?: string;
  reportingComponent?: string;
  source?: { component?: string };
}

export interface KubeList<T> {
  items?: T[];
  metadata?: { continue?: string };
}

/** Kubernetes accepts at most this many lines of a pod's log tail through kaddie-ui. */
export const MAX_TAIL_LINES = 1000;

export interface LogOptions {
  container?: string;
  tailLines: number;
  previous: boolean;
  follow: boolean;
}

export function clampTail(n: number): number {
  if (!Number.isFinite(n) || n < 1) return 1;
  return Math.min(Math.floor(n), MAX_TAIL_LINES);
}

/** The path under /api/k8s for one object, or for its collection when name is empty. */
export function objectApiPath(a: Omit<ResourceAddress, 'name'> & { name?: string }): string {
  const base = a.group === '' ? `/api/k8s/api/${seg(a.version)}` : `/api/k8s/apis/${seg(a.group)}/${seg(a.version)}`;
  const ns = a.namespace ? `/namespaces/${seg(a.namespace)}` : '';
  return `${base}${ns}/${seg(a.resource)}${a.name ? `/${seg(a.name)}` : ''}`;
}

export interface ResourceType {
  group: string;
  version: string;
  resource: string;
  kind: string;
  namespaced: boolean;
  names: string[];
  preferred: boolean;
}

const GROUP_ORDER = ['', 'apps', 'batch', 'autoscaling', 'policy', 'networking.k8s.io'];

export const groupRank = (g: string): number => {
  const i = GROUP_ORDER.indexOf(g);
  return i === -1 ? GROUP_ORDER.length : i;
};

export const resourcesApi = (api: ApiClient, k8s: K8sApi) => ({
  graph: (a: ResourceAddress, signal?: AbortSignal) =>
    api.get<DependentsGraph>(
      `/api/resources/${seg(a.group || 'core')}/${seg(a.version)}/${seg(a.resource)}/${seg(a.namespace || '_')}/${seg(a.name)}/graph`,
      signal ? { signal } : {},
    ),

  /** The viewer's own, unredacted read of the object. */
  get: (a: ResourceAddress, signal?: AbortSignal) => api.get<KubeObject>(objectApiPath(a), signal ? { signal } : {}),

  /**
   * Events of the object, one page. A cluster-scoped object's events live in the default namespace and a
   * Namespace's in itself, so no call ever lists events across namespaces.
   */
  events: (a: ResourceAddress, kind: string, opts: { continueToken?: string; limit?: number } = {}, signal?: AbortSignal) => {
    const namespace = a.namespace || (kind === 'Namespace' ? a.name : 'default');
    return api.get<KubeList<KubeEvent>>(objectApiPath({ group: '', version: 'v1', resource: 'events', namespace }), {
      query: {
        fieldSelector: `involvedObject.name=${a.name},involvedObject.kind=${kind}`,
        limit: opts.limit ?? 50,
        continue: opts.continueToken,
      },
      ...(signal ? { signal } : {}),
    });
  },

  /** The viewer's pods/log, as a stream the caller reads. tailLines is clamped to MAX_TAIL_LINES. */
  logs: (a: ResourceAddress, o: LogOptions, signal?: AbortSignal) =>
    api.text(`${objectApiPath({ ...a, group: '', version: 'v1', resource: 'pods' })}/log`, {
      query: {
        container: o.container,
        tailLines: clampTail(o.tailLines),
        previous: o.previous ? 'true' : undefined,
        follow: o.follow ? 'true' : undefined,
      },
      ...(signal ? { signal } : {}),
    }),

  /** Every kind the cluster serves, resolved through discovery. */
  types: async (signal?: AbortSignal): Promise<ResourceType[]> => {
    const out: ResourceType[] = [];
    const add = (group: string, version: string, preferred: boolean, list: Awaited<ReturnType<K8sApi['coreResources']>>) => {
      for (const r of list.resources ?? []) {
        if (r.name.includes('/') || !r.kind) continue;
        out.push({
          group,
          version,
          resource: r.name,
          kind: r.kind,
          namespaced: r.namespaced === true,
          names: [r.name, r.kind, r.singularName ?? '', ...(r.shortNames ?? [])].filter(Boolean).map((n) => n.toLowerCase()),
          preferred,
        });
      }
    };
    add('', 'v1', true, await k8s.coreResources(signal));
    const groups = await k8s.apiGroups(signal);
    await Promise.all(
      (groups.groups ?? []).flatMap((g) => {
        const pv = g.preferredVersion?.version ?? g.versions?.[0]?.version;
        if (!pv) return [];
        return [
          k8s.groupResources(g.name, pv, signal).then(
            (l) => add(g.name, pv, true, l),
            () => undefined,
          ),
        ];
      }),
    );
    return out.sort((a, b) => groupRank(a.group) - groupRank(b.group) || a.group.localeCompare(b.group) || a.resource.localeCompare(b.resource));
  },
});
export type ResourcesApi = ReturnType<typeof resourcesApi>;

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
  const t = types.find((x) => x.names.includes(q.kind));
  if (!t) return { ok: false, reason: `The cluster serves no kind called "${q.kind}".` };
  if (t.namespaced && q.namespace === '') return { ok: false, reason: `${t.kind} is namespaced: write "${q.kind} namespace/name".` };
  if (!t.namespaced && q.namespace !== '') return { ok: false, reason: `${t.kind} is cluster-scoped: write "${q.kind}/name".` };
  return { ok: true, target: { group: t.group, version: t.version, resource: t.resource, namespace: q.namespace, name: q.name } };
}

/** The version of a route that carried none ("_"): the preferred version of the group's resource. */
export function versionOf(types: ResourceType[], group: string, resource: string): string | null {
  return types.find((t) => t.group === group && t.resource === resource)?.version ?? null;
}
