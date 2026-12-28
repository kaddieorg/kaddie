// @vitest-environment node
/* What the Logs and YAML reader is opened on, over the cluster of test/fakeCluster.ts. */
import { beforeAll, describe, expect, it } from 'vitest';

import { objectKey } from '../../routes';
import { fakeCluster, firstRead } from '../../test/fakeCluster';
import type { ClusterModel } from '../model';
import { READER } from '../words';
import { lineTone, logLines, noLogsLine, readerPods, readerSubject, usesSecret, yamlLines } from './subject';

const app = (kind: string, namespace: string, name: string) => objectKey({ group: 'apps', kind, namespace, name });

let model: ClusterModel;
beforeAll(async () => {
  const { store } = fakeCluster();
  const { value, stop } = await firstRead(store);
  stop();
  model = value.model;
});

const named = (key: ReturnType<typeof app>) => readerSubject(model, key)!.object;

describe('what the reader is about', () => {
  it('is the workload, and from a pod’s card its owner with that pod picked', () => {
    const api = app('Deployment', 'bank', 'api');
    expect(readerSubject(model, api)).toMatchObject({ object: { name: 'api' }, pod: null });
    const pod = objectKey({ group: '', kind: 'Pod', namespace: 'bank', name: 'api-1-1' });
    expect(readerSubject(model, pod)).toMatchObject({ object: { kind: 'Deployment', name: 'api' }, pod });
  });

  it('is nothing for a Secret, whose values are never read', () => {
    const secret = objectKey({ group: '', kind: 'Secret', namespace: 'bank', name: 'api-db' });
    expect(model.objects.has(secret)).toBe(true);
    expect(readerSubject(model, secret)).toBeNull();
  });

  it('gives every pod its status, and opens on the one that is not ready', () => {
    const pods = readerPods(model, named(app('Deployment', 'bank', 'api')), 0);
    expect(pods.map((p) => [p.object.name, p.status, p.notReady])).toEqual([
      ['api-1-0', 'Ready', false],
      ['api-1-1', 'Ready', false],
      ['api-1-2', 'Out of memory', true],
    ]);
  });

  it('says why a pod that has not started has no logs', () => {
    const backup = named(app('Deployment', 'data', 'backup'));
    const [pod] = readerPods(model, backup, 0);
    expect(noLogsLine(model, backup, pod!.object)).toBe(READER.waitingForVolume);
    expect(noLogsLine(model, backup, null)).toBe(READER.noPods);
  });

  it('notes a workload that refers to a Secret', () => {
    expect(usesSecret(model, named(app('Deployment', 'bank', 'api')))).toBe(true);
    expect(usesSecret(model, named(app('Deployment', 'shop', 'web')))).toBe(false);
  });
});

describe('what it writes', () => {
  it('writes the object without managedFields, small maps of plain values on one line', () => {
    const lines = yamlLines({
      apiVersion: 'apps/v1',
      kind: 'Deployment',
      metadata: { name: 'api', namespace: 'bank', managedFields: [{ manager: 'kubectl' }] },
      spec: { template: { metadata: { labels: { app: 'api' } }, spec: { containers: [{ name: 'api', image: 'c:1' }] } } },
    });
    expect(lines).toEqual([
      'apiVersion: apps/v1',
      'kind: Deployment',
      'metadata:',
      '  name: api',
      '  namespace: bank',
      'spec:',
      '  template:',
      '    metadata:',
      '      labels: { app: api }',
      '    spec:',
      '      containers:',
      '        - name: api',
      '          image: c:1',
    ]);
  });

  it('splits a log into its lines and colours them by the words in them', () => {
    expect(logLines('')).toEqual([]);
    expect(logLines('one\n\ntwo\n')).toEqual(['one', '', 'two']);
    expect(['12:00 Killed', '12:00 WARN slow', '12:00 ok'].map(lineTone)).toEqual(['bad', 'warn', '']);
  });
});
