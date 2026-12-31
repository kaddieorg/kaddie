import { describe, expect, it } from 'vitest';

import { changeRequest, fieldTable, pathCell, renderedFields, requestFields, type Field, type LiveRead } from './fields';

const STRATEGIC = 'application/strategic-merge-patch+json';
const MERGE = 'application/merge-patch+json';

const request = (verb: string, body: unknown, patchType = '', resource = 'deployments') =>
  changeRequest({ verb, apiVersion: 'apps/v1', resource, namespace: 'n', name: 'x', patchType, body: typeof body === 'string' ? body : JSON.stringify(body) });

const read = (object: unknown): LiveRead => ({ state: 'read', object });
const show = (fields: Field[]) => fields.map((f) => [f.path, f.now && (f.now.kind === 'value' ? f.now.text : f.now.kind), f.proposed.kind === 'value' ? f.proposed.text : f.proposed.kind]);

const deployment = {
  spec: {
    replicas: 2,
    template: {
      spec: {
        containers: [
          { name: 'sidecar', resources: { limits: { memory: '64Mi' } } },
          { name: 'checkout', resources: { limits: { memory: '512Mi' } } },
        ],
      },
    },
  },
};

describe('the fields of a request', () => {
  it('names a list element by its name and reads the current value from the element of that name', () => {
    const patch = request('patch', { spec: { template: { spec: { containers: [{ name: 'checkout', resources: { limits: { memory: '768Mi' } } }] } } } }, STRATEGIC);
    expect(show(requestFields(patch, read(deployment)))).toEqual([['spec.template.spec.containers[checkout].resources.limits.memory', '512Mi', '768Mi']]);
  });

  it('says Not set for a field the object does not have, and Removed for one the patch takes out', () => {
    const patch = request('patch', { spec: { paused: true }, metadata: { labels: { team: null } } }, MERGE);
    expect(show(requestFields(patch, read({ metadata: { labels: { team: 'a' } }, spec: {} })))).toEqual([
      ['spec.paused', 'notSet', 'true'],
      ['metadata.labels.team', 'a', 'removed'],
    ]);
  });

  it('shows a list a merge patch replaces as one value, so what it drops can be seen', () => {
    const patch = request('patch', { spec: { template: { spec: { containers: [{ name: 'checkout' }] } } } }, MERGE);
    const [field] = requestFields(patch, read(deployment));
    expect(field?.path).toBe('spec.template.spec.containers');
    expect(field?.now?.kind === 'value' ? field.now.text : '').toContain('sidecar');
    expect(field?.proposed).toEqual({ kind: 'value', text: '[{"name":"checkout"}]' });
  });

  it('shows a list without names whole in a strategic patch', () => {
    const patch = request('patch', { spec: { ports: [{ port: 8080 }] } }, STRATEGIC, 'services');
    expect(show(requestFields(patch, read({ spec: { ports: [{ port: 80 }] } })))).toEqual([['spec.ports', '[{"port":80}]', '[{"port":8080}]']]);
  });

  it('marks a strategic delete of a named element as removed', () => {
    const patch = request('patch', { spec: { template: { spec: { containers: [{ name: 'sidecar', $patch: 'delete' }] } } } }, STRATEGIC);
    const [field] = requestFields(patch, read(deployment));
    expect([field?.path, field?.proposed.kind]).toEqual(['spec.template.spec.containers[sidecar]', 'removed']);
  });

  describe('a strategic delete of a volume mount', () => {
    const PATH = '/var/run/secrets/kaddie/sources/catalog';
    const ROW = `spec.template.spec.containers[tools].volumeMounts[${PATH}]`;
    const mounts = (...volumeMounts: object[]) => ({ spec: { template: { spec: { containers: [{ name: 'tools', volumeMounts }] } } } });
    const patch = (...volumeMounts: object[]) => request('patch', mounts(...volumeMounts), STRATEGIC);
    const gone = { mountPath: PATH, $patch: 'delete' };

    it('is a removed row named by its path, with what the mount is now', () => {
      const live = read(mounts({ name: 'tmp', mountPath: '/tmp' }, { name: 'source-catalog', mountPath: PATH, readOnly: true }));
      expect(show(requestFields(patch(gone), live))).toEqual([[ROW, 'name: source-catalog\nreadOnly: true', 'removed']]);
    });

    it('still says which mount goes when the object isn’t known', () => {
      expect(show(requestFields(patch(gone), null))).toEqual([[ROW, null, 'removed']]);
      expect(show(requestFields(patch(gone), { state: 'unreadable' }))).toEqual([[ROW, 'unknown', 'removed']]);
    });

    it('reads the mount at its path when the volume is mounted twice', () => {
      const live = read(mounts({ name: 'data', mountPath: '/a' }, { name: 'data', mountPath: PATH, subPath: 'b' }));
      expect(show(requestFields(patch({ name: 'data', ...gone }), live))).toEqual([[ROW, 'name: data\nsubPath: b', 'removed']]);
    });

    it('has a row of its own beside a mount the patch sets', () => {
      const rows = show(requestFields(patch(gone, { name: 'tmp', mountPath: '/tmp' }), null));
      expect(rows).toEqual([
        [ROW, null, 'removed'],
        ['spec.template.spec.containers[tools].volumeMounts[tmp].mountPath', null, '/tmp'],
      ]);
    });
  });

  it('quotes the key of a removed entry that is a number', () => {
    const patch = request('patch', { spec: { ports: [{ port: 8080, $patch: 'delete' }] } }, STRATEGIC, 'services');
    expect(show(requestFields(patch, read({ spec: { ports: [{ port: 8080, protocol: 'TCP' }] } })))).toEqual([['spec.ports["8080"]', 'protocol: TCP', 'removed']]);
  });

  it('reads the operations of a JSON patch, leaving its tests out', () => {
    const patch = request(
      'patch',
      [
        { op: 'test', path: '/spec/replicas', value: 2 },
        { op: 'replace', path: '/spec/replicas', value: 3 },
        { op: 'remove', path: '/spec/template/spec/containers/0' },
        { op: 'add', path: '/metadata/annotations/kaddie.org~1note', value: 'x' },
      ],
      'application/json-patch+json',
    );
    const fields = requestFields(patch, read(deployment));
    expect(fields.map((f) => f.path)).toEqual(['spec.replicas', 'spec.template.spec.containers[0]', 'metadata.annotations["kaddie.org/note"]']);
    expect(fields.map((f) => f.proposed.kind)).toEqual(['value', 'removed', 'value']);
  });

  it('leaves what names the object out of a create, and has no Now for one', () => {
    const create = request('create', { apiVersion: 'v1', kind: 'ConfigMap', metadata: { name: 'x', namespace: 'n', labels: { app: 'a' } }, data: { LOG_LEVEL: 'debug' }, list: ['a', 'b'] });
    expect(show(requestFields(create, null))).toEqual([
      ['metadata.labels.app', null, 'a'],
      ['data.LOG_LEVEL', null, 'debug'],
      ['list[0]', null, 'a'],
      ['list[1]', null, 'b'],
    ]);
  });

  it('never shows a value of a Secret, current or proposed', () => {
    const create = request('create', { apiVersion: 'v1', kind: 'Secret', metadata: { name: 'x', annotations: { a: 'c2VjcmV0' } }, stringData: { password: 'hunter2' } }, '', 'secrets');
    expect(JSON.stringify(requestFields(create, null))).not.toMatch(/hunter2|c2VjcmV0/);
    const patch = request('patch', { data: { password: 'aHVudGVyMg==' } }, MERGE, 'secrets');
    expect(show(requestFields(patch, read({ data: { password: 'b2xk' } })))).toEqual([['data.password', 'withheld', 'withheld']]);
  });

  it('says it is checking until the object is read, and nothing it does not know after', () => {
    const patch = request('patch', { spec: { replicas: 3 } }, MERGE);
    const now = (live: LiveRead) => requestFields(patch, live)[0]?.now?.kind;
    expect([now({ state: 'loading' }), now({ state: 'unreadable' }), now({ state: 'absent' })]).toEqual(['checking', 'unknown', 'notSet']);
  });

  it('has no table for a delete or a body that is not JSON', () => {
    expect(requestFields(request('delete', ''), null)).toEqual([]);
    expect(requestFields(request('patch', '{', MERGE), null)).toEqual([]);
  });
});

const field = (path: string): Field => ({ path, now: null, proposed: { kind: 'value', text: '1' } });

describe('the rows of a rendered request', () => {
  const diff = [
    { path: 'apiVersion', after: '"apps/v1"' },
    { path: 'kind', after: '"Deployment"' },
    { path: 'metadata.name', after: '"x"' },
    { path: 'metadata.namespace', after: '"n"' },
    { path: 'metadata.labels.app', after: '"x"' },
    { path: 'spec.replicas', after: '2' },
  ];
  const rendered = { diff, live: { state: 'Missing', noEffect: false, liveOnly: [] } } as unknown as Parameters<typeof renderedFields>[1];

  it('leaves out what the line of a create already says', () => {
    expect(renderedFields(request('create', {}), rendered).map((f) => f.path)).toEqual(['metadata.labels.app', 'spec.replicas']);
  });

  it('keeps every row of a patch', () => {
    expect(renderedFields(request('patch', {}, MERGE), rendered)).toHaveLength(6);
  });
});

describe('the table of a request', () => {
  const nine = Array.from({ length: 9 }, (_, i) => field(`spec.f${i}`));

  it('shows six rows of more than eight fields until all are asked for', () => {
    expect(fieldTable(nine, false).rows).toHaveLength(6);
    expect(fieldTable(nine, false).toggle).toBe('Show all 9 fields');
    expect(fieldTable(nine, true).rows).toHaveLength(9);
    expect(fieldTable(nine, true).toggle).toBe('Show fewer fields');
    expect(fieldTable(nine.slice(0, 8), false)).toMatchObject({ toggle: null, rows: { length: 8 } });
  });

  it('writes a long shared path once, as a heading, when that saves at least 48 characters', () => {
    const shared = ['spec.template.spec.containers[web].resources.requests.cpu', 'spec.template.spec.containers[web].resources.requests.memory'].map(field);
    expect(fieldTable(shared, false).rows.map((r) => [r.kind, r.depth, r.label])).toEqual([
      ['group', 0, 'spec.template.spec.containers[web].resources.requests'],
      ['field', 1, 'cpu'],
      ['field', 1, 'memory'],
    ]);
  });

  it('keeps a short table a plain list of paths', () => {
    expect(fieldTable([field('metadata.labels.team'), field('metadata.labels.env')], false).rows.map((r) => r.label)).toEqual(['metadata.labels.team', 'metadata.labels.env']);
  });

  it('splits a label into the shared part and the field, keeping a bracketed key whole', () => {
    expect(pathCell('spec.template.replicas')).toEqual({ parent: 'spec.template.', leaf: 'replicas' });
    expect(pathCell('metadata.annotations["a.b/c"]')).toEqual({ parent: 'metadata.', leaf: 'annotations["a.b/c"]' });
    expect(pathCell('data')).toEqual({ parent: '', leaf: 'data' });
  });
});

describe('a file in a ConfigMap', () => {
  const patch = changeRequest({
    verb: 'patch',
    apiVersion: 'v1',
    resource: 'configmaps',
    namespace: 'kaddie-system',
    name: 'kaddie-sessions',
    patchType: STRATEGIC,
    body: JSON.stringify({ data: { 'config.yaml': 'budgets:\n  runs: 15\n  turns: 20\n' } }),
  });

  it('shows only the lines that differ from the file as it is', () => {
    const now = { data: { 'config.yaml': 'budgets:\n  runs: 10\n  turns: 20\n' } };
    expect(show(requestFields(patch, read(now)))).toEqual([['data["config.yaml"]', 'runs: 10', 'runs: 15']]);
  });

  it('says Not set where lines are only added', () => {
    const now = { data: { 'config.yaml': 'budgets:\n  turns: 20\n' } };
    expect(show(requestFields(patch, read(now)))).toEqual([['data["config.yaml"]', 'notSet', 'runs: 15']]);
  });
});
