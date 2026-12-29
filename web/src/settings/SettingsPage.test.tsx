import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { apiError, defaultBackend, json, kubeNotFound, renderApp, sreConfig, SRECONFIG_PATH } from '../test/harness';

const TRIGGERS_PATH = '/api/k8s/apis/kaddie.org/v1alpha1/sretriggers';

const button = (act_: string) => document.querySelector<HTMLButtonElement>(`[data-do="${act_}"]`)!;
const find = async (act_: string) => {
  await waitFor(() => expect(button(act_)).toBeTruthy());
  return button(act_);
};
const pill = () => document.querySelector<HTMLButtonElement>('#band .pill');
const toast = () => document.getElementById('say')!;
/** The message beside a control about a write the server refused. */
const refusal = async () => {
  await waitFor(() => expect(document.querySelector('.pane .sendfail[role=alert]')).toBeTruthy());
  return document.querySelector('.pane .sendfail')!.textContent!;
};

const trigger = (name: string, mode: 'Shadow' | 'Active') => ({
  apiVersion: 'kaddie.org/v1alpha1',
  kind: 'SRETrigger',
  metadata: { name, creationTimestamp: '2026-12-01T00:00:00Z' },
  spec: { mode, watch: { resource: 'pods', when: 'true' }, session: { goal: `Look at ${name}.` } },
  status: { conditions: [{ type: 'Valid', status: 'True' }] },
});

const withTriggers = (...items: ReturnType<typeof trigger>[]) => defaultBackend().on('GET', TRIGGERS_PATH, { items }).on('GET', '/api/proposals', { items: [] });

async function pickMode(mode: string, reason: string) {
  fireEvent.click(await find(`modepick:${mode}`));
  const why = document.getElementById('modereason') as HTMLTextAreaElement;
  await waitFor(() => expect(document.activeElement).toBe(why));
  fireEvent.change(why, { target: { value: reason } });
  fireEvent.submit(why.form!);
}

describe('General, the run state', () => {
  it('writes the mode, the reason and who set it once a reason is given', async () => {
    const backend = defaultBackend().on('PATCH', SRECONFIG_PATH, () => {
      const written = sreConfig('ExecutionPaused', { reason: 'Bad deploy', changedBy: 'alice' });
      backend.on('GET', SRECONFIG_PATH, written);
      return written;
    });
    renderApp({ path: '/settings/general', backend });

    await pickMode('ExecutionPaused', '   ');
    expect(backend.callsTo('PATCH', SRECONFIG_PATH)).toHaveLength(0);
    expect(pill()).toBeNull();

    await pickMode('ExecutionPaused', 'Bad deploy');
    await waitFor(() => expect(pill()?.textContent).toContain('Changes paused'));
    expect(backend.callsTo('PATCH', SRECONFIG_PATH)[0]?.body).toEqual({ spec: { mode: 'ExecutionPaused', reason: 'Bad deploy', changedBy: 'alice' } });
    expect(document.getElementById('modereason')).toBeNull();
    expect(button('modepick:ExecutionPaused').getAttribute('aria-checked')).toBe('true');
    expect(toast().textContent).toContain('Changes are paused.');
  });

  it('keeps the old mode and shows the server’s message beside the form when the write is refused', async () => {
    const backend = defaultBackend().on('PATCH', SRECONFIG_PATH, () => apiError(500, 'Internal', 'etcd is not answering'));
    renderApp({ path: '/settings/general', backend });

    await pickMode('Halted', 'Stop');
    expect(await refusal()).toBe('Not saved. etcd is not answering');
    expect((document.getElementById('modereason') as HTMLTextAreaElement).value).toBe('Stop');
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Halt Kaddie' }).disabled).toBe(false);
    expect(pill()).toBeNull();
    expect(toast().textContent).toBe('');
  });

  it('turns the choices off and says why when the person may not change the run state', async () => {
    const backend = defaultBackend().on('POST', '/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews', () => json({ status: { allowed: false } }));
    renderApp({ path: '/settings/general', backend });

    expect(await screen.findByText('You aren’t allowed to change Kaddie’s settings (patch sreconfigs).')).toBeTruthy();
    expect(button('modepick:Halted').disabled).toBe(true);
    expect(screen.getAllByText('Not allowed')).toHaveLength(3);
  });
});

describe('the mode pill', () => {
  it.each([
    ['ExecutionPaused', 'Changes paused'],
    ['Halted', 'Halted'],
  ] as const)('says %s on every page and leads to the switch', async (mode, words) => {
    const backend = defaultBackend().on('GET', SRECONFIG_PATH, sreConfig(mode, { changedBy: 'bob' }));
    renderApp({ path: '/cluster', backend });

    await waitFor(() => expect(pill()?.textContent).toContain(words));
    fireEvent.click(pill()!);
    await waitFor(() => expect(document.title).toBe('General · Kaddie'));
  });

  it('is not there while Kaddie is running', async () => {
    const { backend } = renderApp({ path: '/settings/general' });
    await find('modepick:Enabled');
    expect(backend.callsTo('GET', SRECONFIG_PATH).length).toBeGreaterThan(0);
    expect(pill()).toBeNull();
  });
});

describe('Triggers, asking Kaddie', () => {
  const box = () => document.getElementById('msg') as HTMLTextAreaElement | null;
  const invalid = { status: { conditions: [{ type: 'Valid', status: 'False', reason: 'InvalidExpression', message: 'watch.when: undeclared reference to nope' }] } };
  const inGit = <T extends { metadata: { name: string } }>(kind: string, object: T) => ({
    ...object,
    metadata: { ...object.metadata, annotations: { 'argocd.argoproj.io/tracking-id': `kaddie:kaddie.org/${kind}:kaddie-system/${object.metadata.name}` } },
  });
  const open = async (item: ReturnType<typeof trigger>, config: object = sreConfig('Enabled')) => {
    const backend = withTriggers(item).on('GET', SRECONFIG_PATH, config);
    renderApp({ path: '/settings/triggers', backend });
    fireEvent.click(await find(`trig:${item.metadata.name}`));
    return backend;
  };
  const GIT = 'It is deployed from git, so propose the change to its manifest.';

  it.each([
    ['Edit trigger', trigger('pods', 'Shadow'), 'Change the trigger pods: '],
    ['Fix trigger', { ...trigger('pods', 'Shadow'), ...invalid }, 'Fix the trigger pods: '],
    ['Make active', trigger('pods', 'Shadow'), 'Activate the trigger pods.'],
    ['Make active', inGit('SRETrigger', trigger('pods', 'Shadow')), `Activate the trigger pods. ${GIT}`],
    ['Move to shadow mode', trigger('pods', 'Active'), 'Move the trigger pods to shadow mode.'],
    ['Move to shadow mode', { ...trigger('pods', 'Active'), ...invalid }, 'Move the trigger pods to shadow mode.'],
    ['Move to shadow mode', inGit('SRETrigger', trigger('pods', 'Active')), `Move the trigger pods to shadow mode. ${GIT}`],
    ['Delete trigger', trigger('pods', 'Shadow'), 'Delete the trigger pods.'],
    ['Delete trigger', inGit('SRETrigger', trigger('pods', 'Shadow')), `Delete the trigger pods. ${GIT}`],
  ])('%s writes the request into a conversation', async (name, item, message) => {
    await open(item);
    fireEvent.click(within(document.querySelector<HTMLElement>('.tbody')!).getByRole('button', { name }));
    await waitFor(() => expect(box()?.value).toBe(message));
  });

  it.each([
    ['Pause automatic sessions', sreConfig('Enabled'), 'Pause automatic sessions.'],
    ['Turn on automatic sessions', sreConfig('Enabled', { triggersPaused: true }), 'Turn automatic sessions on.'],
    [
      'Pause automatic sessions',
      inGit('SREConfig', sreConfig('Enabled')),
      'Pause automatic sessions. SREConfig default is deployed from git, so propose the change to its manifest.',
    ],
  ])('%s writes the request into a conversation', async (name, config, message) => {
    renderApp({ path: '/settings/triggers', backend: withTriggers().on('GET', SRECONFIG_PATH, config) });
    fireEvent.click(await screen.findByRole('button', { name }));
    await waitFor(() => expect(box()?.value).toBe(message));
  });

  it.each([
    ['Enabled', sreConfig('Enabled'), false],
    ['ExecutionPaused', sreConfig('ExecutionPaused'), false],
    ['Halted', sreConfig('Halted'), true],
    ['not set up', kubeNotFound('sreconfigs "default"'), true],
  ])('writes nothing to the cluster: %s', async (_, config, off) => {
    const backend = await open(trigger('pods', 'Shadow'), config);
    await waitFor(() => expect(button('trigdelask:pods').disabled).toBe(off));
    for (const b of document.querySelectorAll<HTMLButtonElement>('.setrow button, .tbody .acts button')) {
      expect(b.disabled).toBe(off);
      fireEvent.click(b);
    }
    expect(backend.calls.filter((c) => c.method === 'PATCH' || c.method === 'DELETE')).toEqual([]);
  });

  it('can’t make a trigger that is not valid active, and gives the reason on screen', async () => {
    await open({ ...trigger('pods', 'Shadow'), ...invalid });
    const active = screen.getByRole<HTMLButtonElement>('button', { name: 'Make active' });
    expect(active.disabled).toBe(true);
    expect(document.getElementById(active.getAttribute('aria-describedby')!)?.textContent).toBe('It can’t run until this is fixed: watch.when: undeclared reference to nope');
  });

  it('offers no delete for the trigger Kaddie installs itself', async () => {
    await open(trigger('proposal-outcome', 'Active'));
    expect(button('trigask:proposal-outcome')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Delete trigger' })).toBeNull();
  });
});

describe('Triggers, the address', () => {
  it('opens the trigger it names', async () => {
    renderApp({ path: '/settings/triggers?trigger=volume-waiting', backend: withTriggers(trigger('pod-restarts', 'Shadow'), trigger('volume-waiting', 'Active')) });
    await waitFor(() => expect(button('trig:volume-waiting')?.getAttribute('aria-expanded')).toBe('true'));
    expect(button('trig:pod-restarts').getAttribute('aria-expanded')).toBe('false');
  });
});

describe('a change that waits', () => {
  const change = (name: string, minute: number) => ({
    proposal: {
      metadata: { name: `p-${name}`, uid: `uid-${name}`, resourceVersion: '1', creationTimestamp: `2026-12-06T10:0${minute}:00Z` },
      spec: {
        type: 'Api',
        sessionId: 'ses_1',
        api: { requests: [{ verb: 'create', apiVersion: 'kaddie.org/v1alpha1', resource: 'sretriggers', namespace: '', name, body: JSON.stringify({ kind: 'SRETrigger', metadata: { name } }) }] },
      },
    },
    static: [],
    renderFailed: false,
    highRisk: false,
  });
  const headline = () => document.querySelector('.pane .prop b')!.textContent;
  const withChanges = (...items: ReturnType<typeof change>[]) => withTriggers().on('GET', '/api/proposals', { items });

  it('is one card, with no pager', async () => {
    renderApp({ path: '/settings/triggers', backend: withChanges(change('job-failed', 1)) });
    await find('prop:p-job-failed');
    expect(headline()).toContain('job-failed');
    expect(document.querySelector('.pane .pager')).toBeNull();
    expect(document.querySelector('.pane .deck')).toBeNull();
  });

  it('pages through several, newest first, and keeps the focus on the arrow', async () => {
    renderApp({ path: '/settings/triggers', backend: withChanges(change('older', 1), change('newest', 3), change('middle', 2)) });
    const next = await find('deck:triggers:next');
    expect(screen.getByRole('group', { name: '3 changes to review' })).toBeTruthy();
    expect(headline()).toContain('newest');
    expect(screen.getByText('1 of 3').getAttribute('aria-live')).toBe('polite');

    next.focus();
    fireEvent.click(next);
    expect(headline()).toContain('middle');
    expect(screen.getByText('2 of 3')).toBeTruthy();
    expect(document.activeElement).toBe(button('deck:triggers:next'));

    button('deck:triggers:prev').focus();
    fireEvent.click(button('deck:triggers:prev'));
    fireEvent.click(button('deck:triggers:prev'));
    expect(headline()).toContain('older');
    expect(screen.getByText('3 of 3')).toBeTruthy();
    expect(document.activeElement).toBe(button('deck:triggers:prev'));
  });

  it('is not shown on a page it is not about', async () => {
    renderApp({ path: '/settings/general', backend: withChanges(change('job-failed', 1)) });
    await find('modepick:Enabled');
    expect(document.querySelector('.pane .prop')).toBeNull();
  });
});
