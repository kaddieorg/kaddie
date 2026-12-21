import type { ApiClient } from './client';
import { ApiError, PermissionError } from './errors';
import type { DryRun, FieldChange, Finding } from './exec';

export interface BuiltinProtection {
  id: string;
  summary: string;
  explanation: string;
}

export interface BuiltinGroup {
  name: string;
  protections: BuiltinProtection[];
}

export interface Builtins {
  version: string;
  groups: BuiltinGroup[];
}

/** One request in the proposal request shape. */
export interface SimRequest {
  verb: string;
  apiVersion: string;
  resource: string;
  subresource?: string;
  namespace?: string;
  name?: string;
  patchType?: string;
  body?: string;
}

export interface AssumedChange {
  path: string;
  subtree?: boolean;
}

export interface ExactResult {
  available: boolean;
  reason?: string;
  dryRun?: DryRun;
  changes?: FieldChange[];
  findings?: Finding[];
}

export interface SimulateResponse {
  static: { findings: Finding[]; assumedChanges?: AssumedChange[] };
  exact: ExactResult;
}

/**
 * The reasons of the built-in catalogue, in catalogue order: the ones whose
 * anchor exists on the policy viewer. A finding of any other reason (the
 * proposal format, body hygiene, the read role) has no protection to link to.
 * TestUT13_TheSPAKnowsExactlyTheCataloguesProtections (pkg/ui/exec/simulate_test.go) keeps this list equal to pkg/proposal's.
 */
export const PROTECTION_IDS = [
  'KaddieGroup',
  'KaddieNamespace',
  'SystemNamespace',
  'RBAC',
  'AdmissionControl',
  'CustomResourceDefinition',
  'APIService',
  'ServiceAccountToken',
  'CSRApproval',
  'Secret',
  'SecretDeliveryKind',
  'WorkloadField',
  'ReconcilerKind',
  'DeleteCollection',
  'ConnectSubresource',
] as const;

export const isProtection = (reason: string): boolean => (PROTECTION_IDS as readonly string[]).includes(reason);

async function asViewer<T>(verb: 'get' | 'create', call: Promise<T>): Promise<T> {
  try {
    return await call;
  } catch (e) {
    if (e instanceof ApiError && e.status === 403 && e.code === 'Forbidden') {
      throw new PermissionError(e.message, verb, 'sreproposals.kaddie.org', 'kaddie-system');
    }
    throw e;
  }
}

export const policyApi = (api: ApiClient) => ({
  builtins: (signal?: AbortSignal) => asViewer('get', api.get<Builtins>('/api/policy/builtins', signal ? { signal } : {})),
  simulate: (request: SimRequest, signal?: AbortSignal) =>
    asViewer('create', api.post<SimulateResponse>('/api/policy/simulate', { request }, signal ? { signal } : {})),
});
export type PolicyApi = ReturnType<typeof policyApi>;
