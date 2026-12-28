import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { Preview, ProposalView } from '../api/exec';
import type { SessionSummary, WireRecord } from '../api/types';
import { basicRecords, defaultBackend, json, rec, renderApp, serveSession, SESSION_ID, sreConfig, SRECONFIG_PATH, sseStream, summary, type FakeBackend } from '../test/harness';

/* The states only a real server reaches, each driven with the status and body the Go
   code sends (pkg/sessions/server, pkg/ui/exec), on the Sessions page and in the Ask Kaddie tab. */

const box = (id: 'smsg' | 'msg' = 'smsg') => document.getElementById(id) as HTMLTextAreaElement;
const list = (id: 'smsgs' | 'msgs' = 'smsgs') => document.getElementById(id)!;
const button = (act_: string) => document.querySelector<HTMLButtonElement>(`[data-do="${act_}"]`)!;
const sendButton = (id: 'smsg' | 'msg' = 'smsg') => within(box(id).form!).getByRole('button', { name: 'Send' }) as HTMLButtonElement;

/** pkg/sessions/server writeError. */
const refused = (status: number, code: string, message: string, headers: Record<string, string> = {}) => () => json({ error: { code, message, retryable: false } }, status, headers);

const PATH = `/api/sessions/${SESSION_ID}`;

function withSession(records: WireRecord[] = basicRecords(), over: Partial<SessionSummary> = {}) {
  const s = summary(over);
  const b = defaultBackend().on('GET', '/api/sessions', { sessions: [s] });
  serveSession(b, { summary: s, records });
  const streams: ReturnType<typeof sseStream>[] = [];
  b.on('GET', `${PATH}/follow`, (c) => {
    const stream = sseStream(c.signal);
    streams.push(stream);
    return stream.response;
  });
  return { b, s, streams };
}

/** Opens the session on the Sessions page, or in the Ask Kaddie tab of the drawer. */
async function open(b: FakeBackend, where: 'page' | 'ask') {
  const app = renderApp({ path: where === 'page' ? PATH.replace('/api', '') : '/', backend: b });
  if (where === 'ask') act(() => app.services.ui.set((s) => ({ ...s, drawer: 'ask', askSession: SESSION_ID })));
  await within(document.body).findByText('Looking at the pod.');
  return app;
}

function type(text: string, id: 'smsg' | 'msg' = 'smsg') {
  fireEvent.change(box(id), { target: { value: text } });
  fireEvent.keyDown(box(id), { key: 'Enter' });
}

const WHERE = [
  ['page', 'smsg', 'smsgs'],
  ['ask', 'msg', 'msgs'],
] as const;

describe.each(WHERE)('halted (%s)', (where, id) => {
  const LINE = 'Kaddie is stopped by the kill switch. Nothing was sent.';

  it.each(['Halted', 'Enabled'] as const)('the 409 keeps the message and says so, with the run state read as %s', async (mode) => {
    const { b } = withSession();
    b.on('GET', SRECONFIG_PATH, sreConfig(mode)).on('POST', `${PATH}/messages`, refused(409, 'Halted', 'queue: halted'));
    await open(b, where);

    type('restart it', id);
    expect((await screen.findByRole('alert')).textContent).toBe(LINE);
    expect(box(id).value).toBe('restart it');
    expect(screen.getByText('Looking at the pod.')).toBeTruthy();
    expect(screen.queryByText(/so it can’t take a message/)).toBeNull();
  });
});

it('changes paused does not stop a message', async () => {
  const { b } = withSession();
  b.on('GET', SRECONFIG_PATH, sreConfig('ExecutionPaused')).on('POST', `${PATH}/messages`, () => json({ seq: 9, runQueued: true, followUpPending: false }, 202));
  await open(b, 'page');
  type('look again');
  await waitFor(() => expect(box().value).toBe(''));
  expect(screen.queryByRole('alert')).toBeNull();
});

describe('too many new sessions', () => {
  it.each([
    ['page', 'smsg', '/sessions'],
    ['ask', 'msg', '/'],
  ] as const)('the 429 says the server’s limit and when to try again (%s)', async (where, id, path) => {
    const b = defaultBackend().on('POST', '/api/sessions', refused(429, 'QuotaExceeded', 'quota: starts per hour exceeded: the limit is 20 in 1h0m0s', { 'Retry-After': '1800' }));
    const app = renderApp({ path, backend: b });
    if (where === 'ask') act(() => app.services.ui.set((s) => ({ ...s, drawer: 'ask' })));
    await waitFor(() => expect(box(id)).toBeTruthy());

    const before = Date.now();
    type('one more', id);
    const line = (await screen.findByRole('alert')).textContent!;
    const [, hours, minutes] = /^You have started 20 sessions this hour\. Try again at (\d{1,2}):(\d\d)\.$/.exec(line)!;
    const due = new Date(before + 1800_000);
    const said = new Date(due);
    said.setHours(Number(hours), Number(minutes), 0, 0);
    // The minute after the server's figure, never before it.
    expect((said.getTime() - due.getTime() + 864e5) % 864e5).toBeLessThanOrEqual(61_000);
    expect(box(id).value).toBe('one more');
  });
});

describe.each(WHERE)('message too long (%s)', (where, id) => {
  const LINE = 'This message is too long to send. The limit is 16 kB.';

  it('is said under the box from the length typed, and nothing is sent', async () => {
    const { b } = withSession();
    await open(b, where);

    fireEvent.change(box(id), { target: { value: 'a'.repeat(16 * 1024) } });
    expect(screen.queryByRole('alert')).toBeNull();
    expect(sendButton(id).disabled).toBe(false);

    // One byte over, counted in UTF-8 as the server counts it.
    const long = `${'a'.repeat(16 * 1024 - 1)}é`;
    type(long, id);
    expect(screen.getByRole('alert').textContent).toBe(LINE);
    expect(sendButton(id).disabled).toBe(true);
    expect(box(id).value).toBe(long);
    expect(b.callsTo('POST', `${PATH}/messages`)).toHaveLength(0);
  });

  it('a 413 from the server says the same', async () => {
    const { b } = withSession();
    b.on('POST', `${PATH}/messages`, refused(413, 'TooLarge', 'journal: record line over the store line limit: message is 20000 bytes, the limit is 16384'));
    await open(b, where);
    type('short here', id);
    expect((await screen.findByRole('alert')).textContent).toBe(LINE);
    expect(box(id).value).toBe('short here');
  });
});

describe.each(WHERE)('visibility lost (%s)', (where, id, ul) => {
  const LINE = 'You can’t see this session. It touched a namespace whose pod logs you may not read.';

  it('the stream’s end replaces the conversation with one line and keeps what was typed', async () => {
    const { b, streams } = withSession();
    await open(b, where);
    await waitFor(() => expect(streams).toHaveLength(1));
    fireEvent.change(box(id), { target: { value: 'half a thought' } });

    b.on('GET', '/api/sessions', { sessions: [] });
    act(() => streams[0]!.end('VisibilityLost'));
    expect(await screen.findByText(LINE)).toBeTruthy();
    expect(list(ul).children).toHaveLength(1);
    expect(screen.queryByText('Looking at the pod.')).toBeNull();
    expect(box(id).value).toBe('half a thought');
    expect(sendButton(id).disabled).toBe(true);
    if (where === 'page') {
      await waitFor(() => expect(button(`sess:${SESSION_ID}`)).toBeNull());
      expect(document.querySelector('[data-do="det"]')).toBeNull();
      expect(document.querySelector('#shead h1')).toBeNull();
    }
    expect(streams).toHaveLength(1);
  });

  it('a 403 VisibilityDenied on opening says the same', async () => {
    const { b } = withSession();
    b.on('GET', PATH, refused(403, 'VisibilityDenied', 'authn: visibility denied'));
    const app = renderApp({ path: where === 'page' ? `/sessions/${SESSION_ID}` : '/', backend: b });
    if (where === 'ask') act(() => app.services.ui.set((s) => ({ ...s, drawer: 'ask', askSession: SESSION_ID })));
    expect(await screen.findByText(LINE)).toBeTruthy();
    /* The conversation's own region: in the drawer, the Cluster page behind it has its own reads. */
    const region = document.getElementById(where === 'ask' ? 'drawer' : 'sessview')!;
    expect(within(region).queryByRole('button', { name: 'Retry' })).toBeNull();
  });
});

describe.each(WHERE)('deleted (%s)', (where, id, ul) => {
  const LINE = 'This session no longer exists.';

  it('the stream’s end leaves one line, and the list drops the row', async () => {
    const { b, streams } = withSession();
    const app = await open(b, where);
    await waitFor(() => expect(streams).toHaveLength(1));
    fireEvent.change(box(id), { target: { value: 'half a thought' } });

    // The list's next read is held: the row has to go without it.
    b.on('GET', '/api/sessions', () => new Promise<never>(() => undefined));
    act(() => streams[0]!.end('Deleted'));
    expect(await screen.findByText(LINE)).toBeTruthy();
    expect(list(ul).children).toHaveLength(1);
    expect(box(id).value).toBe('half a thought');
    expect(sendButton(id).disabled).toBe(true);
    if (where === 'page') await waitFor(() => expect(button(`sess:${SESSION_ID}`)).toBeNull());
    else {
      fireEvent.click(button('newchat'));
      expect(app.services.ui.get().askSession).toBeNull();
      expect(screen.getByText('Ask, or say what to build')).toBeTruthy();
    }
  });

  it('a 404 on opening says the same', async () => {
    const { b } = withSession();
    b.on('GET', PATH, refused(404, 'NotFound', 'journal: session not found'));
    const app = renderApp({ path: where === 'page' ? `/sessions/${SESSION_ID}` : '/', backend: b });
    if (where === 'ask') act(() => app.services.ui.set((s) => ({ ...s, drawer: 'ask', askSession: SESSION_ID })));
    expect(await screen.findByText(LINE)).toBeTruthy();
  });
});

describe.each(WHERE)('the stream dropped (%s)', (where) => {
  it.each(['LeaderLost', 'ServerShutdown', 'SlowConsumer'])('%s: reconnects from the last record without a word', async (reason) => {
    const { b, streams } = withSession();
    await open(b, where);
    await waitFor(() => expect(streams).toHaveLength(1));
    const before = document.body.textContent;

    act(() => streams[0]!.end(reason));
    // While it is down the page says nothing new.
    expect(document.body.textContent).toBe(before);
    await waitFor(() => expect(streams).toHaveLength(2), { timeout: 3000 });
    expect(b.callsTo('GET', `${PATH}/follow`)[1]!.headers['last-event-id']).toBe('8');
    act(() => streams[1]!.record(rec(9, 'message', { text: 'back again' }, { actor: 'human:alice' })));
    expect(await screen.findByText('back again')).toBeTruthy();
    expect(screen.getByText('Looking at the pod.')).toBeTruthy();
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

describe.each(WHERE)('records failed their check (%s)', (where, id) => {
  const LINE = 'This session’s records failed their integrity check. You can read them, but you can’t post to this session.';

  it('puts a banner above the conversation and turns posting off', async () => {
    const { b, s, streams } = withSession();
    await open(b, where);
    await waitFor(() => expect(streams).toHaveLength(1));
    fireEvent.change(box(id), { target: { value: 'half a thought' } });
    expect(sendButton(id).disabled).toBe(false);

    // As the stream says it: a summary whose integrity changed.
    act(() => streams[0]!.summary({ ...s, integrity: 'IntegrityFailed' }));
    const banner = await screen.findByRole('alert');
    expect(banner.textContent).toBe(LINE);
    expect(banner.closest('ul')).toBeNull();
    expect(screen.getByText('Looking at the pod.')).toBeTruthy();
    expect(sendButton(id).disabled).toBe(true);
    fireEvent.keyDown(box(id), { key: 'Enter' });
    expect(box(id).value).toBe('half a thought');
    expect(b.callsTo('POST', `${PATH}/messages`)).toHaveLength(0);
  });
});

/* ---------- A change ---------- */

const REQUEST = { verb: 'patch', apiVersion: 'v1', resource: 'configmaps', namespace: 'prod', name: 'settings', patchType: 'application/merge-patch+json', body: '{"data":{"a":"2"}}' };

const drafted = [...basicRecords(), rec(9, 'proposal_created', { name: 'settings', uid: 'uid-s', spec: {}, evidence: [] }, { run: 'run_01' })];

const view = (): ProposalView =>
  ({
    proposal: {
      apiVersion: 'kaddie.org/v1alpha1',
      kind: 'SREProposal',
      metadata: { name: 'settings', uid: 'uid-s', resourceVersion: '1', creationTimestamp: new Date().toISOString() },
      spec: { type: 'Api', sessionId: SESSION_ID, justification: 'Raises a.', api: { requests: [REQUEST] } },
    },
    static: [],
    renderFailed: false,
    highRisk: false,
  }) as unknown as ProposalView;

/** pkg/proposal/canact.go. */
const EXPLANATIONS = {
  Halted: 'Kaddie is halted, or its SREConfig is missing or not in mode Enabled. Nothing may be executed until an operator sets mode Enabled.',
  ExecutionPaused: 'Execution is paused. The agent may still propose, but nothing may be executed until an operator sets mode Enabled.',
  NotOpen: 'The proposal already has an outcome, so it can’t be acted on again.',
  Expired: 'The proposal has expired and can’t be acted on. Ask the agent for a new one.',
  Unresolvable: "Request 0 can't be executed: the cluster does not serve configmaps in v1.",
};
type Reason = keyof typeof EXPLANATIONS;

const preview = (reasons: Reason[] = [], hash = 'hash-1'): Preview => ({
  name: 'settings',
  uid: 'uid-s',
  resourceVersion: '1',
  canAct: reasons.map((reason) => ({ reason, explanation: EXPLANATIONS[reason] })),
  static: [],
  requests: [{ index: 0, resolved: true, dryRun: reasons.length ? { ok: false, reason: 'NotPreviewed' } : { ok: true }, diff: [], findings: [], likelyToFail: false }],
  highRisk: false,
  reasons: [],
  previewHash: hash,
});

function withChange() {
  const server = { preview: preview(), a: '1', mode: 'Enabled' as 'Enabled' | 'Halted' | 'ExecutionPaused', rv: 1 };
  const { b } = withSession(drafted, { proposals: ['settings'] });
  b.on('GET', SRECONFIG_PATH, () => ({ ...sreConfig(server.mode), metadata: { name: 'default', resourceVersion: String(server.rv) } }))
    .on('GET', '/api/proposals', () => ({ items: [view()] }))
    .on('GET', '/api/proposals/settings', view)
    .on('POST', '/api/proposals/settings/preview', () => server.preview)
    .on('GET', '/api/k8s/api/v1/namespaces/prod/configmaps/settings', () => ({ apiVersion: 'v1', kind: 'ConfigMap', metadata: { name: 'settings', namespace: 'prod' }, data: { a: server.a } }))
    .on('GET', '/api/k8s/api/v1', { resources: [{ name: 'configmaps', kind: 'ConfigMap', namespaced: true }] })
    .on('GET', '/api/k8s/apis', { groups: [] });
  return { b, server };
}

const card = () => document.querySelector<HTMLElement>('.card[data-prop="settings"]')!;
const ready = () => waitFor(() => expect(button('apply:settings')?.disabled).toBe(false));

describe.each(WHERE)('the change is gone (%s)', (where, _id, ul) => {
  it('is one line with its name', async () => {
    const { b } = withChange();
    b.on('GET', '/api/proposals/settings', refused(404, 'NotFound', 'no such proposal'));
    await open(b, where);
    await waitFor(() => expect(list(ul).textContent).toContain('Kaddie drafted the change settings. It is no longer stored.'));
    expect(list(ul).querySelector('[data-prop="settings"] code')!.textContent).toBe('settings');
    expect(list(ul).querySelector('.card')).toBeNull();
    expect(screen.getByText('Looking at the pod.')).toBeTruthy();
  });
});

describe.each(WHERE)('the change can’t be acted on (%s)', (where, id) => {
  it.each(Object.keys(EXPLANATIONS) as Reason[])('%s: Apply is off and the explanation stands in its place', async (reason) => {
    const { b, server } = withChange();
    server.preview = preview([reason]);
    await open(b, where);
    fireEvent.change(box(id), { target: { value: 'half a thought' } });

    expect(await screen.findByText(EXPLANATIONS[reason])).toBeTruthy();
    expect(button('apply:settings')).toBeNull();
    // The server refuses a dismiss for these three and takes it for the others.
    expect(button('dismiss:settings').disabled).toBe(['Halted', 'NotOpen', 'Expired'].includes(reason));
    expect(card().querySelector('table')).toBeTruthy();
    expect(box(id).value).toBe('half a thought');
  });

  it.each(['Halted', 'ExecutionPaused'] as const)('execute answering Refused says why (%s)', async (reason) => {
    const { b, server } = withChange();
    b.on('POST', '/api/proposals/settings/execute', () => {
      server.preview = preview([reason]);
      return { result: 'Refused', refusals: server.preview.canAct };
    });
    await open(b, where);
    await ready();
    fireEvent.click(button('apply:settings'));
    expect(await screen.findByText(EXPLANATIONS[reason])).toBeTruthy();
    expect(screen.getAllByText(EXPLANATIONS[reason])).toHaveLength(1);
    expect(button('apply:settings')).toBeNull();
  });

  it('the preview made just before applying can say it first, and nothing is sent', async () => {
    const { b, server } = withChange();
    await open(b, where);
    await ready();
    server.preview = preview(['ExecutionPaused'], 'hash-2');
    fireEvent.click(button('apply:settings'));
    expect(await screen.findByText(EXPLANATIONS.ExecutionPaused)).toBeTruthy();
    expect(b.callsTo('POST', '/api/proposals/settings/execute')).toHaveLength(0);
    expect(screen.queryByText(/Check the table/)).toBeNull();
  });
});

it('a change of run state asks for the preview again, both ways', async () => {
  const { b, server } = withChange();
  const app = await open(b, 'page');
  await ready();

  Object.assign(server, { mode: 'Halted', rv: 2, preview: preview(['Halted']) });
  await act(() => app.services.data.runState.refresh());
  expect(await screen.findByText(EXPLANATIONS.Halted)).toBeTruthy();
  expect(button('apply:settings')).toBeNull();

  Object.assign(server, { mode: 'Enabled', rv: 3, preview: preview() });
  await act(() => app.services.data.runState.refresh());
  await ready();
  expect(screen.queryByText(EXPLANATIONS.Halted)).toBeNull();
});

describe.each(WHERE)('the object moved (%s)', (where, id) => {
  const LINE = 'The cluster changed since this was tested. Nothing was sent. Check the table, then apply again.';

  it.each(['execute', 'preview'] as const)('found by the %s: the table is drawn again and Apply asks again', async (by) => {
    const { b, server } = withChange();
    b.on('POST', '/api/proposals/settings/execute', () => {
      server.a = '7';
      server.preview = preview([], 'hash-2');
      return { result: 'Changed', preview: server.preview };
    });
    await open(b, where);
    await ready();
    fireEvent.change(box(id), { target: { value: 'half a thought' } });
    const now = () => card().querySelector('tbody tr:not(.grp) td')!.textContent;
    await waitFor(() => expect(now()).toBe('1'));
    if (by === 'preview') Object.assign(server, { a: '7', preview: preview([], 'hash-2') });

    fireEvent.click(button('apply:settings'));
    expect(await screen.findByText(LINE)).toBeTruthy();
    await waitFor(() => expect(now()).toBe('7'));
    expect(b.callsTo('POST', '/api/proposals/settings/execute')).toHaveLength(by === 'execute' ? 1 : 0);
    await ready();
    expect(within(card()).getByText('Change to review')).toBeTruthy();
    expect(box(id).value).toBe('half a thought');
  });
});
