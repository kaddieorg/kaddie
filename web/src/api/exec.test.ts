import { expect, it } from 'vitest';

import { TokenStore } from '../auth/tokens';
import { FakeBackend } from '../test/harness';
import { ApiClient } from './client';
import { execApi, type ApproveRequest, type ApproveResponse, type Preview } from './exec';

const request: ApproveRequest = { uid: 'u1', headTreeSHA: 'tree1', previewHash: 'hash1', confirmHighRisk: true, confirmUnrenderable: false, confirmLiveDiffers: true };

const preview: Preview = {
  name: 'p1',
  uid: 'u1',
  resourceVersion: '2',
  canAct: [],
  static: [{ reason: 'WorkloadField', request: -1, edit: 0, document: 1, explanation: 'It changes the image.' }],
  requests: [],
  highRisk: true,
  reasons: [],
  previewHash: 'hash2',
  git: {
    render: { phase: 'Rendered', headTreeSHA: 'tree2', deployPaths: [{ name: 'prod', rendered: true, requestIndexes: [0] }] },
    requests: [
      {
        index: 0,
        diff: [{ path: 'spec.replicas', before: 2, after: 3, admission: false }],
        findings: [],
        live: { state: 'AsExpected', noEffect: false, liveOnly: [{ list: 'env', name: 'LOG_LEVEL', path: 'spec.env[1]', in: [{ list: 'containers', name: 'api' }] }] },
      },
    ],
    liveDiffers: 1,
    canDismiss: [],
  },
};

const answers: ApproveResponse[] = [
  { result: 'ReadyForPR', approval: { phase: 'ReadyForPR', actedBy: 'sam@example.com', actedAt: '2026-12-01T10:00:00Z', headTreeSHA: 'tree1' } },
  { result: 'Refused', refusals: [{ reason: 'NeedsLiveConfirmation', explanation: 'The cluster differs from git.' }] },
  { result: 'Changed', refusals: [{ reason: 'RenderChanged', explanation: 'Review the new render.' }], preview },
];

it.each(answers)('approve sends what the viewer saw and confirmed, and answers $result', async (answer) => {
  const backend = new FakeBackend().on('POST', '/api/proposals/p1/approve', answer);
  const tokens = new TokenStore(null);
  tokens.set({ idToken: 'test', expiresAtMs: Date.now() + 60_000 });
  expect(await execApi(new ApiClient(tokens, backend.fetch)).approve('p1', request)).toEqual(answer);
  expect(backend.calls.map((c) => c.body)).toEqual([request]);
});
