// @vitest-environment node
import { beforeAll, describe, expect, it } from 'vitest';

import type { ProposalView } from '../api/exec';
import { objectKey } from '../routes';
import { fakeCluster, firstRead } from '../test/fakeCluster';
import type { ClusterModel } from './model';
import { rolloutsOf } from './rollouts';

const worker = objectKey({ group: 'apps', kind: 'Deployment', namespace: 'ops', name: 'worker' });

/** A change that patched one Deployment's image and was applied at `actedAt`. */
function applied(name: string, namespace: string, target: string, actedAt: string, outcome = 'Succeeded', type = 'Api'): ProposalView {
  return {
    proposal: {
      metadata: { name, uid: `uid-${name}`, resourceVersion: '1', creationTimestamp: actedAt },
      spec: {
        type: type as 'Api',
        api: { requests: [{ verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace, name: target, patchType: 'application/merge-patch+json', body: '{"spec":{"replicas":4}}' }] as never },
        justification: 'why',
        sessionId: `ses_${name}`,
      },
      status: { execution: { phase: 'Succeeded', actedBy: 'alex', actedAt, results: [{ outcome }] } } as never,
    },
    static: [],
    renderFailed: false,
    highRisk: false,
  };
}

describe('the change a rollout came from', () => {
  let model: ClusterModel;
  beforeAll(async () => {
    const { store } = fakeCluster();
    const { value, stop } = await firstRead(store);
    stop();
    model = value.model;
  });

  it('is the newest applied change to a workload that is rolling out now', () => {
    const found = rolloutsOf(
      [applied('newer', 'ops', 'worker', '2026-07-01T12:00:00Z'), applied('older', 'ops', 'worker', '2026-07-01T11:00:00Z')],
      model,
    );
    expect([...found.keys()]).toEqual([worker]);
    expect(found.get(worker)).toMatchObject({ change: 'newer', session: 'ses_newer' });
    expect(found.get(worker)!.title).toContain('worker');
  });

  it('is nothing for a request that failed, a workload that has settled, or a Git change', () => {
    expect(
      rolloutsOf(
        [
          applied('failed', 'ops', 'worker', '2026-07-01T12:00:00Z', 'Failed'),
          applied('settled', 'shop', 'web', '2026-07-01T12:00:00Z'),
          applied('git', 'ops', 'worker', '2026-07-01T12:00:00Z', 'Succeeded', 'Git'),
        ],
        model,
      ).size,
    ).toBe(0);
  });
});
