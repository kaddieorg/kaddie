import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { TriggerItem } from '../../api/k8s';
import type { TriggerInstance } from '../../api/types';
import { apiError, defaultBackend, json, kubeForbidden, renderApp, SSAR_PATH, summary, type FakeBackend } from '../../test/harness';

const BASE = '/api/k8s/apis/kaddie.org/v1alpha1/sretriggers';
const triggerPath = (name: string) => `${BASE}/${name}`;

const valid = { type: 'Valid', status: 'True', reason: 'Valid', message: '' };

function trigger(name: string, over: Partial<TriggerItem> = {}): TriggerItem {
  return {
    apiVersion: 'kaddie.org/v1alpha1',
    kind: 'SRETrigger',
    metadata: { name, resourceVersion: '11' },
    spec: {
      mode: 'Shadow',
      watch: { apiVersion: 'v1', resource: 'pods', when: 'object.status.phase == "Failed"', for: '5m', subject: 'owner(object)' },
      session: { goal: 'Find out why.' },
      controls: { cooldown: '1h' },
    },
    status: { instances: 3, firingInstances: 2, firedToday: 4, suppressedToday: { Cooldown: 5, Budget: 1 }, lastFired: '2026-12-19T10:00:00Z', conditions: [valid] },
    ...over,
  };
}

function instance(id: string, over: Partial<TriggerInstance> = {}): TriggerInstance {
  return {
    id,
    trigger: 'crashloop',
    mode: 'Active',
    source: 'watch',
    subject: { apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: 'web' },
    currentlyFiring: true,
    countFired: 3,
    lastFired: '2026-12-19T09:00:00Z',
    signal: { trigger: 'crashloop', fire: 3 },
    ...over,
  };
}

interface Opts {
  trigger?: TriggerItem | Response;
  instances?: TriggerInstance[] | Response;
  allow?: (verb: string, resource: string) => boolean;
}

function backend(name: string, o: Opts = {}): FakeBackend {
  const b = defaultBackend()
    .on('GET', BASE, { items: [] })
    .on('GET', triggerPath(name), () => (o.trigger instanceof Response ? o.trigger.clone() : (o.trigger ?? trigger(name))))
    .on('GET', `/api/triggers/${name}/instances`, () => (o.instances instanceof Response ? o.instances.clone() : { instances: o.instances ?? [] }))
    .on('GET', '/api/sessions', { sessions: [] })
    .on('PATCH', triggerPath(name), (c) => ({ ...trigger(name), spec: { ...trigger(name).spec, ...((c.body as { spec: object }).spec) } }));
  if (o.allow) {
    b.on('POST', SSAR_PATH, (c) => {
      const a = (c.body as { spec: { resourceAttributes: { verb: string; resource: string } } }).spec.resourceAttributes;
      return { status: { allowed: o.allow!(a.verb, a.resource) } };
    });
  }
  return b;
}

const open = (name: string, o: Opts = {}, tab = '') => {
  const b = backend(name, o);
  renderApp({ path: `/triggers/${name}${tab}`, backend: b });
  return b;
};

describe('trigger list (UT21)', () => {
  it('UT21 lists each trigger with source, mode, Valid, counts and suppressions by reason', async () => {
    const b = defaultBackend().on('GET', BASE, {
      items: [
        trigger('crashloop'),
        trigger('nightly', {
          spec: { mode: 'Active', schedule: { cron: '0 8 * * *' }, session: {} },
          status: { conditions: [{ type: 'Valid', status: 'False', reason: 'InvalidSchedule', message: 'bad cron' }] },
        }),
      ],
    });
    renderApp({ path: '/triggers', backend: b });
    const table = await screen.findByRole('table', { name: 'Triggers' });
    const row = (name: string) => within(table).getByRole('link', { name }).closest('tr')!;
    const crash = within(row('crashloop')).getAllByRole('cell').map((c) => c.textContent);
    expect(crash[0]).toContain('watch');
    expect(crash.slice(1)).toEqual(['Shadow', 'Valid', expect.any(String), '3', '2', '4', 'Cooldown 5, Budget 1']);
    const night = within(row('nightly')).getAllByRole('cell').map((c) => c.textContent);
    expect(night.slice(1, 3)).toEqual(['Active', 'Invalid (InvalidSchedule)']);
    expect(within(table).getByRole('link', { name: 'crashloop' }).getAttribute('href')).toBe('/triggers/crashloop');
  });

  it('UT25 a viewer who can’t list triggers sees the permission line', async () => {
    const b = defaultBackend().on('GET', BASE, kubeForbidden('list', 'sretriggers', 'kaddie.org'));
    renderApp({ path: '/triggers', backend: b });
    expect((await screen.findByText(/You lack list on sretriggers\.kaddie\.org/)).textContent).toBeTruthy();
  });
});

describe('instances (UT21)', () => {
  it('UT21 each instance shows its subject, firing, count and last fired, and an Active one links to exactly its sessions', async () => {
    const b = open(
      'crashloop',
      {
        trigger: trigger('crashloop', { spec: { ...trigger('crashloop').spec, mode: 'Active' } }),
        instances: [
          instance('tri_aaa', { countFired: 3 }),
          instance('tri_bbb', { subject: 'alert-7', source: 'webhook', currentlyFiring: false, countFired: 1, signal: 'a <b>bold</b>\u0007 signal' }),
          instance('tri_ccc', { subject: null, source: 'schedule', currentlyFiring: false, countFired: 9 }),
        ],
      },
      '?tab=instances',
    );
    const table = await screen.findByRole('table', { name: /Instances of the trigger in Active/ });
    expect(b.callsTo('GET', '/api/triggers/crashloop/instances')[0]!.search.get('mode')).toBe('Active');
    const rows = within(table).getAllByRole('row').slice(1);
    expect(rows).toHaveLength(3);

    const first = within(rows[0]!);
    const second = within(rows[1]!);
    const third = within(rows[2]!);
    const objectLink = first.getByRole('link', { name: /deployments prod\/web/ });
    expect(objectLink.getAttribute('href')).toBe('/resources/apps/v1/deployments/prod/web');
    expect(first.getAllByRole('cell').map((c) => c.textContent).slice(0, 2)).toEqual(['Yes', '3']);
    expect(first.getByRole('link', { name: /Sessions this instance started/ }).getAttribute('href')).toBe('/sessions?triggerInstance=tri_aaa');
    expect(second.getByRole('link', { name: /Sessions this instance started/ }).getAttribute('href')).toBe('/sessions?triggerInstance=tri_bbb');
    expect(second.getByText('alert-7')).toBeTruthy();
    expect(second.getAllByRole('cell').map((c) => c.textContent).slice(0, 2)).toEqual(['No', '1']);
    expect(third.getByText('the schedule')).toBeTruthy();
    expect(third.getAllByRole('cell')[1]!.textContent).toBe('9');
  });

  it('UT21 a Shadow instance shows its fire count and links to no sessions; the signal is shown as escaped text', async () => {
    open('crashloop', { instances: [instance('tri_s', { mode: 'Shadow', countFired: 12, signal: '<img src=x onerror=alert(1)>\u202e' })] }, '?tab=instances');
    const table = await screen.findByRole('table', { name: /Instances of the trigger in Shadow/ });
    expect(within(table).queryByRole('link', { name: /Sessions this instance started/ })).toBeNull();
    expect(within(table).getByText(/Shadow: none started/)).toBeTruthy();
    expect(within(table).getByText('12')).toBeTruthy();
    expect(table.querySelector('img')).toBeNull();
    expect(table.textContent).toContain('<img src=x onerror=alert(1)>');
    expect(table.querySelector('.text-escape')).not.toBeNull();
  });

  it('a Load more page that arrives after the mode changed is dropped', async () => {
    let mode = 'Shadow';
    let deliverLate: (v: object) => void = () => {};
    const b = open('crashloop', {}, '?tab=instances');
    b.on('GET', triggerPath('crashloop'), () => ({ ...trigger('crashloop'), spec: { ...trigger('crashloop').spec, mode } }));
    b.on('PATCH', triggerPath('crashloop'), (c) => {
      mode = (c.body as { spec: { mode: string } }).spec.mode;
      return { ...trigger('crashloop'), spec: { ...trigger('crashloop').spec, mode } };
    });
    b.on('GET', '/api/triggers/crashloop/instances', (c) => {
      if (c.search.get('pageToken')) return new Promise<object>((resolve) => (deliverLate = resolve));
      return c.search.get('mode') === 'Active'
        ? { instances: [instance('tri_a', { subject: 'active-one' })] }
        : { instances: [instance('tri_s', { mode: 'Shadow', subject: 'shadow-one' })], nextPageToken: 'p2' };
    });

    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    await waitFor(() => expect(b.callsTo('GET', '/api/triggers/crashloop/instances').some((c) => c.search.get('pageToken') === 'p2')).toBe(true));

    const promote = screen.getByRole('button', { name: 'Promote to Active' }) as HTMLButtonElement;
    await waitFor(() => expect(promote.disabled).toBe(false));
    fireEvent.click(promote);
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Promote to Active' }));
    const table = await screen.findByRole('table', { name: /Instances of the trigger in Active/ });
    await within(table).findByText('active-one');

    await act(async () => {
      deliverLate({ instances: [instance('tri_late', { mode: 'Shadow', subject: 'late-one' })] });
      await new Promise((r) => setTimeout(r, 50));
    });
    expect(screen.queryByText('late-one')).toBeNull();
    expect(screen.queryByText('shadow-one')).toBeNull();
    expect(within(screen.getByRole('table', { name: /Instances of the trigger in Active/ })).getByText('active-one')).toBeTruthy();
  });

  it('UT25 without get on sresessions the tab names the missing permission', async () => {
    open('crashloop', { instances: apiError(403, 'Forbidden', 'nope') }, '?tab=instances');
    expect(await screen.findByText(/You lack get on sresessions\.kaddie\.org/)).toBeTruthy();
    expect(screen.getByText(/Instances need/).textContent).toContain('sretrigger');
  });
});

describe('sessions by trigger', () => {
  it('UT21 lists the sessions filtered by this trigger', async () => {
    const b = open('crashloop', {}, '?tab=sessions');
    b.on('GET', '/api/sessions', { sessions: [summary({ id: 'ses_9', source: 'Trigger', trigger: 'crashloop', title: 'web crashlooping' })] });
    expect(await screen.findByRole('link', { name: 'web crashlooping' })).toBeTruthy();
    const call = b.callsTo('GET', '/api/sessions').pop()!;
    expect(call.search.get('trigger')).toBe('crashloop');
    expect(screen.getByRole('link', { name: /All sessions this trigger started/ }).getAttribute('href')).toBe('/sessions?trigger=crashloop');
  });
});

describe('promote and return (UT21, HT17)', () => {
  it('UT21 promoting states how many Shadow instances fire and patches spec.mode only after the dialog is confirmed', async () => {
    const b = open('crashloop');
    const promote = await screen.findByRole('button', { name: 'Promote to Active' });
    await waitFor(() => expect((promote as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(promote);
    const dialog = await screen.findByRole('dialog', { name: /Promote crashloop to Active/ });
    expect(dialog.textContent).toMatch(/2 Shadow instances are firing now/);
    expect(dialog.textContent).toMatch(/every condition that holds now/);
    expect(b.callsTo('PATCH', triggerPath('crashloop'))).toHaveLength(0);

    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(b.callsTo('PATCH', triggerPath('crashloop'))).toHaveLength(0);

    fireEvent.click(screen.getByRole('button', { name: 'Promote to Active' }));
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Promote to Active' }));
    await waitFor(() => expect(b.callsTo('PATCH', triggerPath('crashloop'))).toHaveLength(1));
    const patch = b.callsTo('PATCH', triggerPath('crashloop'))[0]!;
    expect(patch.body).toEqual({ spec: { mode: 'Active' } });
    expect(patch.headers['content-type']).toBe('application/merge-patch+json');
    expect(b.calls.filter((c) => ['PUT', 'POST'].includes(c.method) && c.path.startsWith(BASE))).toHaveLength(0);
  });

  it('UT21 an invalid trigger can’t be promoted, and the dialog says why', async () => {
    const b = open('crashloop', {
      trigger: trigger('crashloop', { status: { conditions: [{ type: 'Valid', status: 'False', reason: 'InvalidExpression', message: 'when: no such key' }] } }),
    });
    const promote = await screen.findByRole('button', { name: 'Promote to Active' });
    await waitFor(() => expect((promote as HTMLButtonElement).disabled).toBe(false));
    expect(screen.getByText(/Can’t be promoted yet/).textContent).toContain('InvalidExpression');
    fireEvent.click(promote);
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByRole('alert').textContent).toMatch(/can’t be promoted.*InvalidExpression.*when: no such key/);
    const confirm = within(dialog).getByRole('button', { name: 'Promote to Active' }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    fireEvent.click(confirm);
    expect(b.callsTo('PATCH', triggerPath('crashloop'))).toHaveLength(0);
  });

  it('UT21 a trigger kaddie-sessions has not evaluated can’t be promoted either', async () => {
    open('crashloop', { trigger: trigger('crashloop', { status: {} }) });
    expect((await screen.findByText(/Can’t be promoted yet/)).textContent).toMatch(/not reported whether this trigger is valid/);
  });

  it('UT21 an Unreadable trigger links to the read-scope manager', async () => {
    open('crashloop', {
      trigger: trigger('crashloop', { status: { conditions: [{ type: 'Valid', status: 'False', reason: 'Unreadable', message: 'the agent can’t list certificates' }] } }),
    });
    const link = await screen.findByRole('link', { name: 'read-scope manager' });
    expect(link.getAttribute('href')).toBe('/scope');
    expect(screen.getAllByText(/the agent can’t list certificates/).length).toBeGreaterThan(0);
  });

  it('UT21 an Active trigger returns to Shadow with a merge patch of spec.mode', async () => {
    const b = open('crashloop', { trigger: trigger('crashloop', { spec: { ...trigger('crashloop').spec, mode: 'Active' } }) });
    const ret = await screen.findByRole('button', { name: 'Return to Shadow' });
    await waitFor(() => expect((ret as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(ret);
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Return to Shadow' }));
    await waitFor(() => expect(b.callsTo('PATCH', triggerPath('crashloop'))).toHaveLength(1));
    expect(b.callsTo('PATCH', triggerPath('crashloop'))[0]!.body).toEqual({ spec: { mode: 'Shadow' } });
  });

  it('UT25 without patch on the trigger the promote control is off and says what it needs', async () => {
    open('crashloop', { allow: (verb) => verb !== 'patch' });
    const promote = (await screen.findByRole('button', { name: 'Promote to Active' })) as HTMLButtonElement;
    await waitFor(() => expect(screen.getByText(/Requires patch on sretriggers\.kaddie\.org/)).toBeTruthy());
    expect(promote.disabled).toBe(true);
  });
});

describe('the trigger view', () => {
  it('shows the spec as fields and YAML and the status counters, deep-linkable by name', async () => {
    open('crashloop');
    expect(await screen.findByRole('heading', { level: 1, name: 'Trigger crashloop' })).toBeTruthy();
    const spec = await screen.findByRole('region', { name: 'Spec YAML' });
    expect(spec.textContent).toContain('subject: owner(object)');
    expect(screen.getByText('owner(object)')).toBeTruthy();
    const status = screen.getByRole('region', { name: 'Status' });
    expect(status.textContent).toContain('Cooldown 5, Budget 1');
    expect(status.textContent).toContain('Fired today4');
  });

  it('says so when the trigger does not exist or can’t be seen', async () => {
    open('ghost', { trigger: json({ kind: 'Status', reason: 'NotFound', code: 404, message: 'x' }, 404) });
    expect(await screen.findByText(/There is no trigger named/)).toBeTruthy();
  });

  it('UT25 a viewer who can’t get the trigger sees the permission line', async () => {
    open('crashloop', { trigger: kubeForbidden('get', 'sretriggers', 'kaddie.org') });
    expect(await screen.findByText(/You lack get on sretriggers\.kaddie\.org/)).toBeTruthy();
  });
});

describe('the YAML editor and Create (UT21)', () => {
  const editorText = async () => (await screen.findByLabelText('Trigger (YAML)')) as HTMLTextAreaElement;

  it('dry runs with dryRun=All and shows the diff before anything is applied', async () => {
    const b = open('crashloop');
    b.on('PUT', triggerPath('crashloop'), (c) => {
      const body = c.body as TriggerItem;
      return { ...body, metadata: { ...body.metadata, resourceVersion: c.search.get('dryRun') ? '11' : '12' } };
    });
    const area = await editorText();
    fireEvent.change(area, { target: { value: area.value.replace('cooldown: 1h', 'cooldown: 2h') } });
    const apply = screen.getByRole('button', { name: 'Apply trigger' }) as HTMLButtonElement;
    await waitFor(() => expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(false));
    expect(apply.disabled).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    const result = await screen.findByRole('region', { name: 'Dry run result' });
    expect(within(result).getByText('spec.controls.cooldown')).toBeTruthy();
    expect(result.textContent).toContain('"1h"');
    expect(result.textContent).toContain('"2h"');
    const puts = b.callsTo('PUT', triggerPath('crashloop'));
    expect(puts).toHaveLength(1);
    expect(puts[0]!.search.get('dryRun')).toBe('All');

    expect(apply.disabled).toBe(false);
    fireEvent.click(apply);
    await waitFor(() => expect(b.callsTo('PUT', triggerPath('crashloop'))).toHaveLength(2));
    expect(b.callsTo('PUT', triggerPath('crashloop'))[1]!.search.get('dryRun')).toBeNull();
  });

  it('an edit changed after the dry run must be dry run again', async () => {
    const b = open('crashloop');
    b.on('PUT', triggerPath('crashloop'), (c) => c.body as object);
    const area = await editorText();
    fireEvent.change(area, { target: { value: area.value.replace('cooldown: 1h', 'cooldown: 2h') } });
    await waitFor(() => expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    await screen.findByRole('region', { name: 'Dry run result' });
    fireEvent.change(area, { target: { value: area.value.replace('cooldown: 2h', 'cooldown: 3h') } });
    expect((screen.getByRole('button', { name: 'Apply trigger' }) as HTMLButtonElement).disabled).toBe(true);
  });

  it('the editor never sets a trigger Active: that takes the promote dialog', async () => {
    const b = open('crashloop');
    b.on('PUT', triggerPath('crashloop'), (c) => c.body as object);
    const area = await editorText();
    fireEvent.change(area, { target: { value: area.value.replace('mode: Shadow', 'mode: Active') } });
    await waitFor(() => expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    const result = await screen.findByRole('region', { name: 'Dry run result' });
    expect(within(result).getByRole('alert').textContent).toMatch(/Only the Promote dialog does that/);
    expect((screen.getByRole('button', { name: 'Apply trigger' }) as HTMLButtonElement).disabled).toBe(true);
    expect(b.callsTo('PUT', triggerPath('crashloop')).every((c) => c.search.get('dryRun') === 'All')).toBe(true);
  });

  function versioned(name: string) {
    const server = { rv: '11', trigger: trigger(name) };
    const b = open(name);
    b.on('GET', triggerPath(name), () => ({ ...server.trigger, metadata: { ...server.trigger.metadata, resourceVersion: server.rv } }));
    b.on('PUT', triggerPath(name), (c) => {
      const body = c.body as TriggerItem;
      if (body.metadata.resourceVersion !== server.rv) return json({ kind: 'Status', reason: 'Conflict', code: 409, message: 'the object has been modified' }, 409);
      if (c.search.get('dryRun')) return body;
      server.rv = String(Number(server.rv) + 1);
      server.trigger = body;
      return { ...body, metadata: { ...body.metadata, resourceVersion: server.rv } };
    });
    return { b, server };
  }

  const dryRunNow = async () => {
    await waitFor(() => expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    await screen.findByRole('region', { name: 'Dry run result' });
  };

  it('a status write while you edit keeps your edit, and it applies at the live resource version', async () => {
    const { b, server } = versioned('crashloop');
    const area = await editorText();
    fireEvent.change(area, { target: { value: area.value.replace('cooldown: 1h', 'cooldown: 2h') } });
    await dryRunNow();

    server.rv = '12';
    server.trigger = trigger('crashloop', { status: { ...trigger('crashloop').status, firedToday: 9 } });
    fireEvent.click(screen.getByRole('button', { name: 'Apply trigger' }));
    const alert = await screen.findByText(/nothing was applied/);
    await waitFor(() => expect(alert.textContent).toMatch(/Only its status changed/));
    expect((await editorText()).value).toContain('cooldown: 2h');

    await dryRunNow();
    fireEvent.click(screen.getByRole('button', { name: 'Apply trigger' }));
    await waitFor(() => expect(server.rv).toBe('13'));
    const puts = b.callsTo('PUT', triggerPath('crashloop'));
    expect(puts.map((c) => (c.body as TriggerItem).metadata.resourceVersion)).toEqual(['11', '11', '12', '12']);
    expect((server.trigger.spec as { controls: { cooldown: string } }).controls.cooldown).toBe('2h');
  });

  it('after Apply the editor shows the applied YAML while the re-read is pending and after it lands', async () => {
    const { b, server } = versioned('crashloop');
    const area = await editorText();
    fireEvent.change(area, { target: { value: area.value.replace('cooldown: 1h', 'cooldown: 2h') } });
    await dryRunNow();

    let release = () => {};
    b.on(
      'GET',
      triggerPath('crashloop'),
      () =>
        new Promise((resolve) => {
          release = () => resolve({ ...server.trigger, metadata: { ...server.trigger.metadata, resourceVersion: server.rv } });
        }),
    );
    const reads = b.callsTo('GET', triggerPath('crashloop')).length;
    fireEvent.click(screen.getByRole('button', { name: 'Apply trigger' }));
    await screen.findByText(/The trigger was applied/);
    await waitFor(() => expect(b.callsTo('GET', triggerPath('crashloop')).length).toBeGreaterThan(reads));
    expect((await editorText()).value).toContain('cooldown: 2h');
    expect((await editorText()).value).not.toContain('cooldown: 1h');

    act(() => release());
    const spec = await screen.findByRole('region', { name: 'Spec YAML' });
    await waitFor(() => expect(spec.textContent).toContain('cooldown: 2h'));
    expect((await editorText()).value).toContain('cooldown: 2h');
    expect(screen.queryByRole('button', { name: 'Reload the live trigger' })).toBeNull();
  });

  it('someone else’s change while you edit keeps your edit and offers to reload the live trigger', async () => {
    const { server } = versioned('crashloop');
    const area = await editorText();
    fireEvent.change(area, { target: { value: area.value.replace('cooldown: 1h', 'cooldown: 2h') } });
    await dryRunNow();

    server.rv = '12';
    server.trigger = trigger('crashloop', { spec: { ...trigger('crashloop').spec, session: { goal: 'Someone else’s goal.' } } });
    fireEvent.click(screen.getByRole('button', { name: 'Apply trigger' }));
    await waitFor(() => expect(screen.getByText(/nothing was applied/).textContent).toContain('spec.session.goal'));
    expect((await editorText()).value).toContain('cooldown: 2h');
    expect(server.rv).toBe('12');

    fireEvent.click(screen.getByRole('button', { name: 'Reload the live trigger' }));
    const reloaded = await editorText();
    expect(reloaded.value).toContain('Someone else’s goal.');
    expect(reloaded.value).toContain('cooldown: 1h');
    expect(screen.queryByText(/nothing was applied/)).toBeNull();
  });

  it('shows the API server’s refusal of a dry run', async () => {
    const b = open('crashloop');
    b.on('PUT', triggerPath('crashloop'), json({ kind: 'Status', reason: 'Invalid', code: 422, message: 'spec.watch.for: must match pattern' }, 422));
    await editorText();
    await waitFor(() => expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    expect((await screen.findByRole('alert', {}, { timeout: 3000 })).textContent).toMatch(/must match pattern/);
  });

  it('Create starts from an example per source, in Shadow, and creates it only after a dry run', async () => {
    const b = defaultBackend().on('GET', BASE, { items: [] });
    b.on('POST', BASE, (c) => ({ ...(c.body as object), metadata: { ...(c.body as TriggerItem).metadata, resourceVersion: '1' } }));
    renderApp({ path: '/triggers', backend: b });
    const area = await editorText();
    expect(area.value).toContain('mode: Shadow');
    expect(area.value).toContain('watch:');
    for (const [source, marker] of [['schedule', 'cron:'], ['webhook', 'path:'], ['watch', 'resource: pods']] as const) {
      fireEvent.change(screen.getByLabelText('Example for a source'), { target: { value: source } });
      expect(area.value).toContain(marker);
      expect(area.value).toContain('mode: Shadow');
    }
    expect(screen.getByRole('button', { name: 'Create trigger' }).hasAttribute('disabled')).toBe(true);
    await waitFor(() => expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole('button', { name: 'Dry run' }));
    await screen.findByRole('region', { name: 'Dry run result' });
    expect(b.callsTo('POST', BASE).map((c) => c.search.get('dryRun'))).toEqual(['All']);
    fireEvent.click(screen.getByRole('button', { name: 'Create trigger' }));
    await waitFor(() => expect(b.callsTo('POST', BASE)).toHaveLength(2));
    const created = b.callsTo('POST', BASE)[1]!;
    expect(created.search.get('dryRun')).toBeNull();
    expect((created.body as TriggerItem).spec?.mode).toBe('Shadow');
    expect(await screen.findByRole('link', { name: /Open example-crashloop/ })).toBeTruthy();
  });

  it('UT25 without create on sretriggers the Create controls are off', async () => {
    const b = defaultBackend().on('GET', BASE, { items: [] }).on('POST', SSAR_PATH, (c) => {
      const a = (c.body as { spec: { resourceAttributes: { verb: string } } }).spec.resourceAttributes;
      return { status: { allowed: a.verb !== 'create' } };
    });
    renderApp({ path: '/triggers', backend: b });
    await editorText();
    await waitFor(() => expect(screen.getByText(/Requires create on sretriggers\.kaddie\.org/)).toBeTruthy());
    expect((screen.getByRole('button', { name: 'Dry run' }) as HTMLButtonElement).disabled).toBe(true);
  });
});
