// @vitest-environment node
/* What a card draws from the objects a workload owns, from the Kubernetes JSON to the card. */
import { beforeAll, describe, expect, it } from 'vitest';

import type { ResourceType } from '../api/resources';
import { objectKey } from '../routes';
import { fakeCluster, firstRead } from '../test/fakeCluster';
import { cardOf, type CardContext } from './cards';
import { kindsOf } from './kinds';
import { buildModel, type ClusterModel, type KindRead } from './model';
import { parseFullPage, parseTablePage } from './parse';
import { kindId, type KindId, type ReadObject } from './types';
import { ago } from './words';

const type = (group: string, kind: string, resource: string): ResourceType => ({
  group,
  version: 'v1',
  resource,
  kind,
  namespaced: true,
  names: [],
  shortNames: [],
  listable: true,
  preferred: true,
});
const kinds = kindsOf([type('apps', 'DaemonSet', 'daemonsets'), type('batch', 'CronJob', 'cronjobs'), type('batch', 'Job', 'jobs'), type('', 'Pod', 'pods')]);
const info = (group: string, kind: string) => kinds.find((k) => k.id === kindId(group, kind))!;

const owned = (name: string, apiVersion: string, kind: string, owner: string, extra: object = {}) => ({
  name,
  namespace: 'a',
  uid: name,
  ownerReferences: [{ apiVersion, kind, name: owner, controller: true }],
  ...extra,
});

const full = (group: string, kind: string, ...items: object[]): ReadObject[] => parseFullPage({ items }, info(group, kind));

function model(lists: ReadObject[][]): ClusterModel {
  const reads = new Map<KindId, KindRead>(
    lists.map((objects) => [objects[0]!.kind, { state: { state: 'ready' }, objects, covered: null, forbiddenIn: [] }]),
  );
  return buildModel({ kinds, reads, namespaces: ['a'] });
}

const cardFor = (m: ClusterModel, group: string, kind: string, name: string) =>
  cardOf(m, m.objects.get(objectKey({ group, kind, namespace: 'a', name }))!, { now: 0, usage: new Map(), pods: new Map() });

describe('a CronJob’s squares', () => {
  it('fills only the run that finished successfully, not one that failed or still runs after some pods succeeded', () => {
    const job = (name: string, minute: number, status: object) => ({
      metadata: owned(name, 'batch/v1', 'CronJob', 'report', { creationTimestamp: `2026-12-01T10:0${minute}:00Z` }),
      spec: { completions: 5, template: { spec: {} } },
      status,
    });
    const m = model([
      full('batch', 'CronJob', { metadata: { name: 'report', namespace: 'a', uid: 'report' }, spec: { schedule: '* * * * *' } }),
      full(
        'batch',
        'Job',
        job('report-1', 1, { succeeded: 2, conditions: [{ type: 'Failed', status: 'True' }] }),
        job('report-2', 2, { succeeded: 5, completionTime: '2026-12-01T10:02:30Z' }),
        job('report-3', 3, { succeeded: 1, active: 1 }),
      ),
    ]);
    expect(cardFor(m, 'batch', 'CronJob', 'report').bars).toEqual([{ bar: 'squares', squares: ['off', 'ready', 'off'] }]);
  });
});

describe('a DaemonSet’s revision', () => {
  const set = (updated: number) => ({
    metadata: { name: 'agent', namespace: 'a', uid: 'agent', generation: 1 },
    spec: { template: { spec: {} } },
    status: { observedGeneration: 1, desiredNumberScheduled: 2, currentNumberScheduled: 2, numberReady: 2, updatedNumberScheduled: updated },
  });
  const pods = (...hashes: string[]) =>
    parseTablePage(
      {
        columnDefinitions: [{ name: 'Name' }, { name: 'Ready' }, { name: 'Status' }],
        rows: hashes.map((hash, i) => ({
          cells: [`agent-${i}`, '1/1', 'Running'],
          object: { metadata: owned(`agent-${i}`, 'apps/v1', 'DaemonSet', 'agent', { labels: { 'controller-revision-hash': hash } }) },
        })),
      },
      info('', 'Pod'),
    );
  const revision = (updated: number, ...hashes: string[]) =>
    cardFor(model([full('apps', 'DaemonSet', set(updated)), pods(...hashes)]), 'apps', 'DaemonSet', 'agent').facts.find((f) => f.label === 'Revision')?.value;

  it('is the hash its pods all carry', () => {
    expect(revision(2, '6d4b9', '6d4b9')).toBe('6d4b9');
  });

  it('is left out while the pods are of two revisions or a rollout runs, when no hash says which is new', () => {
    expect(revision(2, '6d4b9', '77aa1')).toBeUndefined();
    expect(revision(1, '6d4b9', '6d4b9')).toBeUndefined();
  });
});

describe('the bars on a card', () => {
  let m: ClusterModel;
  let ctx: CardContext;
  beforeAll(async () => {
    const { value, stop } = await firstRead(fakeCluster().store);
    stop();
    m = value.model;
    ctx = { now: 0, usage: value.usage, pods: value.pods };
  });
  const object = (group: string, kind: string, namespace: string, name: string) => m.objects.get(objectKey({ group, kind, namespace, name }))!;
  const gauges = (memory: number, cpu: number) => [
    { bar: 'gauge', label: 'Memory', percent: memory, text: `${memory}%` },
    { bar: 'gauge', label: 'CPU', percent: cpu, text: `${cpu}%` },
  ];

  it('draws a Deployment’s pods as squares, a pod’s use of its limits and a node’s requests as gauges', () => {
    expect(cardOf(m, object('apps', 'Deployment', 'bank', 'api'), ctx).bars).toEqual([{ bar: 'squares', squares: ['ready', 'ready', 'off'] }]);
    expect(cardOf(m, object('', 'Pod', 'bank', 'api-1-0'), ctx).bars).toEqual(gauges(50, 25));
    /* 22 pods, each asking for 100m of 4 CPUs and 64Mi of 8Gi. */
    expect(cardOf(m, object('', 'Node', '', 'node-b'), ctx).bars).toEqual(gauges(17, 55).reverse());
  });

  it('keeps the picture’s row on a pod with no metrics', () => {
    const card = cardOf(m, object('', 'Pod', 'bank', 'api-1-0'), { ...ctx, usage: new Map() });
    expect(card).toMatchObject({ bars: [], pictured: true });
  });
});

describe('how long ago, as a card writes it', () => {
  it('says "Yesterday" for one day back on the day before, and counts days otherwise', () => {
    const now = new Date(2026, 11, 26, 14, 20).getTime();
    const hours = (n: number) => ago(now - n * 3_600_000, now);
    expect([hours(23), hours(24), hours(38), hours(39), hours(48)]).toEqual(['23 hours ago', 'Yesterday', 'Yesterday', '1 day ago', '2 days ago']);
  });
});
