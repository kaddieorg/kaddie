import { waitFor } from '@testing-library/react';
import { expect, it } from 'vitest';

import { defaultBackend, kubeForbidden, renderApp } from '../test/harness';

const DEPLOYMENTS = '/api/k8s/apis/apps/v1/namespaces/kaddie-system/deployments';

const deployment = (name: string, ready: number) => ({ metadata: { name }, spec: { replicas: 1 }, status: { readyReplicas: ready } });
const pane = () => document.querySelector('.pane')!.textContent!;
const rows = () => [...document.querySelectorAll('.pane .rows > li')].map((li) => li.textContent);
const open = (answer: object | (() => Response)) =>
  renderApp({ path: '/settings/system', backend: defaultBackend().on('GET', '/api/proposals', { items: [] }).on('GET', DEPLOYMENTS, answer) });

it('lists kaddie-git-adapter after the other parts, with what it does and how much of it is ready', async () => {
  open({ items: [deployment('kaddie-git-adapter', 0), deployment('kaddie-ui', 1)] });
  await waitFor(() => expect(rows()).toHaveLength(2));
  expect(rows()[1]).toBe('kaddie-git-adapterRenders changes to files in git and opens their pull requests0 of 1 ready');
  expect(pane()).toContain('1 part of Kaddie isn’t fully ready.');
});

it('says so when the viewer may not read the Deployments', async () => {
  open(() => kubeForbidden('list', 'deployments', 'apps', 'kaddie-system'));
  await waitFor(() => expect(pane()).toContain('You don’t have permission to list deployments.apps in the namespace kaddie-system'));
  expect(rows()).toEqual([]);
  expect(pane()).not.toContain('Every part of Kaddie is ready.');
});
