// @vitest-environment node
import { describe, expect, it } from 'vitest';

import type { ProposalView } from '../api/exec';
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
});
