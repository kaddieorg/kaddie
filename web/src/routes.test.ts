import { describe, expect, it } from 'vitest';

import { objectKey, parseNamespaces, parseObjectKey, routes, safeReturnTo } from './routes';

describe('routes', () => {
  it('an object key splits back into its four parts, with an empty group, an empty namespace and a name that holds colons', () => {
    const pod = { group: '', kind: 'Pod', namespace: 'payments', name: 'checkout-7d9f' };
    const role = { group: 'rbac.authorization.k8s.io', kind: 'ClusterRole', namespace: '', name: 'system:node' };
    expect(objectKey(pod)).toBe('/Pod/payments/checkout-7d9f');
    expect(parseObjectKey(objectKey(pod))).toEqual(pod);
    expect(parseObjectKey(objectKey(role))).toEqual(role);
  });

  it('anything that is not an object key is refused', () => {
    for (const bad of [null, '', 'payments/checkout', '/Pod/payments/', '//payments/x', 'a/b/c/d/e']) expect(parseObjectKey(bad)).toBeNull();
  });

  it('the Cluster page keeps the namespaces and the focused object in its address', () => {
    const key = objectKey({ group: 'apps', kind: 'Deployment', namespace: 'payments', name: 'checkout' });
    const to = routes.cluster({ ns: ['orders', 'payments'], object: key });
    const search = new URLSearchParams(to.split('?')[1]);
    expect(to.startsWith('/cluster?')).toBe(true);
    expect(parseNamespaces(search)).toEqual(['orders', 'payments']);
    expect(parseObjectKey(search.get('object'))).toEqual({ group: 'apps', kind: 'Deployment', namespace: 'payments', name: 'checkout' });
    expect(routes.cluster()).toBe('/cluster');
  });

  it('a session address can name the change to bring into view', () => {
    expect(routes.session('ses_1', { change: 'checkout-memory' })).toBe('/sessions/ses_1?change=checkout-memory');
    expect(routes.settings('scope')).toBe('/settings/scope');
  });

  it('a return address must be a path on this site', () => {
    expect(safeReturnTo('/sessions/x?change=y')).toBe('/sessions/x?change=y');
    for (const bad of [null, '', 'https://evil.example', '//evil.example', '/\\evil', '/auth/callback', '/auth/callback?x=1']) expect(safeReturnTo(bad)).toBe('/');
  });
});
