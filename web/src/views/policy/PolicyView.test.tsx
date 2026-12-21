import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { Builtins } from '../../api/policy';
import { apiError, defaultBackend, renderApp, SRECONFIG_PATH, kubeForbidden } from '../../test/harness';

const BUILTINS: Builtins = {
  version: '1',
  groups: [
    {
      name: 'System integrity',
      protections: [
        { id: 'KaddieGroup', summary: 'any request in the kaddie.org API group', explanation: 'touches a Kaddie resource' },
        { id: 'RBAC', summary: 'roles and bindings', explanation: 'could grant access' },
      ],
    },
    { name: 'Sensitive data', protections: [{ id: 'Secret', summary: 'any Secret', explanation: 'its data could be read or replaced' }] },
  ],
};

const backend = () => defaultBackend().on('GET', '/api/policy/builtins', BUILTINS);

describe('policy viewer (T10.4)', () => {
  it('lists the protections in the catalogue order and groups, each marked not removable, with no editor', async () => {
    renderApp({ path: '/policy', backend: backend() });
    expect(await screen.findByRole('heading', { level: 1, name: 'Policy viewer' })).toBeTruthy();
    await screen.findByRole('heading', { level: 2, name: 'System integrity' });
    expect(screen.getAllByRole('heading', { level: 2 }).map((h) => h.textContent)).toEqual(['System integrity', 'Sensitive data']);
    expect(screen.getAllByRole('heading', { level: 3 }).map((h) => h.querySelector('code')?.textContent)).toEqual(['KaddieGroup', 'RBAC', 'Secret']);
    expect(screen.getAllByText('not removable')).toHaveLength(3);
    expect(screen.getByText(/Protections version/).textContent).toContain('1');
    expect(screen.getByText(/belong in the cluster’s admission policies/)).toBeTruthy();
    expect(document.querySelectorAll('.view input, .view textarea, .view select, .view form, .view button')).toHaveLength(0);
    expect(screen.queryByText('GitOps repositories')).toBeNull();
  });

  it('gives each protection an anchor, and /policy/{id} scrolls to and highlights it', async () => {
    const scrolled: string[] = [];
    const original = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = function (this: Element) {
      scrolled.push(this.id);
    };
    try {
      renderApp({ path: '/policy/RBAC', backend: backend() });
      const target = await screen.findByRole('region', { name: 'RBAC' });
      expect(target.id).toBe('protection-RBAC');
      expect(target.className).toContain('protection-target');
      expect(target.getAttribute('aria-current')).toBe('location');
      expect(screen.getByRole('region', { name: 'Secret' }).className).not.toContain('protection-target');
      expect(scrolled).toContain('protection-RBAC');
      expect(screen.queryByText(/No such protection/)).toBeNull();
    } finally {
      Element.prototype.scrollIntoView = original;
    }
  });

  it('says clearly when the protection does not exist, and still lists the real ones', async () => {
    renderApp({ path: '/policy/NoSuchThing', backend: backend() });
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toContain('No such protection: NoSuchThing');
    expect(screen.getByRole('region', { name: 'KaddieGroup' })).toBeTruthy();
    expect(document.querySelector('.protection-target')).toBeNull();
  });

  it('shows the GitOps repositories only when SREConfig sets them', async () => {
    const b = backend().on('GET', SRECONFIG_PATH, {
      apiVersion: 'kaddie.org/v1alpha1',
      kind: 'SREConfig',
      metadata: { name: 'default' },
      spec: { mode: 'Enabled', repositories: [{ name: 'infra', targetBranch: 'main', protectedPaths: ['clusters/prod/**'], deployPaths: [{ name: 'apps', path: 'apps/prod', tool: 'Kustomize' }] }] },
    });
    renderApp({ path: '/policy', backend: b });
    const table = await screen.findByRole('region', { name: 'GitOps repositories' });
    expect(within(table).getByText('infra')).toBeTruthy();
    expect(within(table).getByText('main')).toBeTruthy();
    expect(within(table).getByText('clusters/prod/**')).toBeTruthy();
    expect(within(table).getByText('apps/prod')).toBeTruthy();
  });

  it('explains a read the viewer is not allowed to make', async () => {
    const b = defaultBackend().on('GET', '/api/policy/builtins', apiError(403, 'Forbidden', 'no'));
    renderApp({ path: '/policy', backend: b });
    expect((await screen.findByRole('alert')).textContent).toContain('You lack');
  });

  it('does not fail when the SREConfig is unreadable', async () => {
    const b = backend().on('GET', SRECONFIG_PATH, kubeForbidden('get', 'sreconfigs', 'kaddie.org'));
    renderApp({ path: '/policy', backend: b });
    await screen.findByRole('region', { name: 'RBAC' });
    expect(screen.queryByText('GitOps repositories')).toBeNull();
  });
});
