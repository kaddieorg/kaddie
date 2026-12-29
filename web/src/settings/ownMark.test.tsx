import { fireEvent, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { defaultBackend, renderApp, sreConfig, SRECONFIG_PATH, SSAR_PATH } from '../test/harness';

const ROLE = '/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read';
const SYSTEM = '/api/k8s/api/v1/namespaces/kaddie-system';

const argo = (type: string, name: string) => ({ name, annotations: { 'argocd.argoproj.io/tracking-id': `platform:${type}:kaddie-system/${name}` } });
const flux = (name: string) => ({ name, labels: { 'kustomize.toolkit.fluxcd.io/name': 'kaddie', 'kustomize.toolkit.fluxcd.io/namespace': 'flux-system' } });

const pane = () => document.querySelector('.pane')!.textContent!;
const button = (act: string) => document.querySelector<HTMLButtonElement>(`[data-do="${act}"]`);
const box = () => document.querySelector<HTMLTextAreaElement>('#msg')!;
const fields = () => [...document.querySelectorAll('.pane :is(input, textarea, select)')].map((e) => e.id);

/** SREConfig is always marked, so a page that shows its git form has read the mark of its own object. */
const backend = () => {
  const config = sreConfig('Enabled');
  return defaultBackend()
    .on('GET', '/api/proposals', { items: [] })
    .on('GET', SRECONFIG_PATH, { ...config, metadata: { ...config.metadata, ...argo('kaddie.org/SREConfig', 'default') } });
};

describe('Read access', () => {
  const open = async (metadata: object) => {
    const pods = { name: 'pods', kind: 'Pod', namespaced: true, verbs: ['get', 'list', 'watch'] };
    const app = renderApp({
      path: '/settings/scope',
      backend: backend()
        .on('GET', '/api/k8s/api/v1', { groupVersion: 'v1', resources: [pods] })
        .on('GET', '/api/k8s/apis', { groups: [] })
        .on('GET', ROLE, { metadata, rules: [] })
        .on('POST', SSAR_PATH, { status: { allowed: false } }),
    });
    await waitFor(() => expect(button('scopeask:/pods')).toBeTruthy());
    await app.services.data.runState.refresh();
    fireEvent.click(button('scopeask:/pods')!);
    await waitFor(() => expect(box().value).toContain('Grant Kaddie read access to Pod (pods in the core group).'));
  };

  it('does not follow the mark of SREConfig', async () => {
    await open({ name: 'kaddie-agent-read' });
    expect(pane()).not.toMatch(/deployed from git|pull request/);
    expect(pane()).toContain('Kaddie drafts the change and you apply it');
    await waitFor(() => expect(pane()).toContain('You aren’t allowed to apply a change to this role'));
    expect(box().value).toBe('Grant Kaddie read access to Pod (pods in the core group).');
  });

  it.each([
    ['Argo CD (application platform)', argo('rbac.authorization.k8s.io/ClusterRole', 'kaddie-agent-read')],
    ['Flux Kustomization (flux-system/kaddie)', flux('kaddie-agent-read')],
  ])('names %s from the role’s own mark, and asks for a change to the chart’s values', async (owner, metadata) => {
    await open(metadata);
    expect(pane()).toContain(`The role kaddie-agent-read is deployed from git by ${owner}. A change of access is a pull request to the chart’s values.`);
    expect(pane()).toContain('The access changes when it is merged and synced.');
    await waitFor(() => expect(pane()).toContain('You aren’t allowed to send a change of access to a pull request'));
    expect(fields()).toEqual(['scopeq']);
    expect(box().value).toBe(
      'Grant Kaddie read access to Pod (pods in the core group). The role is deployed from git, so propose the change to agentRead.extraResources in the chart’s values.',
    );
  });
});

describe('Limits', () => {
  const TURNS = 'Change the limit “Turns” (budgets.maxTurns in the ConfigMap kaddie-system/kaddie-agent), now 25, to ';
  const STORED = 'Change the limit “Changes kept in the cluster” (spec.hard[count/sreproposals.kaddie.org] in the ResourceQuota kaddie-system/kaddie-proposals), now 1000, to ';
  const IN_GIT = '. It is deployed from git, so propose the change to the chart’s values.';

  const open = async ({ agent = { name: 'kaddie-agent' }, quota = { name: 'kaddie-proposals' } }: { agent?: object; quota?: object }) => {
    const app = renderApp({
      path: '/settings/limits',
      backend: backend()
        .on('GET', `${SYSTEM}/configmaps/kaddie-sessions`, { metadata: { name: 'kaddie-sessions' }, data: { 'config.yaml': 'retentionDays: 30\n' } })
        .on('GET', `${SYSTEM}/configmaps/kaddie-agent`, { metadata: agent, data: { 'config.yaml': 'budgets: { maxTurns: 25 }\n' } })
        .on('GET', `${SYSTEM}/resourcequotas`, { items: [{ metadata: quota, status: { hard: { 'count/sreproposals.kaddie.org': '1000' } } }] }),
    });
    await waitFor(() => expect(button('limit:turns') && button('limit:stored') && button('limit:retention')).toBeTruthy());
    await app.services.data.runState.refresh();
  };
  const asks = async (limit: string, message: string) => {
    fireEvent.click(button(`limit:${limit}`)!);
    await waitFor(() => expect(box()?.value).toBe(message));
  };

  it('does not follow the mark of SREConfig', async () => {
    await open({});
    expect(pane()).not.toMatch(/deployed from git|pull request/);
    expect(pane()).toContain('helm upgrade');
    await asks('turns', TURNS);
  });

  it('names who deploys the ConfigMap, and leaves the caret where the new value goes', async () => {
    await open({ agent: argo('/ConfigMap', 'kaddie-agent') });
    expect(pane()).toContain('Kaddie’s chart is deployed from git by Argo CD (application platform). A change here is a pull request to the chart’s values.');
    expect(pane()).toContain('it drafts the change for you to send to a pull request.');
    expect(pane()).not.toContain('helm upgrade');
    expect(fields()).toEqual([]);
    await asks('turns', TURNS + IN_GIT);
    await waitFor(() => expect([box().selectionStart, box().selectionEnd]).toEqual([TURNS.length, TURNS.length]));
    await asks('stored', STORED);
  });

  it('follows the mark of the ResourceQuota for the limit it holds', async () => {
    await open({ quota: flux('kaddie-proposals') });
    expect(pane()).toContain('Kaddie’s chart is deployed from git by Flux Kustomization (flux-system/kaddie).');
    await asks('stored', STORED + IN_GIT);
    await asks('turns', TURNS);
  });
});
