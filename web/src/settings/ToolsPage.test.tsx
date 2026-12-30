import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { defaultBackend, renderApp, sreConfig, SRECONFIG_PATH } from '../test/harness';

const CATALOG = {
  tools: [],
  deferred: [{ wireName: 'grafana__query', displayName: 'grafana.query', source: 'grafana', kind: 'external', description: 'Query a dashboard.' }],
  sources: [{ name: 'grafana', summary: 'Dashboards' }],
  unavailable: [
    { source: 'runbooks', reason: 'SecretNotMounted', type: 'http' },
    { source: 'metrics', reason: 'Unreachable', type: 'mcp' },
  ],
};
const MARK = { 'argocd.argoproj.io/tracking-id': 'kaddie:kaddie.org/SREConfig:kaddie-system/default' };
const marked = { ...sreConfig('Enabled'), metadata: { name: 'default', annotations: MARK } };

async function open(config: object = sreConfig('Enabled')) {
  const backend = defaultBackend().on('GET', '/api/proposals', { items: [] }).on('GET', '/api/tools', CATALOG).on('GET', SRECONFIG_PATH, config);
  renderApp({ path: '/settings/tools', backend });
  await screen.findByText('grafana');
  return backend;
}

const button = (name: string) => within(document.querySelector<HTMLElement>('.pane')!).getByRole<HTMLButtonElement>('button', { name });
const press = (name: string) => fireEvent.click(button(name));
const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const row = (name: string) => screen.getByText(name).closest('button')!;
const message = () => document.querySelector<HTMLTextAreaElement>('#msg')!.value;
const steps = () => [...document.querySelectorAll('.todo > li > b')].map((b) => b.textContent);

function fillIn() {
  press('Add a source');
  type('Name', 'loki');
  type('Address', 'https://loki.example.com/mcp');
}

describe('adding a source', () => {
  it('gives the Secret step only for a source with a credential', async () => {
    await open();
    fillIn();
    expect(steps()).toEqual(['Create the Secret', 'Kaddie takes care of the rest']);
    press('Nothing');
    expect(steps()).toEqual(['Kaddie takes care of the rest']);
  });

  it('has no field for the credential, and writes the request without sending it', async () => {
    const backend = await open();
    fillIn();
    press('User name and password');
    expect([...document.querySelectorAll('.adder input')].map((i) => i.id)).toEqual(['src-name', 'src-url']);
    press('Ask Kaddie');
    await waitFor(() => expect(message()).toMatch(/^Add the tool source loki\. The Secret tools-loki already exists\.\n\ntools:\n/));
    expect(message()).not.toMatch(/PASSWORD|from-literal/);
    expect(backend.callsTo('POST', /\/api\/sessions/)).toHaveLength(0);
  });

  it('puts what is written about an input into the request, also after another input is added', async () => {
    await open();
    fillIn();
    press('HTTP API');
    type('Tool name', 'get_owner');
    type('Path', '/services');
    type('What it returns', 'Find the team that owns a service.');
    type('Query inputs, separated by commas', 'env');
    type('What it means', 'The environment');
    type('Allowed values, separated by commas', 'prod, staging');
    type('Path', '/services/{service}');
    press('Ask Kaddie');
    await waitFor(() => expect(message()).toContain('env: { type: string, enum: ["prod", "staging"], description: "The environment" }'));
    expect(message()).toContain('service: { type: string, maxLength: 253 }');
  });

  it('reads the same with and without a reconciler’s mark', async () => {
    const words = async (config: object) => {
      await open(config);
      fillIn();
      fireEvent.click(row('grafana'));
      const text = document.querySelector('.pane')!.textContent;
      cleanup();
      return text;
    };
    expect(await words(marked)).toBe(await words(sreConfig('Enabled')));
  });
});

describe('a source that is there', () => {
  it.each([
    ['runbooks', 'runbooks HTTP APIIts Secret is missing. '],
    ['metrics', 'metrics MCP serverThe server isn’t answering. '],
  ])('that is down says its kind and why: %s', async (name, words) => {
    await open();
    expect(row(name).textContent).toContain(words);
  });

  it.each([
    ['grafana', 'Edit source', 'Change the tool source grafana: '],
    ['runbooks', 'Fix source', 'Change the tool source runbooks: '],
    ['runbooks', 'Remove source', 'Remove the tool source runbooks.'],
  ])('%s: %s writes the request', async (name, action, text) => {
    await open();
    fireEvent.click(row(name));
    press(action);
    await waitFor(() => expect(message()).toBe(text));
  });

  it('can’t be changed while Kaddie is halted, and the page says why', async () => {
    await open(sreConfig('Halted'));
    fireEvent.click(row('grafana'));
    expect(await screen.findByText('Kaddie is halted, so it can’t change a source. Settings, General says how to start it again.')).toBeTruthy();
    expect([button('Edit source').disabled, button('Remove source').disabled]).toEqual([true, true]);
    fillIn();
    expect(button('Ask Kaddie').disabled).toBe(true);
  });
});
