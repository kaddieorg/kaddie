import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { apiError, defaultBackend, json, kubeForbidden, renderApp, sreConfig, SRECONFIG_PATH, type FakeBackend } from '../test/harness';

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

/** A response the test sends when it chooses to. */
function later() {
  let send!: (r: Response) => void;
  const response = new Promise<Response>((resolve) => (send = resolve));
  return { handler: () => response, send: (r: Response) => act(async () => send(r)) };
}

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

describe('Triggers, the mode', () => {
  const open = async (backend: FakeBackend) => {
    renderApp({ path: '/settings/triggers', backend });
    fireEvent.click(await find('trig:pod-restarts'));
    return (mode: 'Shadow' | 'Active') => button(`trigmode:pod-restarts:${mode}`);
  };

  it('moves only when the server has accepted the write', async () => {
    const answer = later();
    const backend = withTriggers(trigger('pod-restarts', 'Shadow')).on('PATCH', `${TRIGGERS_PATH}/pod-restarts`, answer.handler);
    const mode = await open(backend);

    fireEvent.click(mode('Active'));
    await waitFor(() => expect(mode('Active').disabled).toBe(true));
    expect(mode('Active').getAttribute('aria-busy')).toBe('true');
    expect(mode('Active').getAttribute('aria-pressed')).toBe('false');
    expect(mode('Shadow').getAttribute('aria-pressed')).toBe('true');

    backend.on('GET', TRIGGERS_PATH, { items: [trigger('pod-restarts', 'Active')] });
    await answer.send(json(trigger('pod-restarts', 'Active')));
    await waitFor(() => expect(mode('Active').getAttribute('aria-pressed')).toBe('true'));
    expect(backend.callsTo('PATCH', `${TRIGGERS_PATH}/pod-restarts`)[0]?.body).toEqual({ spec: { mode: 'Active' } });
    expect(toast().textContent).toContain('pod-restarts is active.');
  });

  it('can’t be made Active while the trigger is not valid, and the reason it gives is the one on screen', async () => {
    const notValid = (m: 'Shadow' | 'Active') => ({
      ...trigger('pod-restarts', m),
      status: { conditions: [{ type: 'Valid', status: 'False', reason: 'InvalidExpression', message: 'watch.when: undeclared reference to nope' }] },
    });
    const backend = withTriggers(notValid('Shadow')).on('PATCH', `${TRIGGERS_PATH}/pod-restarts`, () => json(notValid('Active')));
    const mode = await open(backend);

    expect(mode('Active').disabled).toBe(true);
    const why = document.getElementById(mode('Active').getAttribute('aria-describedby') ?? '');
    expect(why?.textContent).toBe('It can’t run until this is fixed: watch.when: undeclared reference to nope');
    fireEvent.click(mode('Active'));
    expect(backend.callsTo('PATCH', `${TRIGGERS_PATH}/pod-restarts`)).toHaveLength(0);
    expect(mode('Shadow').getAttribute('aria-pressed')).toBe('true');
  });

  it('can still be set back to Shadow when a trigger that is Active stops being valid', async () => {
    const live = { ...trigger('pod-restarts', 'Active'), status: { conditions: [{ type: 'Valid', status: 'False', reason: 'InvalidExpression', message: 'bad' }] } };
    const backend = withTriggers(live).on('PATCH', `${TRIGGERS_PATH}/pod-restarts`, () => json({ ...live, spec: { ...live.spec, mode: 'Shadow' } }));
    const mode = await open(backend);

    expect(mode('Shadow').disabled).toBe(false);
    fireEvent.click(mode('Shadow'));
    await waitFor(() => expect(backend.callsTo('PATCH', `${TRIGGERS_PATH}/pod-restarts`)[0]?.body).toEqual({ spec: { mode: 'Shadow' } }));
  });

  it('stays where it was and says why when the write is refused', async () => {
    const backend = withTriggers(trigger('pod-restarts', 'Shadow')).on('PATCH', `${TRIGGERS_PATH}/pod-restarts`, () => kubeForbidden('patch', 'sretriggers', 'kaddie.org'));
    const mode = await open(backend);

    fireEvent.click(mode('Active'));
    const said = await refusal();
    expect(said).toContain('Not saved.');
    expect(said).toContain('sretriggers');
    expect(mode('Shadow').getAttribute('aria-pressed')).toBe('true');
    expect(mode('Active').disabled).toBe(false);
  });
});

describe('Triggers, the address', () => {
  it('opens the trigger it names', async () => {
    renderApp({ path: '/settings/triggers?trigger=volume-waiting', backend: withTriggers(trigger('pod-restarts', 'Shadow'), trigger('volume-waiting', 'Active')) });
    await waitFor(() => expect(button('trig:volume-waiting')?.getAttribute('aria-expanded')).toBe('true'));
    expect(button('trig:pod-restarts').getAttribute('aria-expanded')).toBe('false');
  });
});

describe('Triggers, delete', () => {
  const PATH = `${TRIGGERS_PATH}/pod-restarts`;
  const ask = async (backend: FakeBackend) => {
    renderApp({ path: '/settings/triggers', backend });
    fireEvent.click(await find('trig:pod-restarts'));
    fireEvent.click(button('trigdel:pod-restarts'));
  };

  it('asks first, and Cancel deletes nothing', async () => {
    const backend = withTriggers(trigger('pod-restarts', 'Shadow'));
    await ask(backend);

    expect(screen.getByText('It stops watching at once. Sessions it already started are kept.', { exact: false })).toBeTruthy();
    fireEvent.click(button('trigdel:'));
    expect(button('trigdelyes:pod-restarts')).toBeNull();
    expect(backend.callsTo('DELETE', PATH)).toHaveLength(0);
  });

  it('deletes once confirmed', async () => {
    const backend = withTriggers(trigger('pod-restarts', 'Shadow'), trigger('volume-waiting', 'Shadow')).on('DELETE', PATH, () => {
      backend.on('GET', TRIGGERS_PATH, { items: [trigger('volume-waiting', 'Shadow')] });
      return {};
    });
    await ask(backend);

    fireEvent.click(button('trigdelyes:pod-restarts'));
    await waitFor(() => expect(button('trig:pod-restarts')).toBeNull());
    expect(button('trig:volume-waiting')).toBeTruthy();
    expect(backend.callsTo('DELETE', PATH)).toHaveLength(1);
    expect(toast().textContent).toContain('Deleted the trigger pod-restarts.');
  });

  it('keeps the trigger and says why when the delete is refused', async () => {
    const backend = withTriggers(trigger('pod-restarts', 'Shadow')).on('DELETE', PATH, () => apiError(500, 'Internal', 'etcd is not answering'));
    await ask(backend);

    fireEvent.click(button('trigdelyes:pod-restarts'));
    expect(await refusal()).toBe('Not saved. etcd is not answering');
    expect(button('trig:pod-restarts')).toBeTruthy();
    expect(button('trigdelyes:pod-restarts').disabled).toBe(false);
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
