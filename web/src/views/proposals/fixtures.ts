import type { Preview, ProposalView } from '../../api/exec';
import type { LiveProposal } from '../../api/k8s';
import { defaultBackend, FakeBackend, proposalPath, json } from '../../test/harness';

export const NAME = 'scale-web';
export const UID = 'uid-1';
export const BODY_A = '{"spec":{"replicas":5}}';
export const BODY_B = '{"spec":{"template":{"metadata":{"annotations":{"restarted":"now"}}}}}';

export function proposal(over: { spec?: Partial<LiveProposal['spec']>; status?: LiveProposal['status']; created?: string; name?: string } = {}): LiveProposal & { apiVersion: string; kind: string } {
  return {
    apiVersion: 'kaddie.org/v1alpha1',
    kind: 'SREProposal',
    metadata: { name: over.name ?? NAME, uid: over.name ? `uid-${over.name}` : UID, resourceVersion: '100', creationTimestamp: over.created ?? new Date(Date.now() - 60_000).toISOString() },
    spec: {
      type: 'Api',
      api: {
        requests: [
          { verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: 'web', patchType: 'application/merge-patch+json', body: BODY_A },
          { verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: 'api', patchType: 'application/merge-patch+json', body: BODY_B },
        ],
      },
      justification: 'Web is saturated: scale it out.',
      sessionId: 'ses_01HABC',
      runId: 'run_01',
      evidence: [{ apiGroup: 'apps', kind: 'Deployment', namespace: 'prod', name: 'web' }],
      ...over.spec,
    },
    ...(over.status ? { status: over.status } : {}),
  };
}

export function preview(over: Partial<Preview> = {}): Preview {
  const req = (index: number) => ({
    index,
    resolved: true,
    namespaced: true,
    dryRun: { ok: true },
    diff: [{ path: 'spec.replicas', before: 2, after: 5, admission: false }],
    findings: [],
    likelyToFail: false,
  });
  return {
    name: NAME,
    uid: UID,
    resourceVersion: '100',
    canAct: [],
    static: [],
    requests: [req(0), req(1)],
    highRisk: false,
    reasons: [],
    previewHash: 'hash-1',
    ...over,
  };
}

/** An open proposal whose first request is recorded as applied. */
export const startedProposal = (over: Parameters<typeof proposal>[0] = {}) =>
  proposal({ status: { execution: { actedBy: 'bob', results: [{ index: 0, outcome: 'Succeeded' }] } }, ...over });

/** The preview of a two-request proposal; second replaces what the dry run of request 2 said. */
export function secondRequestPreview(second: Partial<Preview['requests'][number]> = {}, over: Partial<Preview> = {}): Preview {
  const [first, next] = preview().requests;
  return preview({ requests: [first!, { ...next!, ...second }], ...over });
}

export const NOT_CHECKED = { dryRun: { ok: false, status: 404, reason: 'NotFound', message: 'namespaces "new" not found' }, diff: [] };

/** The preview of startedProposal: request 1 is not dry-run again. */
export function startedPreview(second: Partial<Preview['requests'][number]> = {}, over: Partial<Preview> = {}): Preview {
  const pv = secondRequestPreview(second, { resourceVersion: '101', previewHash: 'hash-2', ...over });
  return { ...pv, requests: [{ ...pv.requests[0]!, dryRun: { ok: false, reason: 'Applied' }, diff: [] }, pv.requests[1]!] };
}

export const HIGH_RISK_REASONS = [
  { reason: 'WorkloadField', request: 0, field: 'spec.template.spec.containers[*].image', changed: 'spec.template.spec.containers[name=web].image', explanation: 'changes the container image of deployment prod/web: new code would run with that workload’s identity and secrets' },
  { reason: 'Secret', request: 1, explanation: 'touches a Secret: its data could be read or replaced' },
];

export function highRiskPreview(over: Partial<Preview> = {}): Preview {
  return preview({ highRisk: true, reasons: HIGH_RISK_REASONS, static: [HIGH_RISK_REASONS[0]!], ...over });
}

export function view(p: LiveProposal, over: Partial<ProposalView> = {}): ProposalView {
  return { proposal: p, static: [], renderFailed: false, highRisk: false, ...over };
}

export function riskyView(p: LiveProposal, findings: ProposalView['static'] = [HIGH_RISK_REASONS[0]!]): ProposalView {
  return view(p, { static: findings, highRisk: findings.length > 0 });
}

export const configBody = (expirySeconds = 0) => ({
  issuer: 'https://issuer.test',
  clientID: 'kaddie-ui',
  scopes: ['openid'],
  authorizationEndpoint: 'https://issuer.test/authorize',
  endSession: true,
  inboxRefreshSeconds: 30,
  maxConcurrentPreviews: 8,
  clientErrorReporting: false,
  proposalExpirySeconds: expirySeconds,
  agentReadOwnership: 'Chart',
  version: 'test',
});

export function reviewBackend(p: LiveProposal = proposal(), pv: Preview | Response = preview(), v: ProposalView = view(p)): FakeBackend {
  return defaultBackend()
    .on('GET', proposalPath(NAME), v)
    .on('POST', `/api/proposals/${NAME}/preview`, pv instanceof Response ? () => pv.clone() : pv);
}

export const apiJson = json;
