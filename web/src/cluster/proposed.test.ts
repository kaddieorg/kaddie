// @vitest-environment node
import { describe, expect, it } from 'vitest';

import type { ProposalView } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import { proposedObjects } from './proposed';
import type { KindInfo } from './types';

const kinds = [{ group: 'apps', resource: 'deployments', kind: 'Deployment' } as KindInfo];
const NOW = Date.parse('2026-07-01T12:00:00Z');

const open = (requests: unknown[]): ProposalView => ({
  proposal: {
    metadata: { name: 'search-cache', uid: 'u', resourceVersion: '1', creationTimestamp: '2026-07-01T11:59:00Z' },
    spec: { type: 'Api', api: { requests: requests as never }, justification: 'why', sessionId: 'ses_1' },
  },
  static: [],
  renderFailed: false,
  highRisk: false,
});

const create = (over: object) => ({ verb: 'create', apiVersion: 'apps/v1', resource: 'deployments', namespace: 'storefront', ...over });
const names = (requests: unknown[]) => proposedObjects([open(requests)], kinds, 86_400, NOW).map((o) => o.name);

describe('the objects open changes would create', () => {
  it('takes the name from the object the request posts, which a create need not repeat', () => {
    expect(names([create({ body: '{"metadata":{"name":"search-cache"}}' })])).toEqual(['search-cache']);
    expect(names([create({ name: 'search-cache', body: '{"metadata":{"name":"search-cache"}}' })])).toEqual(['search-cache']);
  });

  it('draws nothing for a name the server has yet to generate, or for a body that does not parse', () => {
    expect(names([create({ body: '{"metadata":{"generateName":"search-"}}' }), create({ body: 'not json' })])).toEqual([]);
  });

  const render = { phase: 'Rendered', requests: [create({ name: 'search-cache' }), create({ verb: 'patch', name: 'web' })] };
  const approval = { phase: 'ReadyForPR', actedBy: 'alice', actedAt: '2026-06-24T11:59:30Z' };
  it.each<[string, LiveProposal['status'], string[]]>([
    ['not rendered yet', {}, []],
    ['in review', { render }, ['search-cache']],
    ['pull request being opened', { render, approval }, ['search-cache']],
    ['pull request open', { render, approval, pr: { state: 'Open' } }, ['search-cache']],
    ['pull request not opened', { render, approval, pushFailure: { reason: 'BaseTooOld' } }, []],
    ['merged', { render, approval, pr: { state: 'Merged', mergedAt: '2026-07-01T11:59:30Z' } }, ['search-cache']],
    ['closed', { render, approval, pr: { state: 'Closed' } }, []],
    ['dismissed', { render, approval: { ...approval, phase: 'Dismissed' } }, []],
  ])('draws what a rendered Git change creates while it may still come: %s', (_, status, want) => {
    const { proposal, ...view } = open([]);
    const git: ProposalView = { ...view, proposal: { ...proposal, spec: { type: 'Git', git: { repository: 'platform', edits: [] } }, status } };
    const drawn = (now: number) => proposedObjects([git], kinds, 86_400, now).map((o) => o.name);
    expect(drawn(NOW)).toEqual(want);
    // Two days later a change nobody approved has expired, and a merged one is no longer waited for.
    expect(drawn(NOW + 2 * 86_400_000)).toEqual(status?.approval && status.pr?.state !== 'Merged' ? want : []);
  });
});
