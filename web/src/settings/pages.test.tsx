import { fireEvent, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { defaultBackend, kubeForbidden, renderApp } from '../test/harness';

const ROLE = '/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read';
const kind = (name: string, kind_: string, verbs = ['get', 'list', 'watch']) => ({ name, kind: kind_, namespaced: true, verbs });
const group = (name: string) => ({ name, versions: [{ groupVersion: `${name}/v1`, version: 'v1' }], preferredVersion: { groupVersion: `${name}/v1`, version: 'v1' } });

const GROUPS: Record<string, ReturnType<typeof kind>[]> = {
  apps: [kind('deployments', 'Deployment'), kind('statefulsets', 'StatefulSet'), kind('deployments/scale', 'Scale', ['get'])],
  'rbac.authorization.k8s.io': [kind('roles', 'Role')],
  'kaddie.org': [kind('sreproposals', 'SREProposal'), kind('sretriggers', 'SRETrigger')],
};

/** Discovery of a small cluster, a role that reads pods, logs and Deployments, and no change open. */
function cluster() {
  const backend = defaultBackend()
    .on('GET', '/api/proposals', { items: [] })
    .on('GET', '/api/k8s/api/v1', { groupVersion: 'v1', resources: [kind('pods', 'Pod'), kind('secrets', 'Secret'), kind('bindings', 'Binding', ['create'])] })
    .on('GET', '/api/k8s/apis', { groups: Object.keys(GROUPS).map(group) })
    .on('GET', ROLE, {
      rules: [
        { apiGroups: [''], resources: ['pods'], verbs: ['get', 'list'] },
        { apiGroups: [''], resources: ['pods/log'], verbs: ['get'] },
        { apiGroups: ['apps'], resources: ['deployments'], verbs: ['get', 'list', 'watch'] },
        { apiGroups: ['apps'], resources: ['statefulsets'], verbs: ['list'], resourceNames: ['one'] },
      ],
    });
  for (const [name, resources] of Object.entries(GROUPS)) backend.on('GET', `/api/k8s/apis/${name}/v1`, { groupVersion: `${name}/v1`, resources });
  return backend;
}

const all = (selector: string) => [...document.querySelectorAll<HTMLElement>(selector)];
const rows = () => all('.rows.kinds > li').map((li) => [li.querySelector('b')!.textContent, li.querySelector('.reads')!.textContent, li.querySelector('.act')?.textContent ?? '']);
const click = (act: string) => fireEvent.click(document.querySelector(`[data-do="${act}"]`)!);
const pane = () => document.querySelector('.pane')!.textContent!;

describe('Read access', () => {
  it('lists each listable kind, with a button only where Kaddie could ask for the change', async () => {
    renderApp({ path: '/settings/scope', backend: cluster() });
    await waitFor(() => expect(rows()).toHaveLength(8));
    expect(rows()).toEqual([
      ['Pod', 'Can read', 'Remove access'],
      ['Pod logs', 'Can read', ''],
      ['Secret', 'Can’t read', ''],
      ['Deployment', 'Can read', 'Remove access'],
      ['StatefulSet', 'Can’t read', 'Grant access'],
      ['SREProposal', 'Can’t read', 'Grant access'],
      ['SRETrigger', 'Can’t read', ''],
      ['Role', 'Can’t read', ''],
    ]);
  });

  it('shows what each tab names, and what the filter matches within it', async () => {
    renderApp({ path: '/settings/scope', backend: cluster() });
    await waitFor(() => expect(rows()).toHaveLength(8));
    click('scopef:yes');
    expect(rows().map((r) => r[0])).toEqual(['Pod', 'Pod logs', 'Deployment']);
    fireEvent.change(document.getElementById('scopeq')!, { target: { value: 'apps' } });
    expect(rows().map((r) => r[0])).toEqual(['Deployment']);
    click('scopef:no');
    expect(rows().map((r) => r[0])).toEqual(['StatefulSet']);
    fireEvent.change(document.getElementById('scopeq')!, { target: { value: 'nothing' } });
    expect(pane()).toContain('No kind matches “nothing”.');
  });

  it('writes the request into a new conversation and sends nothing', async () => {
    const backend = cluster();
    renderApp({ path: '/settings/scope', backend });
    await waitFor(() => expect(rows()).toHaveLength(8));
    click('scopeask:apps/statefulsets');
    await waitFor(() => expect(document.querySelector<HTMLTextAreaElement>('#msg')!.value).toBe('Grant Kaddie read access to StatefulSet (statefulsets in apps).'));
    expect(backend.callsTo('POST', /\/api\/sessions/)).toHaveLength(0);
  });
});

describe('Tools', () => {
  it('says in one line that the tools can’t be listed when kaddie-ui has no such route', async () => {
    renderApp({ path: '/settings/tools', backend: defaultBackend().on('GET', '/api/proposals', { items: [] }) });
    await waitFor(() => expect(pane()).toContain('This version of Kaddie can’t list its tools here yet.'));
    expect(document.querySelector('.pane [role=alert]')).toBeNull();
    expect(all('.pane h2').map((h) => h.textContent)).toEqual(['Sources']);
  });

  it('shows three steps with a Secret and two without', async () => {
    renderApp({ path: '/settings/tools', backend: defaultBackend().on('GET', '/api/proposals', { items: [] }) });
    await waitFor(() => expect(document.querySelector('[data-do=srcadd]')).toBeTruthy());
    click('srcadd');
    fireEvent.change(document.getElementById('src-name')!, { target: { value: 'loki' } });
    fireEvent.change(document.getElementById('src-url')!, { target: { value: 'https://loki.example.com/mcp' } });
    const steps = () => all('.todo > li b').map((b) => b.textContent);
    expect(steps()).toEqual(['Create the Secret', 'Add this to your chart values', 'Run your helm upgrade for Kaddie']);
    expect(document.querySelector('[data-do=srcask]')!.textContent).toBe('Have Kaddie do steps 2 and 3');
    click('srcset:auth:none');
    expect(steps()).toEqual(['Add this to your chart values', 'Run your helm upgrade for Kaddie']);
    expect(document.querySelector('[data-do=srcask]')!.textContent).toBe('Have Kaddie do it');
  });
});

describe('Limits', () => {
  const configMap = (yaml: string) => ({ data: { 'config.yaml': yaml } });
  const system = '/api/k8s/api/v1/namespaces/kaddie-system';
  const values = () => all('.rows.limits > li').map((li) => `${li.querySelector('b')!.textContent}: ${li.querySelector('.num')!.textContent}`);

  it('reads each number from its ConfigMap and the count from the quota', async () => {
    const backend = defaultBackend()
      .on('GET', '/api/proposals', { items: [] })
      .on('GET', `${system}/configmaps/kaddie-sessions`, configMap('proposals: { expirySeconds: 0 }\nproposalRetention: { retention: 720h }\nbudgets: { global: { maxConcurrentRuns: 4 } }\n'))
      .on('GET', `${system}/configmaps/kaddie-agent`, configMap('budgets: { maxTurns: 25 }\n'))
      .on('GET', `${system}/resourcequotas`, {
        items: [{ metadata: { name: 'kaddie-proposals' }, status: { hard: { 'count/sreproposals.kaddie.org': '1000' }, used: { 'count/sreproposals.kaddie.org': '37' } } }],
      });
    renderApp({ path: '/settings/limits', backend });
    await waitFor(() => expect(values()).toHaveLength(12));
    expect(values()).toContain('Runs at the same time: 4');
    expect(values()).toContain('Turns: 25');
    expect(values()).toContain('Open changes expire after: Never');
    expect(values()).toContain('Closed changes are deleted after: 30 days');
    expect(values()).toContain('Changes kept in the cluster: 37 of 1,000');
  });

  it('says once that the ConfigMaps can’t be read, and keeps what comes from elsewhere', async () => {
    const backend = defaultBackend()
      .on('GET', '/api/proposals', { items: [] })
      .on('GET', /\/configmaps\//, () => kubeForbidden('get', 'configmaps', '', 'kaddie-system'))
      .on('GET', `${system}/resourcequotas`, { items: [] });
    renderApp({ path: '/settings/limits', backend });
    await waitFor(() => expect(pane()).toContain('You don’t have permission to get configmaps'));
    expect(pane().match(/You don’t have permission/g)).toHaveLength(1);
    expect(all('.pane h2').map((h) => h.textContent)).toEqual(['Proposal retention']);
    await waitFor(() => expect(values()).toEqual(['Open changes expire after: Never']));
  });
});
