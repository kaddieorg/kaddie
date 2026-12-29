import { fireEvent, screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { apiError, defaultBackend, kubeNotFound, renderApp, sreConfig, SRECONFIG_PATH, SSAR_PATH } from '../test/harness';

type Mode = Parameters<typeof sreConfig>[0];

const marked = (mode: Mode) => {
  const config = sreConfig(mode);
  return { ...config, metadata: { ...config.metadata, annotations: { 'argocd.argoproj.io/tracking-id': 'platform:kaddie.org/SREConfig:kaddie-system/default' } } };
};
const versioned = (mode: Mode) => {
  const config = sreConfig(mode);
  return { ...config, metadata: { ...config.metadata, resourceVersion: '7' } };
};

const row = (mode: Mode) => document.querySelector<HTMLButtonElement>(`[data-do="modepick:${mode}"]`)!;
const box = () => document.querySelector('.pane .confirm')!;
const copied = () => box().querySelector('pre')!.textContent!;
const messageBox = () => document.querySelector<HTMLTextAreaElement>('#msg');

async function open(config: object, change = (b: ReturnType<typeof defaultBackend>) => b) {
  const backend = change(defaultBackend().on('GET', SRECONFIG_PATH, config).on('GET', '/api/proposals', { items: [] }));
  renderApp({ path: '/settings/general', backend });
  await waitFor(() => expect(row('Enabled')).toBeTruthy());
  await screen.findByText(/alice/, { selector: '.pane .rows *' });
  return { backend, patches: () => backend.callsTo('PATCH', SRECONFIG_PATH) };
}

function giveReason(reason: string) {
  const why = document.getElementById('modereason') as HTMLTextAreaElement;
  fireEvent.change(why, { target: { value: reason } });
  fireEvent.submit(why.form!);
}

describe('while Kaddie runs', () => {
  it.each([
    ['not in git', sreConfig('Enabled'), 'ExecutionPaused', 'Pause changes. Reason: Bad deploy'],
    ['not in git', sreConfig('Enabled'), 'Halted', 'Halt Kaddie. Reason: Bad deploy'],
    ['in git', marked('Enabled'), 'ExecutionPaused', 'Pause changes. SREConfig default is deployed from git, so propose the change to its manifest. Reason: Bad deploy'],
    ['in git', marked('Enabled'), 'Halted', 'Halt Kaddie. SREConfig default is deployed from git, so propose the change to its manifest. Reason: Bad deploy'],
  ] as const)('writes the request into a new conversation and sends nothing: %s, %#', async (_, config, to, message) => {
    const { backend, patches } = await open(config);
    fireEvent.click(row(to));
    giveReason('   ');
    expect(messageBox()?.value ?? '').toBe('');

    giveReason('Bad deploy');
    await waitFor(() => expect(messageBox()!.value).toBe(message));
    expect(document.getElementById('modereason')).toBeNull();
    expect(patches()).toHaveLength(0);
    expect(backend.callsTo('POST', /\/api\/sessions/)).toHaveLength(0);
  });

  it('says how many open pull requests a halt closes', async () => {
    const proposal = (name: string, state: string) => ({
      proposal: { metadata: { name, uid: name, creationTimestamp: '2026-12-06T10:00:00Z' }, spec: { type: 'Git', git: { edits: [] } }, status: { pr: { state } } },
      static: [],
      renderFailed: false,
      highRisk: false,
    });
    await open(sreConfig('Enabled'), (b) => b.on('GET', '/api/proposals', { items: [proposal('a', 'Open'), proposal('b', 'Merged')] }));
    fireEvent.click(row('Halted'));
    expect(await screen.findByText('This closes 1 open pull request. Kaddie doesn’t reopen it.')).toBeTruthy();
    fireEvent.click(row('ExecutionPaused'));
    expect(box().textContent).not.toContain('This closes');
  });
});

describe('while changes are paused', () => {
  it('writes the mode, the reason and who set it, once', async () => {
    const { backend, patches } = await open(versioned('ExecutionPaused'));
    backend.on('PATCH', SRECONFIG_PATH, () => {
      backend.on('GET', SRECONFIG_PATH, sreConfig('Enabled'));
      return sreConfig('Enabled');
    });
    fireEvent.click(row('Enabled'));
    giveReason('  ');
    expect(patches()).toHaveLength(0);

    giveReason('Fixed');
    await waitFor(() => expect(row('Enabled').textContent).toContain('Now'));
    expect(patches().map((c) => c.body)).toEqual([{ metadata: { resourceVersion: '7' }, spec: { mode: 'Enabled', reason: 'Fixed', changedBy: 'alice' } }]);
    expect(document.getElementById('modereason')).toBeNull();
    expect(document.getElementById('say')!.textContent).toContain('Kaddie is running again.');
  });

  it('keeps the form and shows the server’s message when the write is refused', async () => {
    await open(versioned('ExecutionPaused'), (b) => b.on('PATCH', SRECONFIG_PATH, () => apiError(500, 'Internal', 'etcd is not answering')));
    fireEvent.click(row('Halted'));
    giveReason('Stop');
    expect((await screen.findByText('Not saved. etcd is not answering')).getAttribute('role')).toBe('alert');
    expect((document.getElementById('modereason') as HTMLTextAreaElement).value).toBe('Stop');
    expect(row('ExecutionPaused').textContent).toContain('Now');
  });

  it('follows a halt that came first, and no longer offers to lift it', async () => {
    const { backend } = await open(versioned('ExecutionPaused'));
    backend.on('PATCH', SRECONFIG_PATH, () => {
      backend.on('GET', SRECONFIG_PATH, sreConfig('Halted'));
      return apiError(409, 'Conflict', 'the object has been modified');
    });
    fireEvent.click(row('Enabled'));
    giveReason('Fixed');
    await waitFor(() => expect(box().textContent).toContain('Kaddie is halted.'));
    expect(document.getElementById('modereason')).toBeNull();
  });

  it('gives the lines to set by hand when the SREConfig is deployed from git', async () => {
    const { patches } = await open(marked('ExecutionPaused'));
    expect(document.querySelector('.pane .lead')!.textContent).toContain('deployed from git by Argo CD (application platform).');
    fireEvent.click(row('Enabled'));
    expect(copied()).toBe('spec:\n  mode: Enabled\n  reason: ""\n  changedBy: alice');
    expect(document.getElementById('modereason')).toBeNull();
    expect(patches()).toHaveLength(0);
  });
});

describe('while Kaddie is halted', () => {
  it.each([
    ['the command', sreConfig('Halted'), `kubectl patch sreconfig default --type merge \\\n  -p '{"spec":{"mode":"Enabled","reason":"<why>","changedBy":"alice"}}'`],
    ['the manifest lines under a mark', marked('Halted'), 'spec:\n  mode: Enabled\n  reason: "<why>"\n  changedBy: alice'],
  ])('nothing can be picked and one box gives %s', async (_, config, text) => {
    const { patches } = await open(config);
    expect(copied()).toBe(text);
    expect(screen.getAllByText('Kaddie is halted.')).toHaveLength(1);
    expect((['Enabled', 'ExecutionPaused', 'Halted'] as const).every((mode) => row(mode).disabled)).toBe(true);
    expect(document.getElementById('modereason')).toBeNull();
    expect(patches()).toHaveLength(0);
  });

  it('gives a new install the manifest of the chart’s notes, as a command and as a file', async () => {
    const { readFileSync } = await vi.importActual<{ readFileSync: (path: string, encoding: 'utf8') => string }>('node:fs');
    const notes = readFileSync('../charts/kaddie/templates/NOTES.txt', 'utf8');
    const manifest = /<<'YAML'\n([\s\S]*?)\n {2}YAML/.exec(notes.replaceAll('\r', ''))![1]!.replace(/^ {2}/gm, '');
    const { patches } = await open(kubeNotFound('sreconfigs "default"'));
    expect(box().textContent).toContain('Kaddie isn’t set up yet.');
    expect(copied()).toBe(`kubectl apply -f - <<'YAML'\n${manifest}\nYAML`);
    fireEvent.click(screen.getByRole('button', { name: 'In git' }));
    expect(copied()).toBe(manifest);
    expect(row('Enabled').disabled).toBe(true);
    expect(patches()).toHaveLength(0);
  });

  it.each([
    ['the shell quotes', sreConfig('Halted'), "o'brien", `"changedBy":"o'\\''brien"}}'`],
    ['the YAML', marked('Halted'), 'team: ops', 'changedBy: "team: ops"'],
  ])('keeps the username whole inside %s', async (_, config, username, text) => {
    await open(config, (b) => b.on('GET', '/api/whoami', { username, groups: ['alice'] }));
    await waitFor(() => expect(copied()).toContain(text));
  });
});

describe('what the person may do', () => {
  const only = (resource: string) => (b: ReturnType<typeof defaultBackend>) =>
    b.on('POST', SSAR_PATH, ({ body }) => ({
      status: { allowed: (body as { spec: { resourceAttributes: { resource: string } } }).spec.resourceAttributes.resource === resource },
    }));
  const access = (label: string) => screen.getByText(label).closest('li')!.querySelector('.val')?.textContent;

  it('turns the rows off and says why for someone who may not change the settings', async () => {
    await open(sreConfig('Enabled'), only('none'));
    expect(await screen.findByText('You aren’t allowed to change Kaddie’s settings (patch sreconfigs).')).toBeTruthy();
    expect(row('Halted').disabled).toBe(true);
    await waitFor(() => expect(access('Send changes to a pull request')).toBe('Not allowed'));
  });

  it('asks the cluster whether they may send changes to a pull request', async () => {
    await open(marked('Enabled'), only('sreproposals'));
    await waitFor(() => expect(access('Send changes to a pull request')).toBe('Allowed'));
    expect(access('Change the run state and settings')).toBe('Not allowed');
    expect(row('Halted').disabled).toBe(false);
  });
});
