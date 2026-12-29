import type { ApiClient } from './client';
import { ApiError, PermissionError } from './errors';
import type { ApprovalStatus, DeployPath, LiveProposal, RenderStatus } from './k8s';

export interface Finding {
  reason: string;
  request: number;
  field?: string;
  changed?: string;
  source?: 'Request' | 'Admission';
  explanation: string;
}

/** A finding of a whole proposal. One about an edit of a Git proposal has `edit`; its `request` is then -1. */
export interface StaticFinding extends Finding {
  /** The index in spec.git.edits. */
  edit?: number;
  /** The position, in the edit's content, of the document that declares the object. */
  document?: number;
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

export interface ListEntry {
  list: string;
  name: string;
}

/** An entry of a list that only the cluster has. */
export interface LiveOnlyEntry extends ListEntry {
  path: string;
  /** The list entries around it, outermost first. */
  in: ListEntry[];
}

export interface LiveComparison {
  state: 'AsExpected' | 'AlreadyExists' | 'Missing' | 'NotCompared';
  /** Why it was not compared. */
  reason?: string;
  /** The live object already is what the patch would make it. */
  noEffect: boolean;
  liveOnly: LiveOnlyEntry[];
}

/** One request of a render, compared with the live object as the viewer reads it. */
export interface RenderedPreview {
  index: number;
  diff: FieldChange[];
  findings: Finding[];
  live: LiveComparison;
  valuesWithheld?: string;
}

export interface GitPreview {
  /** Absent before the first render. */
  render?: RenderStatus;
  /** One for each of the render's requests. */
  requests: RenderedPreview[];
  /** How many of `requests` differ from the live object. */
  liveDiffers: number;
  /** Why Dismiss is refused. */
  canDismiss: Refusal[];
}

export interface Preview {
  name: string;
  uid: string;
  resourceVersion: string;
  canAct: Refusal[];
  static: StaticFinding[];
  requests: RequestPreview[];
  highRisk: boolean;
  reasons: StaticFinding[];
  previewHash: string;
  /** Present only for a Git proposal, whose `requests` above is empty. */
  git?: GitPreview;
}

export interface ProposalView {
  proposal: LiveProposal;
  static: StaticFinding[];
  renderFailed: boolean;
  highRisk: boolean;
  /** The type a read proposal asks the agent to read; absent for any other proposal. */
  readType?: ReadType;
  /** What a repository proposal asks for; absent for any other proposal. */
  repository?: RepositoryRequest;
}

export type RepositoryRequest = {
  name: string;
  /** All those the repository has afterwards. */
  deployPaths: (DeployPath & { extraArgs?: string[] })[];
} & (
  | { action: 'Add'; url: string; targetBranch: string }
  /** The repository is registered, and only its deploy paths change. */
  | { action: 'Set' }
);

export interface ReadType {
  group: string;
  resource: string;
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
      results: RequestResult[];
      stoppedBefore: number;
      stopReason: string;
      statusRecorded?: boolean;
      statusError?: string;
    }
  | { result: 'Changed'; preview: Preview }
  | { result: 'Refused'; refusals: Refusal[] };

export type DismissResponse = { result: 'Dismissed' | 'Stopped' } | { result: 'Refused'; refusals: Refusal[] };

export interface ApproveRequest {
  uid: string;
  headTreeSHA: string;
  previewHash: string;
  confirmHighRisk: boolean;
  confirmUnrenderable: boolean;
  confirmLiveDiffers: boolean;
}

export type ApproveResponse =
  | { result: 'ReadyForPR'; approval: ApprovalStatus }
  /** `refusals` say what changed since the viewer's preview. */
  | { result: 'Changed'; refusals: Refusal[]; preview: Preview }
  | { result: 'Refused'; refusals: Refusal[] };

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

  execute: (name: string, req: ExecuteRequest) => api.post<ExecuteResponse>(`/api/proposals/${seg(name)}/execute`, req),

  dismiss: (name: string, uid: string) => api.post<DismissResponse>(`/api/proposals/${seg(name)}/dismiss`, { uid }),

  approve: (name: string, req: ApproveRequest) => api.post<ApproveResponse>(`/api/proposals/${seg(name)}/approve`, req),
});
export type ExecApi = ReturnType<typeof execApi>;
