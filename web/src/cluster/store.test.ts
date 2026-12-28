// @vitest-environment node
/* The reads of the Cluster page, against the fake API of test/fakeCluster.ts. */
import { describe, expect, it, vi } from 'vitest';

import { ApiClient } from '../api/client';
import { clusterApi } from '../api/cluster';
import { TokenStore } from '../auth/tokens';
import { objectKey, type ObjectKey } from '../routes';
import { fakeCluster, firstRead, type FakeControl, type FakeRequest } from '../test/fakeCluster';
import { cardOf } from './cards';
import { kindId } from './types';
import type { ClusterSnapshot } from './store';

/* The second type is for a server that cannot print the form asked for. */
const META = 'application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1,application/json';
const TABLE = 'application/json;as=Table;g=meta.k8s.io;v=v1,application/json';

const key = (kind: string, namespace: string, name: string, group = ''): ObjectKey => objectKey({ group, kind, namespace, name });
const DEPLOYMENTS = kindId('apps', 'Deployment');
const PODS = kindId('', 'Pod');

async function read(control: FakeControl = {}) {
  const fake = fakeCluster(control);
  const { value, stop } = await firstRead(fake.store);
  stop();
  return { ...fake, value };
}

const kindOf = (s: ClusterSnapshot, resource: string) => s.kinds.find((k) => k.info.resource === resource)!;
const paths = (requests: FakeRequest[]) => requests.map((r) => r.path);
const has = (s: ClusterSnapshot, kind: string) => [...s.model.objects.values()].some((o) => o.kind === kind && o.detail.level !== 'missing');

describe('the reads', () => {
  it('places every object with metadata lists and tables before it reads whole objects', async () => {
    const { requests } = await read();
    const of = (path: string) => requests.filter((r) => r.path === path).map((r) => r.accept);
    expect(of('/api/k8s/apis/apps/v1/deployments')).toEqual([META, 'application/json']);
    expect(of('/api/k8s/api/v1/pods')).toEqual([TABLE]);
    expect(of('/api/k8s/apis/apps/v1/replicasets')).toEqual([TABLE]);
    expect(of('/api/k8s/api/v1/serviceaccounts')).toEqual([META]);
    const pods = requests.find((r) => r.path === '/api/k8s/api/v1/pods')!;
    expect([pods.query.get('limit'), pods.query.get('includeObject')]).toEqual(['500', 'Metadata']);
    const firstWhole = requests.findIndex((r) => r.accept === 'application/json' && r.query.has('limit'));
    const lastPlacing = requests.map((r) => r.accept === META || r.accept === TABLE).lastIndexOf(true);
    expect(lastPlacing).toBeLessThan(firstWhole);
  });

  it('follows continue until a list is whole', async () => {
    const { requests, value } = await read({ many: true });
    const pages = requests.filter((r) => r.path === '/api/k8s/api/v1/pods');
    expect(pages.map((r) => r.query.get('continue'))).toEqual([null, '500', '1000']);
    expect(kindOf(value, 'pods').count).toBe(1207);
  });

  it('reads an opened card’s events again once a poll’s time has passed, and not before', async () => {
    const { store, requests, value } = await read();
    const deployment = key('Deployment', 'bank', 'api', 'apps');
    expect(value.model.objects.has(deployment)).toBe(true);
    const eventReads = () => requests.filter((r) => r.path.endsWith('/events') && (r.query.get('fieldSelector') ?? '').includes('involvedObject.name=api,')).length;
    const stop = store.resource.subscribe(() => undefined);
    const start = Date.now();
    const clock = vi.spyOn(Date, 'now');
    try {
      clock.mockReturnValue(start);
      await store.openCard(deployment);
      const first = eventReads();
      expect(first).toBeGreaterThan(0);
      await store.openCard(deployment);
      expect(eventReads()).toBe(first);
      clock.mockReturnValue(start + 10 * 60_000);
      await store.openCard(deployment);
      expect(eventReads()).toBe(first * 2);
    } finally {
      clock.mockRestore();
      stop();
    }
  });

  it('never reads a Secret: it is known because something names it', async () => {
    const { store, requests, state, value } = await read();
    const stop = store.resource.subscribe(() => undefined);
    for (const o of value.model.objects.values()) if (o.kind === 'Pod' || o.kind === 'Secret') await store.openCard(o.key);
    stop();
    expect(paths(requests).filter((p) => p.includes('secrets'))).toEqual([]);
    expect(state.secretReads).toBe(0);
    expect(has(value, 'Secret')).toBe(true);
    const api = clusterApi(new ApiClient(new TokenStore(null), () => Promise.reject(new Error('sent'))));
    await expect(api.list({ group: '', version: 'v1', resource: 'secrets', namespace: '' }, 'meta', () => undefined, new AbortController().signal)).rejects.toThrow(/never read/);
  });

  it('reads one pod in full, and its events, only when its card is opened', async () => {
    const { store, requests, value } = await read();
    const pod = key('Pod', 'bank', 'api-1-2');
    const one = '/api/k8s/api/v1/namespaces/bank/pods/api-1-2';
    expect(paths(requests)).not.toContain(one);
    expect(value.pods.size).toBe(0);
    const stop = store.resource.subscribe(() => undefined);
    await store.openCard(pod);
    await store.openCard(key('Deployment', 'bank', 'api', 'apps'));
    const now = store.resource.get().value!;
    stop();
    expect(paths(requests)).toContain(one);
    expect(now.pods.get(pod)!.lastStop).toEqual({ reason: 'OOMKilled', exitCode: 137 });
    /* Of its four events, the newest three, newest first. */
    const events = now.events.get(key('Deployment', 'bank', 'api', 'apps'))!;
    expect(events.map((e) => e.reason)).toEqual(['BackOff', 'Pulled', 'ScalingReplicaSet']);
  });

  it('holds a kind the person may not list as that kind’s state, with no error for the page', async () => {
    const { store, value } = await read({ forbid: ['deployments.apps'] });
    expect(store.resource.get().error).toBeNull();
    expect(kindOf(value, 'deployments').state).toEqual({ state: 'forbidden', verb: 'list', resource: 'deployments', namespace: '' });
    expect(value.kinds.filter((k) => k.state.state !== 'ready').map((k) => k.info.resource)).toEqual(['deployments']);
    /* Its ReplicaSets name it as their owner; a kind that was not read is not "missing". */
    expect([...value.model.objects.values()].filter((o) => o.kind === 'Deployment')).toEqual([]);
    expect(has(value, 'Pod')).toBe(true);
  });

  it('holds a kind that failed as that kind’s state, and reads it again on retry', async () => {
    const { store, state, value } = await read({ fail: ['services'] });
    expect(kindOf(value, 'services').state).toMatchObject({ state: 'failed', status: 500 });
    expect(value.kinds.filter((k) => k.state.state !== 'ready')).toHaveLength(1);
    expect(has(value, 'Deployment')).toBe(true);
    state.cluster.fail = [];
    const stop = store.resource.subscribe(() => undefined);
    await store.retry(kindId('', 'Service'));
    const now = store.resource.get().value!;
    stop();
    expect(kindOf(now, 'services').state).toEqual({ state: 'ready' });
    expect(has(now, 'Service')).toBe(true);
  });

  it('does not ask again for what was refused, until retry', async () => {
    const { store, requests } = await read({ forbid: ['deployments.apps'] });
    const stop = store.resource.subscribe(() => undefined);
    await store.resource.refresh();
    const from = requests.length;
    await store.resource.refresh();
    expect(paths(requests.slice(from)).filter((p) => p.endsWith('deployments'))).toEqual([]);
    await store.retry(DEPLOYMENTS);
    stop();
    expect(paths(requests.slice(from)).filter((p) => p.endsWith('deployments')).length).toBeGreaterThan(0);
  });

  it('keeps what a namespace refuses out, and says which', async () => {
    const { value } = await read({ noClusterWide: true, forbidIn: { pods: ['bank'] } });
    const pods = kindOf(value, 'pods');
    expect(pods.state).toEqual({ state: 'ready' });
    expect(pods.forbiddenIn).toEqual(['bank']);
    expect(pods.count).toBe(46);
  });

  it('without cluster-wide list rights, lists namespace by namespace, and only the picked ones', async () => {
    const fake = fakeCluster({ noClusterWide: true });
    fake.store.setPicked(['bank']);
    const { value, stop } = await firstRead(fake.store);
    stop();
    const spaces = fake.requests.map((r) => /namespaces\/([^/]+)\/deployments$/.exec(r.path)?.[1]).filter(Boolean);
    expect(new Set(spaces)).toEqual(new Set(['bank']));
    expect(kindOf(value, 'deployments').state).toEqual({ state: 'ready' });
    expect(kindOf(value, 'nodes').state).toMatchObject({ state: 'forbidden', resource: 'nodes' });
    expect([...new Set([...value.model.objects.values()].map((o) => o.namespace).filter(Boolean))]).toEqual(['bank']);
  });

  it('with no right to list namespaces, tries the picked ones', async () => {
    const fake = fakeCluster({ noClusterWide: true, noNamespaceList: true });
    fake.store.setPicked(['shop']);
    const { value, stop } = await firstRead(fake.store);
    stop();
    expect(value.namespaces).toEqual([]);
    expect(kindOf(value, 'pods').count).toBe(45);
  });

  it('leaves pod usage out, with no error, where there is no metrics server', async () => {
    const { store, requests, value } = await read({ noMetrics: true });
    expect(value.usage.size).toBe(0);
    expect(store.resource.get().error).toBeNull();
    expect(paths(requests).filter((p) => p.includes('metrics'))).toEqual([]);
    expect((await read()).value.usage.size).toBeGreaterThan(0);
  });

  it('on a poll where nothing changed, asks for metadata only and keeps the same value', async () => {
    const { store, requests } = await read();
    const stop = store.resource.subscribe(() => undefined);
    await store.resource.refresh();
    const before = store.resource.get().value!;
    const from = requests.length;
    await store.resource.refresh();
    stop();
    expect(store.resource.get().value).toBe(before);
    const whole = requests.slice(from).filter((r) => r.accept === 'application/json' && r.query.has('limit') && !r.path.includes('metrics'));
    expect(whole).toEqual([]);
  });

  it('shows a change on the next poll', async () => {
    const { store, state } = await read();
    const stop = store.resource.subscribe(() => undefined);
    await store.resource.refresh();
    const before = store.resource.get().value!;
    state.cluster.many = true;
    await store.resource.refresh();
    const now = store.resource.get().value!;
    stop();
    expect(now.namespaces).toHaveLength(200);
    expect(now.model.objects.size).toBeGreaterThan(before.model.objects.size);
    expect(kindOf(now, 'pods').count).toBe(1207);
  });

  it('adds what an open change would create, until the cluster has it', async () => {
    const { store } = await read();
    const stop = store.resource.subscribe(() => undefined);
    store.setProposed([{ group: '', kind: 'ConfigMap', namespace: 'bank', name: 'retry-policy', change: 'prop-1' }]);
    await new Promise((done) => setTimeout(done, 0));
    await store.resource.refresh();
    const { model, usage, pods } = store.resource.get().value!;
    stop();
    const made = model.objects.get(key('ConfigMap', 'bank', 'retry-policy'))!;
    expect(made.detail).toEqual({ level: 'proposed', change: 'prop-1' });
    expect(cardOf(model, made, { now: 0, usage, pods }).status.tone).toBe('new');
  });

  it('counts while it reads', async () => {
    const fake = fakeCluster();
    const seen: string[] = [];
    fake.store.resource.subscribe(() => {
      const s = fake.store.resource.get().value;
      if (s && seen.at(-1) !== s.phase) seen.push(s.phase);
    })();
    const { value, stop } = await firstRead(fake.store);
    stop();
    expect(value.phase).toBe('ready');
    expect(kindOf(value, 'pods').count).toBe(49);
    expect(value.reading).toBeNull();
    expect(value.model.kinds.has(PODS)).toBe(true);
    expect(value.model.kinds.has(DEPLOYMENTS)).toBe(true);
  });
});
