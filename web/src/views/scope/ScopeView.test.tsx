import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { ClusterRole } from '../../api/k8s';
import { apiError, defaultBackend, json, kubeForbidden, renderApp, SSAR_PATH, type FakeBackend } from '../../test/harness';
import { configBody, NAME, preview, proposal, reviewBackend, view } from '../proposals/fixtures';
import { isReadable } from './model';

const ROLE_PATH = '/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read';

const role = (rules: object[], rv = '7'): ClusterRole => ({
  apiVersion: 'rbac.authorization.k8s.io/v1',
  kind: 'ClusterRole',
  metadata: { name: 'kaddie-agent-read', resourceVersion: rv },
  rules,
});

const POD_RULE = { apiGroups: [''], resources: ['pods'], verbs: ['get', 'list', 'watch'] };

function readProposal(name: string, group: string, resource: string, over: Parameters<typeof proposal>[0] = {}) {
  return view(proposal({ name, ...over }), { readType: { group, resource } });
}

function scopeBackend(opts: { mode?: 'cluster' | 'git'; role?: ClusterRole | Response; proposals?: ReturnType<typeof view>[]; allowGet?: boolean } = {}): FakeBackend {
  const list = (resources: string[], groupVersion: string) => ({
    groupVersion,
    resources: resources.flatMap((r) => [{ name: r, kind: r.toUpperCase(), verbs: ['get', 'list'] }, { name: `${r}/status`, kind: r.toUpperCase(), verbs: ['get'] }]),
  });
  const b = defaultBackend()
    .on('GET', '/api/config', { ...configBody(0), agentReadOwnership: opts.mode ?? 'cluster' })
    .on('GET', '/api/k8s/api/v1', list(['pods', 'configmaps'], 'v1'))
    .on('GET', '/api/k8s/apis', {
      groups: [
        { name: 'apps', preferredVersion: { groupVersion: 'apps/v1', version: 'v1' } },
        { name: 'cert-manager.io', preferredVersion: { groupVersion: 'cert-manager.io/v1', version: 'v1' } },
      ],
    })
    .on('GET', '/api/k8s/apis/apps/v1', list(['deployments'], 'apps/v1'))
    .on('GET', '/api/k8s/apis/cert-manager.io/v1', list(['certificates'], 'cert-manager.io/v1'))
    .on('GET', ROLE_PATH, () => (opts.role instanceof Response ? opts.role.clone() : (opts.role ?? role([POD_RULE]))))
    .on('GET', '/api/proposals', { items: opts.proposals ?? [] });
  if (opts.allowGet === false) {
    b.on('POST', SSAR_PATH, (c) => {
      const attrs = (c.body as { spec: { resourceAttributes: { verb: string } } }).spec.resourceAttributes;
      return { status: { allowed: attrs.verb !== 'get' } };
    });
  }
  return b;
}

const typesLoaded = async () => within(await screen.findByRole('region', { name: 'Types' })).findByRole('cell', { name: 'configmaps' });

const statusOf = (group: string, resource: string): string => {
  const row = within(screen.getByRole('region', { name: 'Types' })).getAllByRole('row').find((r) => {
    const cells = within(r).queryAllByRole('cell');
    return cells[0]?.textContent === group && cells[1]?.textContent === resource;
  });
  if (!row) throw new Error(`no row for ${group}/${resource}`);
  return within(row).getAllByRole('cell')[3]!.textContent ?? '';
};

describe('isReadable (UT12)', () => {
  it('UT12 matches names and wildcards, and needs list', () => {
    expect(isReadable([POD_RULE], { group: '', resource: 'pods' })).toBe(true);
    expect(isReadable([POD_RULE], { group: 'apps', resource: 'pods' })).toBe(false);
    expect(isReadable([{ apiGroups: ['*'], resources: ['pods'], verbs: ['list'] }], { group: 'x.io', resource: 'pods' })).toBe(true);
    expect(isReadable([{ apiGroups: ['apps'], resources: ['*'], verbs: ['*'] }], { group: 'apps', resource: 'deployments' })).toBe(true);
    expect(isReadable([{ apiGroups: ['apps'], resources: ['deployments'], verbs: ['get'] }], { group: 'apps', resource: 'deployments' })).toBe(false);
  });
});

describe('read-scope manager (UT12, UT25)', () => {
  it('UT12 lists types without subresources, with readable, read-proposed and type-only', async () => {
    const b = scopeBackend({
      role: role([POD_RULE, { apiGroups: ['apps'], resources: ['*'], verbs: ['list'] }]),
      proposals: [readProposal('read-certs', 'cert-manager.io', 'certificates')],
    });
    renderApp({ path: '/scope', backend: b });
    await typesLoaded();
    expect(statusOf('core', 'pods')).toBe('readable');
    expect(statusOf('apps', 'deployments')).toBe('readable');
    expect(statusOf('cert-manager.io', 'certificates')).toBe('read-proposed');
    expect(statusOf('core', 'configmaps')).toBe('type-only');
    expect(within(screen.getByRole('region', { name: 'Types' })).queryByRole('cell', { name: 'pods/status' })).toBeNull();
    expect(screen.getByText(/Ownership mode:/).textContent).toContain('cluster');
    const link = screen.getByRole('link', { name: /Review read-certs/ });
    expect(link.getAttribute('href')).toBe('/proposals/read-certs');
    expect(screen.getByRole('link', { name: 'ses_01HABC' }).getAttribute('href')).toBe('/sessions/ses_01HABC');
    expect(screen.getByText(/own read access to the kind being added/)).toBeTruthy();
  });

  it('UT12 an executed or expired read proposal is not open', async () => {
    const executed = readProposal('done', '', 'configmaps', { status: { execution: { phase: 'Executed' } } });
    const old = readProposal('old', 'apps', 'deployments', { created: new Date(Date.now() - 3_600_000).toISOString() });
    const b = scopeBackend({ role: role([]), proposals: [executed, old] });
    b.on('GET', '/api/config', { ...configBody(60), agentReadOwnership: 'cluster' });
    renderApp({ path: '/scope', backend: b });
    await screen.findByText('No read proposal is open.');
    expect(statusOf('core', 'configmaps')).toBe('type-only');
  });

  it('UT25 without get on the role there is no readable status, and the line says why', async () => {
    const b = scopeBackend({ allowGet: false, proposals: [readProposal('read-certs', 'cert-manager.io', 'certificates')] });
    const { container } = renderApp({ path: '/scope', backend: b });
    await typesLoaded();
    expect(screen.getAllByText(/needs read access to kaddie-agent-read/).length).toBeGreaterThan(0);
    expect(statusOf('cert-manager.io', 'certificates')).toBe('read-proposed');
    expect(statusOf('core', 'pods')).toBe('type-only');
    expect(container.textContent).not.toMatch(/readable/);
    expect(b.callsTo('GET', ROLE_PATH)).toHaveLength(0);
    expect(screen.queryByRole('region', { name: 'Role YAML' })).toBeNull();
  });

  it('UT25 a 403 on the role read degrades the same way', async () => {
    const b = scopeBackend({ role: kubeForbidden('get', 'clusterroles', 'rbac.authorization.k8s.io') });
    const { container } = renderApp({ path: '/scope', backend: b });
    await typesLoaded();
    expect(screen.getAllByText(/needs read access to kaddie-agent-read/).length).toBeGreaterThan(0);
    expect(container.textContent).not.toMatch(/readable/);
  });

  it('UT12 git mode shows no editor and says the role changes by merging a PR', async () => {
    renderApp({ path: '/scope', backend: scopeBackend({ mode: 'git' }) });
    await typesLoaded();
    expect(within(screen.getByRole('region', { name: 'Role changes' })).getByText(/merging a pull request to the read-role file/)).toBeTruthy();
    expect(screen.queryByLabelText('Role (YAML)')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Dry run' })).toBeNull();
  });
});

describe('read-scope editor (UT12)', () => {
  const SECRETS_RULE = { apiGroups: [''], resources: ['secrets'], verbs: ['get'] };
  const edited = (text: string) => fireEvent.change(screen.getByLabelText('Role (YAML)'), { target: { value: text } });
  const withSecrets = () => {
    const ta = screen.getByLabelText('Role (YAML)') as HTMLTextAreaElement;
    return ta.value.replace('rules:\n', `rules:\n  - apiGroups: [""]\n    resources: [secrets]\n    verbs: [get]\n`);
  };
  const dry = (over: object = {}) => ({
    dryRun: { ok: true, status: 200 },
    diff: [{ path: 'rules', before: [POD_RULE], after: [SECRETS_RULE, POD_RULE], admission: false }],
    problems: [{ rule: 0, problem: 'secrets' }],
    highRisk: true,
    ...over,
  });

  async function openEditor(b: FakeBackend) {
    renderApp({ path: '/scope', backend: b });
    await screen.findByLabelText('Role (YAML)');
    await waitFor(() => expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(false));
  }

  it('UT12 a secrets rule is flagged high risk and Apply waits for confirmation, then PUTs with the resourceVersion', async () => {
    const b = scopeBackend().on('POST', '/api/scope/preview', dry()).on('PUT', ROLE_PATH, role([SECRETS_RULE, POD_RULE], '8'));
    await openEditor(b);
    edited(withSecrets());
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    const result = await screen.findByRole('region', { name: 'Dry run result' });
    expect(result.textContent).toContain('High risk');
    expect(result.textContent).toMatch(/Rule 1 .*secrets.*: secrets/);
    const sent = b.callsTo('POST', '/api/scope/preview')[0]!.body as { role: ClusterRole };
    expect(sent.role.metadata.resourceVersion).toBe('7');
    expect(sent.role.rules?.[0]?.resources).toEqual(['secrets']);
    const apply = screen.getByRole('button', { name: 'Apply role' }) as HTMLButtonElement;
    expect(apply.disabled).toBe(true);
    fireEvent.click(screen.getByLabelText(/I have read these high-risk reasons/));
    expect(apply.disabled).toBe(false);
    fireEvent.click(apply);
    await waitFor(() => expect(b.callsTo('PUT', ROLE_PATH)).toHaveLength(1));
    expect((b.callsTo('PUT', ROLE_PATH)[0]!.body as ClusterRole).metadata.resourceVersion).toBe('7');
    await screen.findByText('The role was applied.');
  });

  it('UT12 a refused dry run still shows the high-risk problems, and Apply stays off', async () => {
    const b = scopeBackend().on('POST', '/api/scope/preview', dry({ dryRun: { ok: false, status: 403, reason: 'Forbidden', message: 'cannot get secrets', forbidden: true }, diff: [] }));
    await openEditor(b);
    edited(withSecrets());
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    const result = await screen.findByRole('region', { name: 'Dry run result' });
    expect(result.textContent).toContain('High risk');
    expect(result.textContent).toContain('secrets');
    expect(result.textContent).toContain('refuse');
    fireEvent.click(screen.getByLabelText(/I have read these high-risk reasons/));
    expect((screen.getByRole('button', { name: 'Apply role' }) as HTMLButtonElement).disabled).toBe(true);
    expect(b.callsTo('PUT', ROLE_PATH)).toHaveLength(0);
  });

  it('UT12 a role that changed since it was loaded (409) is reloaded and not applied', async () => {
    let live = role([POD_RULE], '7');
    const b = scopeBackend().on('GET', ROLE_PATH, () => live).on('POST', '/api/scope/preview', dry({ problems: [], highRisk: false }));
    b.on('PUT', ROLE_PATH, () => {
      live = role([POD_RULE, { apiGroups: ['apps'], resources: ['deployments'], verbs: ['list'] }], '9');
      return apiError(409, 'Conflict', 'the object has been modified');
    });
    await openEditor(b);
    edited(withSecrets());
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    await screen.findByRole('region', { name: 'Dry run result' });
    fireEvent.click(screen.getByRole('button', { name: 'Apply role' }));
    await screen.findByText(/The role changed since you loaded it/);
    await waitFor(() => expect((screen.getByLabelText('Role (YAML)') as HTMLTextAreaElement).value).toContain('resourceVersion: "9"'));
  });

  it('UT12 invalid YAML is reported and nothing is sent', async () => {
    const b = scopeBackend().on('POST', '/api/scope/preview', json({}));
    await openEditor(b);
    edited('rules: [');
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    await screen.findByText(/The YAML is not valid/);
    expect(b.callsTo('POST', '/api/scope/preview')).toHaveLength(0);
  });
});

describe('read proposal panel in the review view (UT12)', () => {
  const ROLE_AFTER = role([POD_RULE, { apiGroups: ['cert-manager.io'], resources: ['certificates'], verbs: ['get', 'list', 'watch'] }], '8');

  it('UT12 names the type and shows the resulting role in full once the preview returns', async () => {
    const p = proposal();
    const pv = preview({ requests: [{ ...preview().requests[0]!, role: ROLE_AFTER }] });
    const b = reviewBackend(p, pv, view(p, { readType: { group: 'cert-manager.io', resource: 'certificates' } }));
    renderApp({ path: `/proposals/${NAME}`, backend: b });
    const section = await screen.findByRole('region', { name: 'Read proposal' });
    expect(section.textContent).toContain('certificates');
    expect(section.textContent).toContain('cert-manager.io');
    const resulting = await screen.findByRole('region', { name: 'Resulting role' });
    expect(resulting.textContent).toContain('certificates');
    expect(resulting.textContent).toContain('- cert-manager.io');
    expect(resulting.textContent).toContain('- watch');
  });

  it('UT12 a proposal of several read-role patches shows the role after each', async () => {
    const p = proposal();
    const first = preview().requests[0]!;
    const pv = preview({ requests: [{ ...first, role: ROLE_AFTER }, { ...first, index: 1, role: ROLE_AFTER }] });
    renderApp({ path: `/proposals/${NAME}`, backend: reviewBackend(p, pv, view(p)) });
    expect(await screen.findByRole('region', { name: 'Resulting role after request 1' })).toBeTruthy();
    expect(screen.getByRole('region', { name: 'Resulting role after request 2' })).toBeTruthy();
    expect(screen.queryByRole('region', { name: 'Read proposal' })).toBeNull();
  });

  it('UT12 a proposal that is not a read proposal has neither', async () => {
    const b = reviewBackend();
    renderApp({ path: `/proposals/${NAME}`, backend: b });
    await screen.findByText(/Preview returned for resource version/);
    expect(screen.queryByRole('region', { name: 'Read proposal' })).toBeNull();
    expect(screen.queryByRole('region', { name: 'Resulting role' })).toBeNull();
  });
});
