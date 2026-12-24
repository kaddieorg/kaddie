import type { ApiClient } from './client';
import { ApiError, PermissionError } from './errors';
import type { LiveProposal } from './k8s';

export interface Finding {
  reason: string;
  request: number;
  field?: string;
  changed?: string;
  source?: 'Request' | 'Admission';
  explanation: string;
}

export interface Refusal {
  reason: string;
  explanation: string;
}

export interface FieldChange {
  path: string;
  before?: unknown;
  after?: unknown;
  admission: boolean;
}

export interface DryRun {
  ok: boolean;
  status?: number;
  reason?: string;
  message?: string;
  forbidden?: boolean;
}

export interface RequestPreview {
  index: number;
  resolved: boolean;
  namespaced?: boolean;
  dryRun: DryRun;
  diff: FieldChange[];
  findings: Finding[];
  likelyToFail: boolean;
  /** The ClusterRole kaddie-agent-read as the dry run leaves it; present only for a request that patches it. */
  role?: unknown;
  /** Why the diff names fields but holds no values: set for a request to a Secret, which kaddie-ui never reads. */
  valuesWithheld?: string;
}

export interface Preview {
  name: string;
  uid: string;
  resourceVersion: string;
  canAct: Refusal[];
  static: Finding[];
  requests: RequestPreview[];
  highRisk: boolean;
  reasons: Finding[];
  previewHash: string;
}

export interface ProposalView {
  proposal: LiveProposal;
  static: Finding[];
  renderFailed: boolean;
  highRisk: boolean;
  /** The type a read proposal asks the agent to read; absent for any other proposal. */
  readType?: ReadType;
}

export interface ReadType {
  group: string;
  resource: string;
}

export interface RoleProblem {
  /** Index of the failing rule; -1 is the role as a whole. */
  rule: number;
  problem: string;
}

export interface ScopePreview {
  dryRun: DryRun;
  diff: FieldChange[];
  problems: RoleProblem[];
  highRisk: boolean;
}

export interface ProposalPage {
  items: ProposalView[];
  continue?: string;
}

export interface ExecuteRequest {
  uid: string;
  resourceVersion: string;
  previewHash: string;
  confirmHighRisk: boolean;
}

export interface RequestResult {
  index: number;
  outcome: 'Succeeded' | 'Failed' | 'Skipped';
  message?: string;
}

export type ExecutePhase = 'Executed' | 'PartiallyExecuted' | 'Failed';

export type ExecuteResponse =
  | {
      result: 'Executed';
      phase: ExecutePhase;
      results: RequestResult[];
      statusRecorded?: boolean;
      statusError?: string;
    }
  | {
      result: 'Paused';
      /** The requests applied so far, all Succeeded. */
      results: RequestResult[];
      stoppedBefore: number;
      stopReason: string;
      statusRecorded?: boolean;
      statusError?: string;
    }
  | { result: 'Changed'; preview: Preview }
  | { result: 'Refused'; refusals: Refusal[] };

export type DismissResponse = { result: 'Dismissed' | 'Stopped' } | { result: 'Refused'; refusals: Refusal[] };

const seg = encodeURIComponent;

async function asViewer<T>(verb: 'get' | 'list', read: Promise<T>): Promise<T> {
  try {
    return await read;
  } catch (e) {
    if (e instanceof ApiError && e.status === 403 && e.code === 'Forbidden') {
      throw new PermissionError(e.message, verb, 'sreproposals.kaddie.org', 'kaddie-system');
    }
    throw e;
  }
}

export const execApi = (api: ApiClient) => ({
  listProposals: (opts: { limit?: number; continueToken?: string; signal?: AbortSignal } = {}) =>
    asViewer(
      'list',
      api.get<ProposalPage>('/api/proposals', {
        query: { limit: opts.limit ?? 100, continue: opts.continueToken },
        ...(opts.signal ? { signal: opts.signal } : {}),
      }),
    ),

  getProposal: (name: string, signal?: AbortSignal) =>
    asViewer('get', api.get<ProposalView>(`/api/proposals/${seg(name)}`, signal ? { signal } : {})),

  preview: (name: string, signal?: AbortSignal) =>
    api.post<Preview>(`/api/proposals/${seg(name)}/preview`, {}, signal ? { signal } : {}),

  scopePreview: (role: unknown) => api.post<ScopePreview>('/api/scope/preview', { role }),

  execute: (name: string, req: ExecuteRequest) => api.post<ExecuteResponse>(`/api/proposals/${seg(name)}/execute`, req),

  dismiss: (name: string, uid: string) => api.post<DismissResponse>(`/api/proposals/${seg(name)}/dismiss`, { uid }),
});
export type ExecApi = ReturnType<typeof execApi>;
