import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { DependentsGraph, GraphNode, ResourceType } from '../../api/resources';
import { parseSearch, resolveSearch } from './model';
import { apiError, defaultBackend, kubeForbidden, renderApp, summary, type FakeBackend } from '../../test/harness';
import { NAME, proposal, reviewBackend } from '../proposals/fixtures';
import { statusLine } from './model';

const node = (kind: string, resource: string, name: string, over: Partial<GraphNode> = {}): GraphNode => ({
  group: kind === 'Pod' || kind === 'Service' ? '' : kind === 'PodDisruptionBudget' ? 'policy' : kind === 'HorizontalPodAutoscaler' ? 'autoscaling' : 'apps',
  version: 'v1',
  resource,
  kind,
  namespace: 'prod',
  name,
  state: 'ok',
  ...over,
});

const emptyGraph = (root: GraphNode): DependentsGraph => ({
  root,
  owners: [],
  controlled: [],
  services: [],
  podDisruptionBudgets: [],
  horizontalPodAutoscalers: [],
  gaps: [],
});

const POD = '/api/k8s/api/v1/namespaces/prod/pods/web-1';
const GRAPH = '/api/resources/core/v1/pods/prod/web-1/graph';
const LOG = `${POD}/log`;

const pod = {
  apiVersion: 'v1',
  kind: 'Pod',
  metadata: {
    name: 'web-1',
    namespace: 'prod',
    labels: { app: 'web' },
    creationTimestamp: '2026-12-06T10:00:00Z',
    managedFields: [{ manager: 'kubelet', operation: 'Update' }],
  },
  spec: { nodeName: 'n1', containers: [{ name: 'app' }, { name: 'sidecar' }] },
  status: { phase: 'Running', containerStatuses: [{ ready: true, restartCount: 3 }, { ready: false, restartCount: 0, state: { waiting: { reason: 'CrashLoopBackOff' } } }] },
};

function podBackend(g: DependentsGraph = emptyGraph(node('Pod', 'pods', 'web-1'))): FakeBackend {
  return defaultBackend()
    .on('GET', POD, pod)
    .on('GET', GRAPH, g)
    .on('GET', '/api/k8s/api/v1/namespaces/prod/events', { items: [{ metadata: { uid: 'e1' }, type: 'Warning', reason: 'BackOff', message: 'Back-off restarting <b>failed</b>', count: 4, lastTimestamp: '2026-12-06T10:05:00Z' }] })
    .on('GET', LOG, () => new Response('first line\nsecond line\n', { headers: { 'Content-Type': 'text/plain' } }))
    .on('GET', '/api/proposals', { items: [] });
}

const open = (b: FakeBackend, path = '/resources/core/v1/pods/prod/web-1') => renderApp({ path, backend: b });

describe('resource view (UT25, UT26)', () => {
  it('shows the summary, the status line, labels, events with the one hour note, and the viewer-read note on the YAML', async () => {
    open(podBackend());
    expect(await screen.findByRole('heading', { level: 1, name: 'Resource view' })).toBeTruthy();
    const summaryRegion = await screen.findByRole('region', { name: 'Summary' });
    expect(summaryRegion.textContent).toContain('Running, 1/2 containers ready, 3 restarts, waiting: CrashLoopBackOff, on n1');
    expect(summaryRegion.textContent).toContain('app=web');
    const yaml = await screen.findByRole('region', { name: 'YAML' });
    expect(yaml.textContent).toMatch(/not redacted/);
    expect(yaml.textContent).toMatch(/managedFields \(1 entries, folded\)/);
    const events = await screen.findByRole('region', { name: 'Events' });
    expect(events.textContent).toMatch(/about an hour/);
    expect(await within(events).findByText(/Back-off restarting <b>failed<\/b>/)).toBeTruthy();
    const link = within(events).getByRole('link', { name: 'sessions that touched this object' });
    expect(decodeURIComponent(link.getAttribute('href') ?? '')).toBe('/sessions?object=/Pod/prod/web-1');
  });

  it('draws the dependents panel from the graph endpoint, owners as links', async () => {
    const root = node('Deployment', 'deployments', 'web');
    const g: DependentsGraph = {
      ...emptyGraph(root),
      owners: [node('ReplicaSet', 'replicasets', 'web-abc')],
      controlled: [node('ReplicaSet', 'replicasets', 'web-abc')],
      services: [node('Service', 'services', 'web-svc')],
      podDisruptionBudgets: [node('PodDisruptionBudget', 'poddisruptionbudgets', 'web-pdb')],
      horizontalPodAutoscalers: [node('HorizontalPodAutoscaler', 'horizontalpodautoscalers', 'web-hpa')],
    };
    const b = defaultBackend()
      .on('GET', '/api/k8s/apis/apps/v1/namespaces/prod/deployments/web', { apiVersion: 'apps/v1', kind: 'Deployment', metadata: { name: 'web', namespace: 'prod' }, spec: { replicas: 3 }, status: { readyReplicas: 2, updatedReplicas: 3, availableReplicas: 2 } })
      .on('GET', '/api/resources/apps/v1/deployments/prod/web/graph', g)
      .on('GET', '/api/k8s/api/v1/namespaces/prod/events', { items: [] })
      .on('GET', '/api/proposals', { items: [] });
    open(b, '/resources/apps/v1/deployments/prod/web');
    const dep = await screen.findByRole('region', { name: 'Dependents' });
    for (const [title, name] of [
      ['Controlled objects', 'ReplicaSet prod/web-abc'],
      ['Services selecting its pods', 'Service prod/web-svc'],
      ['PodDisruptionBudgets covering its pods', 'PodDisruptionBudget prod/web-pdb'],
      ['HorizontalPodAutoscalers targeting it', 'HorizontalPodAutoscaler prod/web-hpa'],
    ] as const) {
      const sec = within(dep).getByRole('region', { name: title });
      expect(within(sec).getByRole('link', { name }).getAttribute('href')).toMatch(/^\/resources\//);
    }
    expect((await screen.findByRole('region', { name: 'Summary' })).textContent).toContain('2/3 ready, 3 updated, 2 available');
    const chain = within(screen.getByRole('region', { name: 'Summary' })).getByRole('link', { name: 'ReplicaSet prod/web-abc' });
    expect(chain.getAttribute('href')).toBe('/resources/apps/v1/replicasets/prod/web-abc');
  });

  it('UT25 a reference the viewer cannot read, or that is gone, is a label and the page still renders', async () => {
    const g: DependentsGraph = {
      ...emptyGraph(node('Pod', 'pods', 'web-1')),
      owners: [node('ReplicaSet', 'replicasets', 'web-abc', { state: 'no-access' })],
      controlled: [node('Pod', 'pods', 'old-pod', { state: 'not-found' })],
      gaps: [{ what: 'services', reason: 'no access' }],
    };
    open(podBackend(g));
    const dep = await screen.findByRole('region', { name: 'Dependents' });
    expect(within(dep).getAllByText('(no access)').length).toBeGreaterThan(0);
    expect(within(dep).getByText('(not found)')).toBeTruthy();
    expect(within(dep).queryByRole('link', { name: 'ReplicaSet prod/web-abc' })).toBeNull();
    expect(within(dep).queryByRole('link', { name: 'Pod prod/old-pod' })).toBeNull();
    expect(dep.textContent).toMatch(/Could not read services: no access/);
  });

  it('UT25 an object that no longer exists is a not-found label, with events and agent activity still shown', async () => {
    const b = podBackend();
    b.on('GET', POD, () => new Response(JSON.stringify({ kind: 'Status', reason: 'NotFound', code: 404, message: 'pods "web-1" not found' }), { status: 404, headers: { 'Content-Type': 'application/json' } }));
    open(b);
    expect(await screen.findByText('(not found)')).toBeTruthy();
    expect(await screen.findByRole('region', { name: 'Events' })).toBeTruthy();
    expect(screen.getByRole('region', { name: 'Agent activity' })).toBeTruthy();
    expect(screen.queryByRole('region', { name: 'YAML' })).toBeNull();
  });

  it('UT26 a deep link the viewer cannot read shows the permission message, not a blank page', async () => {
    const b = podBackend().on('GET', POD, kubeForbidden('get', 'pods', '', 'prod'));
    open(b);
    const alert = await screen.findByText(/You lack get on pods in prod/);
    expect(alert).toBeTruthy();
    expect(screen.getByText(/kubectl auth can-i get pods -n prod/)).toBeTruthy();
    expect(screen.getByRole('heading', { level: 1, name: 'Resource view' })).toBeTruthy();
  });

  it('has no write controls of any kind', async () => {
    open(podBackend());
    await screen.findByRole('region', { name: 'Logs' });
    await screen.findByRole('region', { name: 'Ask the agent' });
    const names = [...screen.getAllByRole('button'), ...screen.queryAllByRole('menuitem')].map((e) => e.textContent ?? '');
    for (const n of names) expect(n).not.toMatch(/edit|scale|restart|delete|cordon|drain|apply|patch|evict|rollback|save/i);
    expect(screen.queryByRole('textbox', { name: /yaml/i })).toBeNull();
    expect(document.querySelector('textarea[name], [contenteditable="true"]')).toBeNull();
  });

  it('logs never ask for more than 1000 lines and say which container', async () => {
    const b = podBackend();
    open(b);
    const logs = await screen.findByRole('region', { name: 'Logs' });
    expect(await within(logs).findByText(/first line/)).toBeTruthy();
    expect(b.callsTo('GET', LOG)[0]!.search.get('tailLines')).toBe('200');
    expect(b.callsTo('GET', LOG)[0]!.search.get('container')).toBe('app');
    const tail = within(logs).getByLabelText(/Tail lines/) as HTMLInputElement;
    fireEvent.change(tail, { target: { value: '5000' } });
    await waitFor(() => expect(b.callsTo('GET', LOG).at(-1)!.search.get('tailLines')).toBe('1000'));
    expect(tail.value).toBe('1000');
    fireEvent.change(within(logs).getByLabelText('Container'), { target: { value: 'sidecar' } });
    await waitFor(() => expect(b.callsTo('GET', LOG).at(-1)!.search.get('container')).toBe('sidecar'));
    fireEvent.click(within(logs).getByLabelText(/Previous container/));
    await waitFor(() => expect(b.callsTo('GET', LOG).at(-1)!.search.get('previous')).toBe('true'));
    for (const c of b.callsTo('GET', LOG)) expect(Number(c.search.get('tailLines'))).toBeLessThanOrEqual(1000);
  });

  it('follow reads the viewer\'s pods/log with follow=true', async () => {
    const b = podBackend();
    open(b);
    const logs = await screen.findByRole('region', { name: 'Logs' });
    fireEvent.click(within(logs).getByLabelText('Follow'));
    await waitFor(() => expect(b.callsTo('GET', LOG).at(-1)!.search.get('follow')).toBe('true'));
  });

  it('agent activity lists sessions for the object, most recent first, with the run summary under the model badge, and open proposals', async () => {
    const b = podBackend();
    b.on('GET', '/api/sessions', (c) => {
      expect(c.search.get('object')).toBe('/Pod/prod/web-1');
      return {
        sessions: [
          summary({ id: 'ses_old', title: 'older', lastActivityAt: '2026-12-01T00:00:00Z' }),
          summary({ id: 'ses_new', title: 'newer', lastActivityAt: '2026-12-05T00:00:00Z', lastRun: { id: 'r', outcome: 'Completed', reason: 'Message', endedAt: '2026-12-05T00:00:00Z', summary: 'It was the image tag.' } }),
        ],
      };
    });
    const p = proposal({ spec: { api: { requests: [{ verb: 'patch', apiVersion: 'v1', resource: 'pods', namespace: 'prod', name: 'web-1', patchType: 'application/merge-patch+json', body: '{}' }] } } });
    b.on('GET', '/api/proposals', { items: [{ proposal: p, static: [], renderFailed: false, highRisk: false }] });
    open(b);
    const act = await screen.findByRole('region', { name: 'Agent activity' });
    const links = await within(act).findAllByRole('link', { name: /newer|older/ });
    expect(links.map((l) => l.textContent)).toEqual(['newer', 'older']);
    expect(within(act).getByText(/It was the image tag\./).closest('[data-model-generated="true"]')).toBeTruthy();
    expect(await within(act).findByRole('link', { name: NAME })).toBeTruthy();
  });

  it('ask the agent pre-fills the first template', async () => {
    open(podBackend());
    const ask = await screen.findByRole('region', { name: 'Ask the agent' });
    expect((within(ask).getByRole('textbox') as HTMLTextAreaElement).value).toBe('Investigate Pod prod/web-1: ');
  });

  it('the search box resolves a kind through discovery and opens the resource', async () => {
    const b = podBackend()
      .on('GET', '/api/k8s/api/v1', { resources: [{ name: 'pods', kind: 'Pod', namespaced: true }, { name: 'nodes', kind: 'Node', namespaced: false }] })
      .on('GET', '/api/k8s/apis', { groups: [{ name: 'apps', preferredVersion: { groupVersion: 'apps/v1', version: 'v1' } }] })
      .on('GET', '/api/k8s/apis/apps/v1', { resources: [{ name: 'deployments', kind: 'Deployment', namespaced: true }] })
      .on('GET', '/api/resources/apps/v1/deployments/prod/web/graph', emptyGraph(node('Deployment', 'deployments', 'web')))
      .on('GET', '/api/k8s/apis/apps/v1/namespaces/prod/deployments/web', { apiVersion: 'apps/v1', kind: 'Deployment', metadata: { name: 'web', namespace: 'prod' } });
    open(b);
    const box = await screen.findByRole('searchbox', { name: 'Find an object' });
    fireEvent.change(box, { target: { value: 'deployment prod/web' } });
    fireEvent.click(screen.getByRole('button', { name: 'Go' }));
    await waitFor(() => expect(b.callsTo('GET', '/api/k8s/apis/apps/v1/namespaces/prod/deployments/web')).toHaveLength(1));
  });
});

describe('the dependents panel in the proposal review', () => {
  it('shows one panel per targeted object, as the viewer, and never gates the review', async () => {
    const b = reviewBackend()
      .on('GET', '/api/resources/apps/v1/deployments/prod/web/graph', { ...emptyGraph(node('Deployment', 'deployments', 'web')), services: [node('Service', 'services', 'web-svc')] })
      .on('GET', '/api/resources/apps/v1/deployments/prod/api/graph', emptyGraph(node('Deployment', 'deployments', 'api')));
    renderApp({ path: `/proposals/${NAME}`, backend: b });
    const sec = await screen.findByRole('region', { name: 'Dependents of the targeted objects' });
    expect(await within(sec).findByRole('link', { name: 'Service prod/web-svc' })).toBeTruthy();
    expect(within(sec).getAllByRole('region', { name: 'Dependents' })).toHaveLength(2);
    await waitFor(() => expect((screen.getByRole('button', { name: 'Execute' }) as HTMLButtonElement).disabled).toBe(false));
  });

  it('a graph that cannot be read is a note, not a failure of the review', async () => {
    const b = reviewBackend().on('GET', /\/graph$/, () => apiError(502, 'UpstreamError', 'down'));
    renderApp({ path: `/proposals/${NAME}`, backend: b });
    const sec = await screen.findByRole('region', { name: 'Dependents of the targeted objects' });
    expect((await within(sec).findAllByText(/Dependents are unavailable/)).length).toBe(2);
    await waitFor(() => expect((screen.getByRole('button', { name: 'Execute' }) as HTMLButtonElement).disabled).toBe(false));
  });
});

describe('model', () => {
  it('statusLine covers the kinds of §6.5 and nothing else', () => {
    const line = (apiVersion: string, kind: string, spec: object = {}, status: object = {}) => statusLine({ apiVersion, kind, spec: spec as Record<string, unknown>, status: status as Record<string, unknown> });
    expect(line('apps/v1', 'StatefulSet', { replicas: 3 }, { readyReplicas: 3, updatedReplicas: 3 })).toBe('3/3 ready, 3 updated');
    expect(line('batch/v1', 'Job', { completions: 2 }, { active: 1, succeeded: 1 })).toBe('1 active, 1 succeeded, 0 failed of 2 completions');
    expect(line('v1', 'Namespace', {}, { phase: 'Active' })).toBe('Active');
    expect(line('v1', 'Node', {}, { conditions: [{ type: 'Ready', status: 'True' }] })).toBe('Ready: True');
    expect(line('v1', 'Service', { type: 'ClusterIP', clusterIP: '10.0.0.1', ports: [{ port: 80 }] })).toBe('ClusterIP, cluster IP 10.0.0.1, ports 80/TCP');
    expect(line('policy/v1', 'PodDisruptionBudget', {}, { currentHealthy: 2, desiredHealthy: 2, disruptionsAllowed: 1 })).toBe('2 healthy of 2 desired, 1 disruptions allowed');
    expect(line('example.org/v1', 'Service')).toBeNull();
    expect(line('v1', 'ConfigMap')).toBeNull();
  });

  it('parses both search forms and resolves kinds', () => {
    expect(parseSearch('Pod prod/web-1')).toEqual({ kind: 'pod', namespace: 'prod', name: 'web-1' });
    expect(parseSearch('node/worker-1')).toEqual({ kind: 'node', namespace: '', name: 'worker-1' });
    expect(parseSearch('pod')).toBeNull();
    expect(parseSearch('pod a/b/c')).toBeNull();
    const types: ResourceType[] = [
      { group: '', version: 'v1', resource: 'pods', kind: 'Pod', namespaced: true, names: ['pods', 'pod', 'po'], preferred: true },
      { group: '', version: 'v1', resource: 'nodes', kind: 'Node', namespaced: false, names: ['nodes', 'node'], preferred: true },
    ];
    expect(resolveSearch({ kind: 'po', namespace: 'prod', name: 'x' }, types)).toMatchObject({ ok: true, target: { resource: 'pods' } });
    expect(resolveSearch({ kind: 'pod', namespace: '', name: 'x' }, types)).toMatchObject({ ok: false });
    expect(resolveSearch({ kind: 'node', namespace: 'prod', name: 'x' }, types)).toMatchObject({ ok: false });
    expect(resolveSearch({ kind: 'widget', namespace: '', name: 'x' }, types)).toMatchObject({ ok: false });
  });
});
