import { expect, it } from 'vitest';

import { markOf, markWords } from './ownership';

const deployment = { group: 'apps', kind: 'Deployment' };
const service = { group: '', kind: 'Service' };
const clusterRole = { group: 'rbac.authorization.k8s.io', kind: 'ClusterRole' };
const api = { namespace: 'shop', name: 'api' };
const argo = (id: string) => ({ annotations: { 'argocd.argoproj.io/tracking-id': id } });
const kustomize = 'kustomize.toolkit.fluxcd.io';
const helm = 'helm.toolkit.fluxcd.io';

it.each([
  ['Argo CD', deployment, { ...api, ...argo('shop-prod:apps/Deployment:shop/api') }, 'Argo CD', 'shop-prod'],
  ['Argo CD, core group', service, { ...api, ...argo('shop-prod:/Service:shop/api') }, 'Argo CD', 'shop-prod'],
  [
    'Argo CD, cluster-scoped, with the namespace of its application',
    clusterRole,
    { name: 'shop:reader', ...argo('shop-prod:rbac.authorization.k8s.io/ClusterRole:argocd/shop:reader') },
    'Argo CD',
    'shop-prod',
  ],
  ['Flux Kustomization', deployment, { ...api, labels: { [`${kustomize}/name`]: 'apps', [`${kustomize}/namespace`]: 'flux-system' } }, 'Flux Kustomization', 'flux-system/apps'],
  ['Flux HelmRelease', deployment, { ...api, labels: { [`${helm}/name`]: 'shop', [`${helm}/namespace`]: 'shop' } }, 'Flux HelmRelease', 'shop/shop'],
])('reads the mark: %s', (_, type, metadata, reconciler, application) => {
  expect(markOf({ metadata }, type)).toEqual({ reconciler, application });
});

it.each([
  ['an Argo CD id of another name', deployment, { namespace: 'shop', name: 'api-copy', ...argo('shop-prod:apps/Deployment:shop/api') }],
  ['an Argo CD id of another namespace', deployment, { namespace: 'test', name: 'api', ...argo('shop-prod:apps/Deployment:shop/api') }],
  ['an Argo CD id of another kind', service, { ...api, ...argo('shop-prod:apps/Deployment:shop/api') }],
  ['an Argo CD id with no application', deployment, { ...api, ...argo(':apps/Deployment:shop/api') }],
  ['an Argo CD id cut short', deployment, { ...api, ...argo('shop-prod') }],
  ['half a Flux pair', deployment, { ...api, labels: { [`${kustomize}/name`]: 'apps' } }],
  ['half of each Flux pair', deployment, { ...api, labels: { [`${kustomize}/name`]: 'apps', [`${helm}/namespace`]: 'shop' } }],
  [
    'what Helm itself sets',
    deployment,
    { ...api, labels: { 'app.kubernetes.io/instance': 'shop' }, annotations: { 'meta.helm.sh/release-name': 'shop', 'meta.helm.sh/release-namespace': 'shop' } },
  ],
  ['no labels or annotations', deployment, api],
])('finds no mark: %s', (_, type, metadata) => {
  expect(markOf({ metadata }, type)).toBeNull();
});

it('names the owner for a sentence', () => {
  expect(markWords({ reconciler: 'Argo CD', application: 'shop-prod' })).toBe('Argo CD (application shop-prod)');
  expect(markWords({ reconciler: 'Flux Kustomization', application: 'flux-system/apps' })).toBe('Flux Kustomization (flux-system/apps)');
});
