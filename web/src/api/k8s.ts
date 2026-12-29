import type { ApiClient } from './client';
import { ApiError } from './errors';

const seg = encodeURIComponent;

const KADDIE_GROUP = 'kaddie.org';
const KADDIE_VERSION = 'v1alpha1';
const SYSTEM_NAMESPACE = 'kaddie-system';

/** What kaddie-git-adapter rendered for a Git proposal (pkg/apis/v1alpha1 RenderStatus). */
export interface RenderStatus {
  phase?: string;
  reason?: string;
  headTreeSHA?: string;
  renderedAt?: string;
  deployPaths?: RenderedDeployPath[];
  requests?: unknown[];
}

export interface RenderedDeployPath {
  name?: string;
  tool?: string;
  /** The namespace for rendered objects that have none. */
  namespace?: string;
  /** False when the deploy path is Unrenderable. */
  rendered?: boolean;
  reason?: string;
  /** Which of the render's requests came from this deploy path. */
  requestIndexes?: number[];
}

/** An operator's decision on a Git proposal (pkg/apis/v1alpha1 ApprovalStatus). */
export interface ApprovalStatus {
  phase: string;
  actedBy: string;
  actedAt?: string;
  headTreeSHA?: string;
}

/** The pull request kaddie-git-adapter opened (pkg/apis/v1alpha1 PRStatus). */
export interface PRStatus {
  state?: string;
  url?: string;
  number?: number;
  branch?: string;
  headSHA?: string;
  closedReason?: string;
  mergeCommitSHA?: string;
  mergedBy?: string;
  approvedBy?: string[];
  deployPaths?: { name?: string; namespace?: string }[];
}

export interface LiveProposal {
  metadata: { name: string; uid: string; resourceVersion?: string; creationTimestamp?: string };
  spec: {
    type?: string;
    api?: { requests?: unknown[] };
    git?: { repository?: string; baseSHA?: string; edits?: unknown[] };
    justification?: string;
    riskExplanation?: string;
    evidence?: unknown[];
    sessionId?: string;
    runId?: string;
  };
  status?: {
    execution?: { phase?: string; actedBy?: string; actedAt?: string; results?: unknown[] };
    render?: RenderStatus;
    approval?: ApprovalStatus;
    pr?: PRStatus;
    pushFailure?: { reason?: string; details?: { edit?: number; check?: string }[]; at?: string };
  };
}

/** A path in a repository deployed to this cluster (pkg/apis/v1alpha1 DeployPath). */
export interface DeployPath {
  name: string;
  path: string;
  tool?: string;
  namespace?: string;
  /** Passed to the tool one by one, never through a shell. */
  extraArgs?: string[];
}

/** One registered git repository (pkg/apis/v1alpha1 Repository), as far as the UI shows it. */
export interface Repository {
  name: string;
  url?: string;
  targetBranch: string;
  deployPaths?: DeployPath[];
}

export interface SreConfig {
  metadata?: { name?: string; resourceVersion?: string };
  spec?: {
    mode?: string;
    reason?: string;
    changedBy?: string;
    triggersPaused?: boolean;
    repositories?: Repository[];
  };
}

export interface ProposalList {
  items: LiveProposal[];
  metadata?: { continue?: string };
}

export interface TriggerCondition {
  type?: string;
  status?: string;
  reason?: string;
  message?: string;
}

export interface TriggerSpec {
  mode?: string;
  watch?: { apiVersion?: string; resource?: string; when?: string; for?: string; subject?: string; namespaceSelector?: unknown };
  schedule?: { cron?: string; timezone?: string };
  webhook?: { path?: string; auth?: { type?: string; secretName?: string }; when?: string; subject?: string; expireAfter?: string };
  session?: { goal?: string; resume?: string };
  controls?: { cooldown?: string };
}

export interface TriggerItem {
  apiVersion?: string;
  kind?: string;
  metadata: { name: string; resourceVersion?: string; managedFields?: unknown } & Record<string, unknown>;
  spec?: TriggerSpec;
  status?: {
    lastFired?: string;
    instances?: number;
    firingInstances?: number;
    firedToday?: number;
    suppressedToday?: Record<string, number>;
    conditions?: TriggerCondition[];
  };
}

export interface DeploymentItem {
  metadata: { name: string };
  spec?: { replicas?: number };
  status?: { readyReplicas?: number; availableReplicas?: number };
}

export interface ConfigMapItem {
  metadata?: { name?: string };
  data?: Record<string, string>;
}

export interface QuotaItem {
  metadata: { name: string };
  status?: { hard?: Record<string, string>; used?: Record<string, string> };
}

export interface RbacRule {
  apiGroups?: string[];
  resources?: string[];
  verbs?: string[];
  resourceNames?: string[];
  nonResourceURLs?: string[];
}

export interface ClusterRole {
  apiVersion?: string;
  kind?: string;
  metadata: { name: string; resourceVersion?: string; managedFields?: unknown } & Record<string, unknown>;
  rules?: RbacRule[];
  aggregationRule?: unknown;
}

export interface ApiResourceList {
  groupVersion?: string;
  resources?: { name: string; kind?: string; singularName?: string; shortNames?: string[]; verbs?: string[]; namespaced?: boolean }[];
}

export interface ApiGroupList {
  groups?: { name: string; preferredVersion?: { groupVersion: string; version: string }; versions?: { version: string }[] }[];
}

export const AGENT_READ_ROLE = 'kaddie-agent-read';
export const AGENT_READ_ROLE_PATH = `/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/${AGENT_READ_ROLE}`;

const MERGE_PATCH = 'application/merge-patch+json';
const TRIGGERS_PATH = `/api/k8s/apis/${KADDIE_GROUP}/${KADDIE_VERSION}/sretriggers`;
const SRECONFIG_PATH = `/api/k8s/apis/${KADDIE_GROUP}/${KADDIE_VERSION}/sreconfigs/default`;

export interface AccessCheck {
  verb: string;
  group?: string;
  resource: string;
  subresource?: string;
  namespace?: string;
  name?: string;
}

export const k8sApi = (api: ApiClient) => ({
  getProposal: (name: string, signal?: AbortSignal) =>
    api.get<LiveProposal>(
      `/api/k8s/apis/${KADDIE_GROUP}/${KADDIE_VERSION}/namespaces/${SYSTEM_NAMESPACE}/sreproposals/${seg(name)}`,
      signal ? { signal } : {},
    ),

  listProposals: (opts: { limit?: number; continueToken?: string; signal?: AbortSignal } = {}) =>
    api.get<ProposalList>(`/api/k8s/apis/${KADDIE_GROUP}/${KADDIE_VERSION}/namespaces/${SYSTEM_NAMESPACE}/sreproposals`, {
      query: { limit: opts.limit ?? 100, continue: opts.continueToken },
      ...(opts.signal ? { signal: opts.signal } : {}),
    }),

  getSreConfig: (signal?: AbortSignal) => api.get<SreConfig>(SRECONFIG_PATH, signal ? { signal } : {}),

  patchSreConfig: (patch: unknown, opts: { dryRun?: boolean } = {}) =>
    api.patch<SreConfig>(SRECONFIG_PATH, patch, MERGE_PATCH, opts.dryRun ? { query: { dryRun: 'All' } } : {}),

  listTriggers: (signal?: AbortSignal) =>
    api.get<{ items: TriggerItem[] }>(`/api/k8s/apis/${KADDIE_GROUP}/${KADDIE_VERSION}/sretriggers`, {
      query: { limit: 500 },
      ...(signal ? { signal } : {}),
    }),

  getTrigger: (name: string, signal?: AbortSignal) => api.get<TriggerItem>(`${TRIGGERS_PATH}/${seg(name)}`, signal ? { signal } : {}),

  patchTriggerMode: (name: string, mode: 'Shadow' | 'Active') =>
    api.patch<TriggerItem>(`${TRIGGERS_PATH}/${seg(name)}`, { spec: { mode } }, MERGE_PATCH),

  deleteTrigger: (name: string) => api.request<unknown>('DELETE', `${TRIGGERS_PATH}/${seg(name)}`),

  getSystemConfigMap: (name: string, signal?: AbortSignal) =>
    api.get<ConfigMapItem>(`/api/k8s/api/v1/namespaces/${SYSTEM_NAMESPACE}/configmaps/${seg(name)}`, signal ? { signal } : {}),

  putTrigger: (name: string, body: unknown, opts: { dryRun?: boolean } = {}) =>
    api.put<TriggerItem>(`${TRIGGERS_PATH}/${seg(name)}`, body, opts.dryRun ? { query: { dryRun: 'All' } } : {}),

  createTrigger: (body: unknown, opts: { dryRun?: boolean } = {}) =>
    api.post<TriggerItem>(TRIGGERS_PATH, body, opts.dryRun ? { query: { dryRun: 'All' } } : {}),

  listSystemDeployments: (signal?: AbortSignal) =>
    api.get<{ items: DeploymentItem[] }>(`/api/k8s/apis/apps/v1/namespaces/${SYSTEM_NAMESPACE}/deployments`, signal ? { signal } : {}),

  listSystemQuotas: (signal?: AbortSignal) =>
    api.get<{ items: QuotaItem[] }>(`/api/k8s/api/v1/namespaces/${SYSTEM_NAMESPACE}/resourcequotas`, signal ? { signal } : {}),

  getAgentReadRole: (signal?: AbortSignal) => api.get<ClusterRole>(AGENT_READ_ROLE_PATH, signal ? { signal } : {}),

  putAgentReadRole: (role: unknown) => api.put<ClusterRole>(AGENT_READ_ROLE_PATH, role),

  /** The names of every namespace the caller may list, A to Z. Needs list on namespaces across the cluster. */
  listNamespaces: async (signal?: AbortSignal): Promise<string[]> => {
    const names: string[] = [];
    let token: string | undefined;
    do {
      const page = await api.get<{ items?: { metadata?: { name?: string } }[]; metadata?: { continue?: string } }>('/api/k8s/api/v1/namespaces', {
        query: { limit: 500, continue: token },
        headers: { Accept: 'application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1,application/json' },
        ...(signal ? { signal } : {}),
      });
      for (const n of page.items ?? []) if (n.metadata?.name) names.push(n.metadata.name);
      token = page.metadata?.continue || undefined;
    } while (token);
    return names.sort();
  },

  coreResources: (signal?: AbortSignal) => api.get<ApiResourceList>('/api/k8s/api/v1', signal ? { signal } : {}),

  apiGroups: (signal?: AbortSignal) => api.get<ApiGroupList>('/api/k8s/apis', signal ? { signal } : {}),

  groupResources: (group: string, version: string, signal?: AbortSignal) =>
    api.get<ApiResourceList>(`/api/k8s/apis/${seg(group)}/${seg(version)}`, signal ? { signal } : {}),

  canI: async (c: AccessCheck, signal?: AbortSignal): Promise<boolean> => {
    const body = {
      apiVersion: 'authorization.k8s.io/v1',
      kind: 'SelfSubjectAccessReview',
      spec: {
        resourceAttributes: {
          verb: c.verb,
          group: c.group ?? '',
          resource: c.resource,
          ...(c.subresource ? { subresource: c.subresource } : {}),
          ...(c.namespace ? { namespace: c.namespace } : {}),
          ...(c.name ? { name: c.name } : {}),
        },
      },
    };
    const out = await api.post<{ status?: { allowed?: boolean } }>(
      '/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews',
      body,
      signal ? { signal } : {},
    );
    if (typeof out?.status?.allowed !== 'boolean') throw new ApiError(502, 'BadReview', 'the access review had no answer');
    return out.status.allowed;
  },
});
export type K8sApi = ReturnType<typeof k8sApi>;
