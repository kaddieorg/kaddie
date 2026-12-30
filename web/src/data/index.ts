import type { ClusterApi } from '../api/cluster';
import type { Obj } from '../api/decode';
import { ApiError } from '../api/errors';
import type { EventsApi, WarningEvent } from '../api/events';
import type { ExecApi, Preview, ProposalView } from '../api/exec';
import type { DeploymentItem, K8sApi, LiveProposal, QuotaItem, RbacRule, Repository, SreConfig, TriggerItem } from '../api/k8s';
import type { RepositoriesApi, RepositoriesHealth } from '../api/repositories';
import type { KubeObject, ResourceAddress, ResourcesApi, ResourceType } from '../api/resources';
import type { SessionsApi } from '../api/sessions';
import type { ToolCatalog, ToolsApi } from '../api/tools';
import type { PublicConfig, SessionSummary, TriggerInstance } from '../api/types';
import type { AuthController } from '../auth/controller';
import { holdNames } from '../cluster/find';
import { createClusterStore, type ClusterStore } from '../cluster/store';
import { kindLookup, type KindOf } from '../sessions/changeWords';
import type { LiveRead } from '../sessions/fields';
import type { ListFilter } from '../sessions/list';
import { isFollowed, syncedOf, type Synced } from '../sessions/merged';
import { Resource, resourceFamily } from '../state/resource';
import type { LanguageModel } from './languageModel';
import { markOf, type Mark } from './ownership';
import { SessionList } from './sessionList';

/* Everything the app reads from the server, each read once and shared by every page that shows it. A page never
   fetches on its own: it subscribes to one of these, so two regions that show the same thing make one call, and a
   refresh updates both. */

/** SREConfig spec.mode. A cluster with no SREConfig is treated as Halted (pkg/killswitch). */
export type RunMode = 'Enabled' | 'ExecutionPaused' | 'Halted';

export interface RunState {
  mode: RunMode;
  /** SREConfig/default does not exist, as in a new install. `mode` is then Halted. */
  missing: boolean;
  reason: string;
  changedBy: string;
  triggersPaused: boolean;
  repositories: Repository[];
  /** Who deploys the SREConfig from git. Null when nothing does. */
  mark: Mark | null;
  /** metadata.resourceVersion, to write back against. Empty when the object does not exist. */
  resourceVersion: string;
}

export function runStateOf(cfg: SreConfig | null): RunState {
  const mode = cfg?.spec?.mode;
  return {
    mode: mode === 'Enabled' || mode === 'ExecutionPaused' ? mode : 'Halted',
    missing: cfg === null,
    reason: cfg?.spec?.reason ?? '',
    changedBy: cfg?.spec?.changedBy ?? '',
    triggersPaused: cfg?.spec?.triggersPaused === true,
    repositories: cfg?.spec?.repositories ?? [],
    mark: cfg && markOf(cfg, { group: 'kaddie.org', kind: 'SREConfig' }),
    resourceVersion: cfg?.metadata?.resourceVersion ?? '',
  };
}

export interface Data {
  config: Resource<PublicConfig>;
  runState: Resource<RunState>;
  namespaces: Resource<string[]>;
  /** Milliseconds between polls: inboxRefreshSeconds from /api/config, 30 s until that is read. */
  pollMs: () => number;
  sessionList: (filter: ListFilter, me: string) => SessionList;
  proposals: Resource<ProposalView[]>;
  proposal: (name: string) => Resource<ProposalView | null>;
  preview: (name: string, resourceVersion: string) => Resource<Preview>;
  /** What the cluster holds of a merged change. It is compared again until that settles or the change is too old to follow. */
  merged: (proposal: LiveProposal) => Resource<Synced>;
  liveObject: (address: ResourceAddress, version: string) => Resource<LiveRead>;
  workload: (address: ResourceAddress) => Resource<KubeObject | null>;
  kinds: Resource<KindOf>;
  apiTypes: Resource<Discovery>;
  readRole: Resource<ReadRole | null>;
  systemConfig: (name: string) => Resource<SystemConfig | null>;
  proposalQuota: Resource<QuotaItem | null>;
  toolCatalog: Resource<ToolCatalog>;
  repositoriesHealth: Resource<RepositoriesHealth>;
  events: Resource<Events>;
  triggers: Resource<TriggerItem[]>;
  shadowInstances: (trigger: string) => Resource<TriggerInstance[]>;
  triggerInstances: (trigger: string) => Resource<TriggerInstance[]>;
  systemParts: Resource<DeploymentItem[]>;
  languageModel: Resource<LanguageModel | null>;
  sessionSummary: (id: string) => Resource<SessionSummary | null>;
  cluster: ClusterStore;
}

/** The ClusterRole kaddie-agent-read. */
export interface ReadRole {
  rules: RbacRule[];
  /** Who deploys it from git. Null when nothing does. */
  mark: Mark | null;
}

/** One of Kaddie's ConfigMaps. */
export interface SystemConfig {
  /** Its config.yaml. */
  values: Obj;
  /** Who deploys it from git. Null when nothing does. */
  mark: Mark | null;
}

export type Events = { state: 'read'; warnings: WarningEvent[] } | { state: 'absent' };

export interface Discovery {
  types: ResourceType[];
  failed: string[];
}

/** A read of something that may not be there: 404 is an answer, not a failure. */
const orNull = (e: unknown): null => {
  if (e instanceof ApiError && e.status === 404) return null;
  throw e;
};

/** How often a workload that is rolling out is read again. */
const ROLLOUT_POLL_MS = 2000;

export interface Rollout {
  updated: number;
  wanted: number;
}

/**
 * Null once every pod runs the newest template. A Deployment's or StatefulSet's `wanted` is not status.replicas, which
 * counts old and new pods together while rolling.
 */
export function rolloutOf(o: KubeObject | null | undefined): Rollout | null {
  if (!o) return null;
  const status = o.status ?? {};
  const n = (v: unknown) => (typeof v === 'number' ? v : 0);
  const daemon = o.kind === 'DaemonSet';
  const wanted = daemon ? n(status.desiredNumberScheduled) : n(o.spec?.replicas ?? 1);
  const updated = n(daemon ? status.updatedNumberScheduled : status.updatedReplicas);
  const available = n(daemon ? status.numberAvailable : status.availableReplicas);
  const seen = n(status.observedGeneration) >= n((o.metadata as { generation?: number } | undefined)?.generation);
  return seen && updated >= wanted && available >= wanted ? null : { updated: Math.min(updated, wanted), wanted };
}

async function every<T>(page: (token: string | undefined) => Promise<{ items?: T[]; continue?: string }>): Promise<T[]> {
  const out: T[] = [];
  let token: string | undefined;
  do {
    const p = await page(token);
    out.push(...(p.items ?? []));
    token = p.continue || undefined;
  } while (token);
  return out;
}

export interface DataDeps {
  auth: AuthController;
  k8s: K8sApi;
  exec: ExecApi;
  sessions: SessionsApi;
  resources: ResourcesApi;
  events: EventsApi;
  cluster: ClusterApi;
  tools: ToolsApi;
  repositories: RepositoriesApi;
}

export function createData(deps: DataDeps): Data {
  const config = new Resource<PublicConfig>(() => deps.auth.loadConfig());
  const pollMs = () => Math.max(5, config.get().value?.inboxRefreshSeconds ?? 30) * 1000;
  const runState = new Resource<RunState>((signal) => deps.k8s.getSreConfig(signal).catch(orNull).then(runStateOf), { pollMs });
  const namespaces = new Resource<string[]>((signal) => deps.k8s.listNamespaces(signal), { pollMs });

  const lists = new Map<string, SessionList>();
  const sessionList = (filter: ListFilter, me: string) => {
    const key = `${filter}\n${me}`;
    let list = lists.get(key);
    if (!list) lists.set(key, (list = new SessionList(deps.sessions, filter, me, pollMs)));
    return list;
  };

  const proposals = new Resource<ProposalView[]>(
    (signal) => every((continueToken) => deps.exec.listProposals({ signal, ...(continueToken ? { continueToken } : {}) })),
    { pollMs },
  );
  const proposal = resourceFamily(
    (name: string) =>
      new Resource<ProposalView | null>(
        (signal) =>
          deps.exec.getProposal(name, signal).catch((e: unknown) => {
            if (e instanceof ApiError && e.status === 404) return null;
            throw e;
          }),
        { pollMs },
      ),
  );
  const previews = resourceFamily((key: string) => {
    const name = key.slice(0, key.indexOf('\n'));
    return new Resource<Preview>((signal) => deps.exec.preview(name, signal), { keep: true });
  });
  const merges = resourceFamily((key: string) => {
    const [name = '', approvedAt] = key.split('\n');
    const r: Resource<Synced> = new Resource<Synced>((signal) => deps.exec.preview(name, signal).then(syncedOf), {
      pollMs: () => (r.get().value?.settled || !isFollowed(approvedAt, Date.now()) ? 0 : pollMs()),
    });
    return r;
  });

  const addresses = new Map<string, ResourceAddress>();
  const objects = resourceFamily((key: string) => {
    const address = addresses.get(key)!;
    return new Resource<LiveRead>(
      (signal) =>
        deps.resources.get(address, signal).then(
          (object): LiveRead => ({ state: 'read', object }),
          (e: unknown): LiveRead => ({ state: e instanceof ApiError && e.status === 404 ? 'absent' : 'unreadable' }),
        ),
      { keep: true },
    );
  });
  const liveObject = (address: ResourceAddress, version: string) => {
    const key = `${version}\n${JSON.stringify(address)}`;
    addresses.set(key, address);
    return objects(key);
  };

  const workloads = resourceFamily((key: string) => {
    const address = addresses.get(key)!;
    const r: Resource<KubeObject | null> = new Resource<KubeObject | null>(
      (signal) => deps.resources.get(address, signal).catch(() => null),
      { pollMs: () => (rolloutOf(r.get().value) ? ROLLOUT_POLL_MS : 0) },
    );
    return r;
  });
  const workload = (address: ResourceAddress) => {
    const key = JSON.stringify(address);
    addresses.set(key, address);
    return workloads(key);
  };

  const apiTypes = new Resource<Discovery>(async (signal) => {
    const failed: string[] = [];
    const types = await deps.resources.types(signal, (group) => failed.push(group));
    return { types, failed: failed.sort() };
  });
  const kinds = new Resource<KindOf>(
    async (signal) => {
      await apiTypes.answered(signal);
      const { value, error } = apiTypes.get();
      if (value) return kindLookup(value.types);
      throw error;
    },
    { keep: true },
  );
  const readRole = new Resource<ReadRole | null>(
    (signal) =>
      deps.k8s
        .getAgentReadRole(signal)
        .then((role) => ({ rules: role.rules ?? [], mark: markOf(role, { group: 'rbac.authorization.k8s.io', kind: 'ClusterRole' }) }), orNull),
    { pollMs },
  );
  const systemConfig = resourceFamily(
    (name: string) =>
      new Resource<SystemConfig | null>(
        (signal) =>
          deps.k8s
            .getSystemConfigMap(name, signal)
            .then(async (map) => ({ values: (await import('./configYaml')).configOf(map, name), mark: markOf(map, { group: '', kind: 'ConfigMap' }) }), orNull),
        { pollMs },
      ),
  );
  const proposalQuota = new Resource<QuotaItem | null>(
    (signal) => deps.k8s.listSystemQuotas(signal).then((l) => l.items?.find((q) => q.metadata.name === 'kaddie-proposals') ?? null),
    { pollMs },
  );
  const toolCatalog = new Resource<ToolCatalog>((signal) => deps.tools.catalog(signal), { pollMs });
  const repositoriesHealth = new Resource<RepositoriesHealth>((signal) => deps.repositories.health(signal), { pollMs });

  const events = new Resource<Events>(
    (signal) =>
      deps.events.list(signal).then(
        (warnings): Events => ({ state: 'read', warnings }),
        (e: unknown): Events => {
          if (e instanceof ApiError && e.status === 404) return { state: 'absent' };
          throw e;
        },
      ),
    { pollMs },
  );
  const triggers = new Resource<TriggerItem[]>((signal) => deps.k8s.listTriggers(signal).then((l) => l.items ?? []), { pollMs });
  const instancesOf = (mode: 'Shadow' | undefined) =>
    resourceFamily(
      (name: string) =>
        new Resource<TriggerInstance[]>(
          (signal) =>
            every(async (pageToken) => {
              const page = await deps.sessions.triggerInstances(name, { ...(mode ? { mode } : {}), ...(pageToken ? { pageToken } : {}) }, signal);
              return { items: page.instances, ...(page.nextPageToken ? { continue: page.nextPageToken } : {}) };
            }),
          { pollMs },
        ),
    );
  const shadowInstances = instancesOf('Shadow');
  const triggerInstances = instancesOf(undefined);
  const systemParts = new Resource<DeploymentItem[]>((signal) => deps.k8s.listSystemDeployments(signal).then((l) => l.items ?? []), { pollMs });
  const languageModel = new Resource<LanguageModel | null>(
    (signal) =>
      deps.k8s.getSystemConfigMap('kaddie-agent', signal).then(
        async (map) => (await import('./languageModel')).languageModelOf(map),
        (e: unknown) => {
          if (e instanceof ApiError && e.status === 404) return null;
          throw e;
        },
      ),
    { pollMs },
  );
  const sessionSummary = resourceFamily((id: string) => {
    const r: Resource<SessionSummary | null> = new Resource<SessionSummary | null>(
      (signal) =>
        deps.sessions.get(id, 0, 1, signal).then(
          (s) => s.summary,
          (e: unknown) => {
            if (e instanceof ApiError && (e.status === 404 || e.status === 403)) return null;
            throw e;
          },
        ),
      // A read that failed for another reason is tried again with the next poll.
      { keep: true, pollMs: () => (r.get().error ? pollMs() : 0) },
    );
    return r;
  });

  const cluster = createClusterStore({
    cluster: deps.cluster,
    resources: deps.resources,
    /* The list the namespace picker shows, so the two make one call. */
    namespaces: async (signal) => {
      await namespaces.answered(signal);
      signal.throwIfAborted();
      const { value, error } = namespaces.get();
      if (error) throw error;
      return value ?? [];
    },
    pollMs,
  });
  holdNames(() => {
    const held = cluster.resource.get().value;
    if (!held) cluster.prime();
    return held ? { namespaces: held.namespaces, model: held.model } : null;
  });

  return {
    cluster,
    config,
    runState,
    namespaces,
    pollMs,
    sessionList,
    proposals,
    proposal,
    preview: (name, resourceVersion) => previews(`${name}\n${resourceVersion}`),
    merged: ({ metadata, status }) => merges(`${metadata.name}\n${status?.approval?.actedAt ?? ''}`),
    liveObject,
    workload,
    kinds,
    apiTypes,
    readRole,
    systemConfig,
    proposalQuota,
    toolCatalog,
    repositoriesHealth,
    events,
    triggers,
    shadowInstances,
    triggerInstances,
    systemParts,
    languageModel,
    sessionSummary,
  };
}
