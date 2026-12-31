import type { ApiClient } from './client';
import { ApiError } from './errors';
import type { K8sApi } from './k8s';

/** One segment of a path. The browser would resolve "." and ".." to another path of the API, so neither is sent. */
function seg(name: string): string {
  if (name === '.' || name === '..') throw new ApiError(400, 'BadRequest', `“${name}” names no object`);
  return encodeURIComponent(name);
}

/** A reference the viewer may or may not be able to read; the graph says which. */
export type NodeState = 'ok' | 'no-access' | 'not-found';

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
  /** shortNames[] of discovery, as written. */
  shortNames: string[];
  /** Whether the type serves the verb list. */
  listable: boolean;
  preferred: boolean;
}

export const resourcesApi = (api: ApiClient, k8s: K8sApi) => ({
  graph: async (a: ResourceAddress, signal?: AbortSignal) =>
    api.get<DependentsGraph>(
      `/api/resources/${seg(a.group || 'core')}/${seg(a.version)}/${seg(a.resource)}/${seg(a.namespace || '_')}/${seg(a.name)}/graph`,
      signal ? { signal } : {},
    ),

  /** The viewer's own, unredacted read of the object. Never of a Secret: kaddie-ui does not forward one. */
  get: async (a: ResourceAddress, signal?: AbortSignal): Promise<KubeObject> => {
    if (a.group === '' && a.resource === 'secrets') throw new ApiError(403, 'Forbidden', 'secrets are never read');
    return api.get<KubeObject>(objectApiPath(a), signal ? { signal } : {});
  },

  /**
   * Events of the object, one page. A cluster-scoped object's events live in the default namespace and a
   * Namespace's in itself, so no call ever lists events across namespaces.
   */
  events: async (a: ResourceAddress, kind: string, opts: { continueToken?: string; limit?: number } = {}, signal?: AbortSignal) => {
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
  logs: async (a: ResourceAddress, o: LogOptions, signal?: AbortSignal) =>
    api.text(`${objectApiPath({ ...a, group: '', version: 'v1', resource: 'pods' })}/log`, {
      query: {
        container: o.container,
        tailLines: clampTail(o.tailLines),
        previous: o.previous ? 'true' : undefined,
        follow: o.follow ? 'true' : undefined,
      },
      ...(signal ? { signal } : {}),
    }),

  /**
   * Every kind the cluster serves, resolved through discovery. A group that cannot be read is left out
   * and named to `failed`.
   */
  types: async (signal?: AbortSignal, failed?: (group: string) => void): Promise<ResourceType[]> => {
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
          shortNames: r.shortNames ?? [],
          listable: r.verbs?.includes('list') === true,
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
            () => void failed?.(g.name),
          ),
        ];
      }),
    );
    return out;
  },
});
export type ResourcesApi = ReturnType<typeof resourcesApi>;
