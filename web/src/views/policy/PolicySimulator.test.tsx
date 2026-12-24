import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { SimulateResponse } from '../../api/policy';
import { apiError, defaultBackend, renderApp, type FakeBackend } from '../../test/harness';
import { NAME, proposal, riskyView, view } from '../proposals/fixtures';

const WORKLOAD = {
  reason: 'WorkloadField',
  request: 0,
  field: 'spec.template.spec.containers[*].image',
  changed: 'spec.template.spec.containers[name=web].image',
  explanation: 'changes the container image of deployment prod/web',
};
const ADMITTED = { ...WORKLOAD, request: 0, source: 'Admission' as const, explanation: 'an admission webhook set hostNetwork' };

const RESULT: SimulateResponse = {
  static: { findings: [WORKLOAD], assumedChanges: [{ path: 'spec.replicas' }, { path: 'spec.template', subtree: true }] },
  exact: {
    available: true,
    dryRun: { ok: true, status: 200 },
    changes: [
      { path: 'spec.replicas', before: 1, after: 5, admission: false },
      { path: 'spec.template.spec.hostNetwork', after: true, admission: true },
    ],
    findings: [ADMITTED],
  },
};

const RISKY = riskyView(proposal({ name: 'risky-one' }), [WORKLOAD]);
const CALM = view(proposal({ name: NAME }));

function backend(result: SimulateResponse | Response = RESULT): FakeBackend {
  return defaultBackend().on('GET', '/api/proposals', { items: [CALM, RISKY] }).on('POST', '/api/policy/simulate', () => (result instanceof Response ? result.clone() : result));
}

const field = (label: string) => screen.getByLabelText(label) as HTMLInputElement;
const simulateCalls = (b: FakeBackend) => b.calls.filter((c) => c.method === 'POST' && c.path === '/api/policy/simulate');

describe('policy simulator (T10.4)', () => {
  it('loads one request of a proposal with one click, a high-risk one included', async () => {
    renderApp({ path: '/policy/simulate', backend: backend() });
    expect(await screen.findByRole('heading', { level: 1, name: 'Policy simulator' })).toBeTruthy();
    const list = await screen.findByRole('region', { name: 'Load from a proposal' });
    await within(list).findByText('risky-one');
    expect(within(list).getAllByText('High risk')).toHaveLength(1);
    fireEvent.click(within(list).getByRole('button', { name: 'Load request 2 of risky-one' }));
    expect(field('apiVersion').value).toBe('apps/v1');
    expect(field('Resource').value).toBe('deployments');
    expect(field('Namespace').value).toBe('prod');
    expect(field('Name').value).toBe('api');
    expect((screen.getByLabelText('Verb') as HTMLSelectElement).value).toBe('patch');
    expect((screen.getByLabelText('Patch type') as HTMLSelectElement).value).toBe('application/merge-patch+json');
    expect((screen.getByLabelText(/^Body/) as HTMLTextAreaElement).value).toContain('"annotations"');
    expect(screen.getByRole('status', { name: '' }).textContent).toContain('request 2 of proposal risky-one');
  });

  it('preloads from identifiers in the URL, and says so when the proposal is not there', async () => {
    const b = backend().on('GET', '/api/proposals/risky-one', RISKY);
    renderApp({ path: '/policy/simulate?proposal=risky-one&request=0', backend: b });
    await waitFor(() => expect(field('Name').value).toBe('web'));
    expect(screen.getByLabelText<HTMLTextAreaElement>(/^Body/).value).toContain('"replicas": 5');
    expect(simulateCalls(b)).toHaveLength(0);
  });

  it('says so when the preloaded proposal does not exist', async () => {
    renderApp({ path: '/policy/simulate?proposal=gone', backend: backend().on('GET', '/api/proposals/gone', apiError(404, 'NotFound', 'x')) });
    expect(await screen.findByText('No proposal named gone.')).toBeTruthy();
  });

  it('sends the request as typed, with a YAML body converted to JSON, and shows static and exact side by side', async () => {
    const b = backend();
    renderApp({ path: '/policy/simulate', backend: b });
    await screen.findByRole('region', { name: 'Load from a proposal' });
    fireEvent.change(field('apiVersion'), { target: { value: 'apps/v1' } });
    fireEvent.change(field('Resource'), { target: { value: 'deployments' } });
    fireEvent.change(field('Namespace'), { target: { value: 'prod' } });
    fireEvent.change(field('Name'), { target: { value: 'web' } });
    fireEvent.change(screen.getByLabelText(/^Body/), { target: { value: 'spec:\n  replicas: 5\n' } });
    fireEvent.click(screen.getByRole('button', { name: 'Simulate' }));

    const stat = await screen.findByRole('region', { name: 'Static evaluation' });
    const exact = screen.getByRole('region', { name: 'Exact evaluation' });
    expect(simulateCalls(b)).toHaveLength(1);
    expect(simulateCalls(b)[0]!.body).toEqual({
      request: { verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: 'web', patchType: 'application/merge-patch+json', body: '{"spec":{"replicas":5}}' },
    });
    expect(within(stat).getByText(/changes the container image/)).toBeTruthy();
    expect(within(stat).getByText('spec.replicas')).toBeTruthy();
    expect(within(stat).getByText(/everything beneath it/)).toBeTruthy();
    expect(within(exact).getByText(/an admission webhook set hostNetwork/)).toBeTruthy();
    expect(within(exact).getByText(/found after a mutating admission webhook changed the object/)).toBeTruthy();
    expect(within(exact).queryByText('Changes made by admission')).toBeNull();
    expect(within(exact).getByText('spec.template.spec.hostNetwork').closest('tr')!.textContent).toMatch(/admission/i);
    expect(screen.getByRole('note').textContent).toContain('The harness and the proposal lists use the static evaluation. Executors use the exact one.');
    // the finding reasons link to their protection
    expect(within(stat).getByRole('link', { name: 'Policy: WorkloadField' }).getAttribute('href')).toBe('/policy/WorkloadField');
  });

  it('keeps a JSON body as typed and sends no body or patch type for a delete', async () => {
    const b = backend();
    renderApp({ path: '/policy/simulate', backend: b });
    await screen.findByRole('region', { name: 'Load from a proposal' });
    fireEvent.change(screen.getByLabelText('Verb'), { target: { value: 'delete' } });
    expect(screen.queryByLabelText('Patch type')).toBeNull();
    expect(screen.queryByLabelText(/^Body/)).toBeNull();
    fireEvent.change(field('apiVersion'), { target: { value: 'v1' } });
    fireEvent.change(field('Resource'), { target: { value: 'pods' } });
    fireEvent.change(field('Name'), { target: { value: 'p' } });
    fireEvent.click(screen.getByRole('button', { name: 'Simulate' }));
    await screen.findByRole('region', { name: 'Static evaluation' });
    expect(simulateCalls(b)[0]!.body).toEqual({ request: { verb: 'delete', apiVersion: 'v1', resource: 'pods', name: 'p' } });
  });

  it('says why the exact evaluation is unavailable and still shows the static one', async () => {
    const b = backend({
      static: { findings: [] },
      exact: { available: false, reason: 'You are not allowed to dry-run this request: no', dryRun: { ok: false, status: 403, forbidden: true } },
    });
    renderApp({ path: '/policy/simulate', backend: b });
    await screen.findByRole('region', { name: 'Load from a proposal' });
    fireEvent.change(field('apiVersion'), { target: { value: 'v1' } });
    fireEvent.change(field('Resource'), { target: { value: 'configmaps' } });
    fireEvent.change(screen.getByLabelText(/^Body/), { target: { value: '{}' } });
    fireEvent.click(screen.getByRole('button', { name: 'Simulate' }));
    const exact = await screen.findByRole('region', { name: 'Exact evaluation' });
    expect(within(exact).getByText('Exact evaluation is not available.')).toBeTruthy();
    expect(within(exact).getByText(/not allowed to dry-run this request/)).toBeTruthy();
    expect(within(screen.getByRole('region', { name: 'Static evaluation' })).getByText(/not high risk/)).toBeTruthy();
  });

  it('refuses a body that is neither JSON nor YAML without calling the server', async () => {
    const b = backend();
    renderApp({ path: '/policy/simulate', backend: b });
    await screen.findByRole('region', { name: 'Load from a proposal' });
    fireEvent.change(screen.getByLabelText(/^Body/), { target: { value: 'a: [unclosed' } });
    fireEvent.click(screen.getByRole('button', { name: 'Simulate' }));
    expect((await screen.findByText(/neither valid JSON nor valid YAML/)).textContent).toBeTruthy();
    expect(simulateCalls(b)).toHaveLength(0);
  });

  it('shows the permission message when the viewer may not simulate', async () => {
    renderApp({ path: '/policy/simulate', backend: backend(apiError(403, 'Forbidden', 'no')) });
    await screen.findByRole('region', { name: 'Load from a proposal' });
    fireEvent.click(screen.getByRole('button', { name: 'Simulate' }));
    const alert = await screen.findByText(/You lack/);
    expect(alert).toBeTruthy();
  });

  it('shows body text from the server only through escaping Text', async () => {
    const b = backend({ static: { findings: [] }, exact: { available: false, reason: 'bad\u202Ereason' } });
    renderApp({ path: '/policy/simulate', backend: b });
    await screen.findByRole('region', { name: 'Load from a proposal' });
    fireEvent.click(screen.getByRole('button', { name: 'Simulate' }));
    const exact = await screen.findByRole('region', { name: 'Exact evaluation' });
    expect(exact.querySelector('.text-escape')).toBeTruthy();
    expect(exact.textContent).not.toContain('\u202E');
  });
});
