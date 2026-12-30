import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { Preview, ProposalView } from '../api/exec';
import type { SessionSummary, WireRecord } from '../api/types';
import { hostileRecords, LITERALS, PLANTED_URLS } from '../test/corpus';
import {
  apiError,
  basicRecords,
  defaultBackend,
  json,
  rec,
  renderApp,
  serveSession,
  SESSION_ID,
  sseStream,
  summary,
  type FakeBackend,
} from '../test/harness';

/* The Sessions page: what survives a sign-in, keys, focus, writes on their way and each state of a read. */

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
});

const box = () => document.getElementById('smsg') as HTMLTextAreaElement;
const talk = () => document.getElementById('smsgs')!;
const rail = () => document.getElementById('rail') ?? document.getElementById('sessview')!;
const button = (act_: string) => document.querySelector<HTMLButtonElement>(`[data-do="${act_}"]`)!;

/** A backend with one session, followed by a stream that stays open. */
function withSession(records: WireRecord[] = basicRecords(), over: Partial<SessionSummary> = {}): FakeBackend {
  const s = summary(over);
  const b = defaultBackend().on('GET', '/api/sessions', { sessions: [s] });
  serveSession(b, { summary: s, records });
  b.on('GET', `/api/sessions/${s.id}/follow`, (c) => sseStream(c.signal).response);
  return b;
}

/** A promise a test settles when it wants the server to answer. */
function held<T>() {
  let answer!: (v: T) => void;
  const promise = new Promise<T>((resolve) => (answer = resolve));
  return { promise, answer };
}

const POSTED = `/api/sessions/${SESSION_ID}/messages`;
const posts = (b: FakeBackend) => b.callsTo('POST', POSTED);

describe('the message box', () => {
  it('sends on Enter and not on Shift and Enter', async () => {
    const b = withSession().on('POST', POSTED, { seq: 9, pending: false });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await within(document.body).findByText('Looking at the pod.');

    fireEvent.change(box(), { target: { value: 'one' } });
    fireEvent.keyDown(box(), { key: 'Enter', shiftKey: true });
    expect(posts(b)).toHaveLength(0);

    fireEvent.keyDown(box(), { key: 'Enter' });
    await waitFor(() => expect(box().value).toBe(''));
    expect(posts(b).map((c) => (c.body as { text: string }).text)).toEqual(['one']);
  });

  it('keeps the words and shows the server’s message when the send fails', async () => {
    const b = withSession().on('POST', POSTED, apiError(503, 'Unavailable', 'the queue is full'));
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await within(document.body).findByText('Looking at the pod.');

    fireEvent.change(box(), { target: { value: 'one' } });
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(await screen.findByText('the queue is full')).toBeTruthy();
    expect(box().value).toBe('one');
  });

  it('keeps the draft through a sign-in that expired in the middle of a send', async () => {
    const b = withSession().on('POST', POSTED, apiError(401, 'Unauthenticated', 'token expired'));
    const { services } = renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await within(document.body).findByText('Looking at the pod.');

    fireEvent.change(box(), { target: { value: 'half a thought' } });
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(await screen.findByText('Your sign-in expired. Sign in again to continue where you were.')).toBeTruthy();
    expect(window.sessionStorage.getItem('kaddie.ui')).toContain('half a thought');

    act(() => services.tokens.set({ idToken: 'kube-token-456', expiresAtMs: Date.now() + 3_600_000 }));
    await waitFor(() => expect(box()?.value).toBe('half a thought'));
  });

  it('takes the focus on New session, and a new session starts with the first message', async () => {
    const b = withSession().on('POST', '/api/sessions', { sessionId: SESSION_ID });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await within(document.body).findByText('Looking at the pod.');

    fireEvent.click(button('newsess'));
    await waitFor(() => expect(document.activeElement).toBe(box()));
    expect(box().placeholder).toBe('Ask, or describe a change');
    expect(within(talk()).getByText('Ask, or say what to build')).toBeTruthy();

    fireEvent.change(box(), { target: { value: 'Why is payments crashlooping?' } });
    fireEvent.keyDown(box(), { key: 'Enter' });
    await within(document.body).findByText('Looking at the pod.');
    expect(b.callsTo('POST', '/api/sessions')).toHaveLength(1);
  });
});

describe('a session that waits', () => {
  const at = (day: number, hour: number, minute: number) => new Date(2026, 11, day, hour, minute);

  it.each([
    ['the time today', at(2, 9, 5), 'Waiting. The next check is due at 09:05.'],
    ['the day as well when it is not today', at(3, 0, 10), 'Waiting. The next check is due at Thu 3 Dec, 00:10.'],
  ])('says when the next check is due: %s', async (_, wake, text) => {
    vi.spyOn(Date, 'now').mockReturnValue(at(2, 9, 0).getTime());
    const b = withSession(basicRecords(), {
      currentRun: undefined,
      lastRun: { id: 'run_1', outcome: 'Completed', reason: 'Waiting', endedAt: at(2, 9, 0).toISOString(), summary: '', wakeAt: wake.toISOString() },
    });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await within(document.body).findByText('Looking at the pod.');
    const line = within(talk()).getByText(/^Waiting\./);
    expect(line.textContent).toBe(text);
    expect(line.closest('li')?.querySelector('.spin')).toBeNull();
  });
});

describe('deleting a session', () => {
  it('asks first, then leaves the list without it and puts the focus on New session', async () => {
    let gone = false;
    const b = withSession()
      .on('GET', '/api/sessions', () => ({ sessions: gone ? [] : [summary()] }))
      .on('DELETE', `/api/sessions/${SESSION_ID}`, () => {
        gone = true;
        return undefined;
      });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await within(document.body).findByText('Looking at the pod.');
    // Details start shut in a window this narrow.
    fireEvent.click(button('det'));

    fireEvent.click(button(`del:${SESSION_ID}`));
    expect(screen.getByText('Delete this session for everyone?')).toBeTruthy();
    expect(b.callsTo('DELETE', `/api/sessions/${SESSION_ID}`)).toHaveLength(0);

    fireEvent.click(button(`delyes:${SESSION_ID}`));
    await waitFor(() => expect(button(`sess:${SESSION_ID}`)).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(button('newsess')));
    expect(screen.getByText('Deleted: Why is payments crashlooping?')).toBeTruthy();
  });
});

/* ---------- The Ask Kaddie tab ---------- */

describe('the Ask Kaddie tab', () => {
  const ask = () => document.getElementById('msg') as HTMLTextAreaElement;
  const msgs = () => document.getElementById('msgs')!;
  const say = (text: string) => {
    fireEvent.change(ask(), { target: { value: text } });
    fireEvent.keyDown(ask(), { key: 'Enter' });
  };

  it('starts a session with the first message, posts to it after that, and starts over on New', async () => {
    const b = withSession().on('POST', '/api/sessions', { sessionId: SESSION_ID }).on('POST', POSTED, { seq: 9 });
    const { services } = renderApp({ backend: b });
    act(() => services.ui.set((s) => ({ ...s, drawer: 'ask' })));
    expect(within(msgs()).getByText('Ask, or say what to build')).toBeTruthy();
    expect(button('newchat').hidden).toBe(true);

    say('Why is payments crashlooping?');
    await within(document.body).findByText('Looking at the pod.');
    expect(ask().value).toBe('');
    expect(services.ui.get().askSession).toBe(SESSION_ID);

    say('and now?');
    await waitFor(() => expect(posts(b)).toHaveLength(1));
    expect(posts(b)[0]!.body).toMatchObject({ text: 'and now?' });
    await waitFor(() => expect(ask().value).toBe(''));

    fireEvent.click(button('newchat'));
    expect(services.ui.get().askSession).toBeNull();
    expect(within(msgs()).getByText('Ask, or say what to build')).toBeTruthy();
    expect(within(msgs()).queryByText('Looking at the pod.')).toBeNull();

    say('something else');
    await waitFor(() => expect(b.callsTo('POST', '/api/sessions')).toHaveLength(2));
    expect(b.callsTo('POST', '/api/sessions')[1]!.body).toMatchObject({ message: 'something else' });
  });
});

/* ---------- Following the conversation ---------- */

describe('new records', () => {
  it('are followed only while the person is at the end', async () => {
    let stream!: ReturnType<typeof sseStream>;
    const b = withSession().on('GET', `/api/sessions/${SESSION_ID}/follow`, (c) => (stream = sseStream(c.signal)).response);
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await within(document.body).findByText('Looking at the pod.');
    await waitFor(() => expect(stream).toBeTruthy());

    // jsdom lays nothing out, so the list is given a height and its contents grow with each row.
    const el = talk();
    let top = 0;
    Object.defineProperties(el, {
      clientHeight: { get: () => 400 },
      scrollHeight: { get: () => el.children.length * 200 },
      scrollTop: { get: () => top, set: (v: number) => (top = v) },
    });
    const arrives = async (seq: number, text: string) => {
      act(() => stream.record(rec(seq, 'message', { text }, { actor: 'human:sam' })));
      await within(el).findByText(text);
      await act(async () => {});
    };

    await arrives(9, 'at the end');
    expect(top).toBe(el.scrollHeight);

    top = 100;
    fireEvent.scroll(el);
    await arrives(10, 'while reading above');
    expect(top).toBe(100);
    expect(button('tolast').hidden).toBe(false);

    top = el.scrollHeight - el.clientHeight - 20;
    fireEvent.scroll(el);
    await arrives(11, 'back at the end');
    expect(top).toBe(el.scrollHeight);
    expect(button('tolast').hidden).toBe(true);
  });
});

/* ---------- A change ---------- */

const REQUESTS = [
  { verb: 'create', apiVersion: 'v1', resource: 'namespaces', namespace: '', name: 'reports', body: '{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"reports"}}' },
  { verb: 'create', apiVersion: 'v1', resource: 'configmaps', namespace: 'reports', name: 'settings', body: '{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"reports"},"data":{"a":"1"}}' },
];

interface Served {
  version: number;
  execution?: { phase?: string; actedBy: string; actedAt: string; results: { index: number; outcome: string; message?: string }[] };
}

const view = (s: Served): ProposalView =>
  ({
    proposal: {
      apiVersion: 'kaddie.org/v1alpha1',
      kind: 'SREProposal',
      metadata: { name: 'reports', uid: 'uid-reports', resourceVersion: String(s.version), creationTimestamp: new Date().toISOString(), namespace: 'kaddie-system' },
      spec: { type: 'Api', sessionId: SESSION_ID, justification: 'Sets up reports.', api: { requests: REQUESTS } },
      ...(s.execution ? { status: { execution: s.execution } } : {}),
    },
    static: [],
    renderFailed: false,
    highRisk: false,
  }) as unknown as ProposalView;

const notFound = { ok: false, status: 404, reason: 'NotFound', message: 'namespaces "reports" not found' };

const preview = (s: Served): Preview => ({
  name: 'reports',
  uid: 'uid-reports',
  resourceVersion: String(s.version),
  canAct: [],
  static: [],
  requests: REQUESTS.map((_, index) => ({ index, resolved: true, dryRun: index === 0 || s.version > 1 ? { ok: true } : notFound, diff: [], findings: [], likelyToFail: false })),
  highRisk: false,
  reasons: [],
  previewHash: `hash-${s.version}`,
});

const drafted = [
  ...basicRecords(),
  rec(9, 'proposal_created', { name: 'reports', uid: 'uid-reports', spec: { type: 'Api', justification: 'Sets up reports.', api: { requests: REQUESTS } }, evidence: [] }, { run: 'run_01' }),
];

function withChange(state: Served = { version: 1 }) {
  const b = withSession(drafted, { proposals: ['reports'] })
    .on('GET', '/api/proposals', () => ({ items: [view(state)] }))
    .on('GET', '/api/proposals/reports', () => view(state))
    .on('POST', '/api/proposals/reports/preview', () => preview(state))
    .on('GET', '/api/k8s/api/v1', {
      resources: [
        { name: 'namespaces', kind: 'Namespace', namespaced: false },
        { name: 'configmaps', kind: 'ConfigMap', namespaced: true },
      ],
    })
    .on('GET', '/api/k8s/apis', { groups: [] });
  return { b, state };
}

const EXECUTE = '/api/proposals/reports/execute';
const DISMISS = '/api/proposals/reports/dismiss';
const SSAR = '/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews';

const openChange = async (b: FakeBackend) => {
  renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
  await waitFor(() => expect(button('apply:reports')?.disabled).toBe(false));
};

const ran = { index: 0, outcome: 'Succeeded' };

/** Execute as the server does it: it pauses before the step whose dry run had not passed. */
function pauses(b: FakeBackend, state: Served) {
  b.on('POST', EXECUTE, () => {
    const first = !state.execution;
    const results = first ? [ran] : [ran, { index: 1, outcome: 'Succeeded' }];
    state.execution = { actedBy: 'alice', actedAt: new Date().toISOString(), results, ...(first ? {} : { phase: 'Executed' }) };
    state.version += 1;
    return first ? { result: 'Paused', results, stoppedBefore: 1, stopReason: `Its dry run did not pass when you approved: ${notFound.message}`, statusRecorded: true } : { result: 'Executed', phase: 'Executed', results, statusRecorded: true };
  });
}

describe('applying a change', () => {
  it('shows the write on the button until the server answers', async () => {
    const { b, state } = withChange();
    const answer = held<Response>();
    b.on('POST', EXECUTE, () => answer.promise);
    await openChange(b);

    fireEvent.click(button('apply:reports'));
    await waitFor(() => expect(button('apply:reports').getAttribute('aria-busy')).toBe('true'));
    expect(button('apply:reports').disabled).toBe(true);
    expect(button('dismiss:reports').disabled).toBe(true);
    expect(button('apply:reports').querySelector('.spin')).toBeTruthy();

    state.execution = { phase: 'Executed', actedBy: 'alice', actedAt: new Date().toISOString(), results: [ran, { index: 1, outcome: 'Succeeded' }] };
    state.version += 1;
    await act(async () => answer.answer(json({ result: 'Executed', phase: 'Executed', results: state.execution!.results, statusRecorded: true })));
    expect(await screen.findByText('Change applied')).toBeTruthy();
  });

  it('says so in a toast, with a way back, when the change lands after the person left its conversation', async () => {
    const { b, state } = withChange();
    const answer = held<Response>();
    b.on('POST', EXECUTE, () => answer.promise);
    await openChange(b);

    fireEvent.click(button('apply:reports'));
    await waitFor(() => expect(b.callsTo('POST', EXECUTE).length).toBe(1));
    fireEvent.click(button('go:cluster'));
    await waitFor(() => expect(document.getElementById('smsgs')).toBeNull());

    state.execution = { phase: 'Executed', actedBy: 'alice', actedAt: new Date().toISOString(), results: [ran, { index: 1, outcome: 'Succeeded' }] };
    state.version += 1;
    await act(async () => answer.answer(json({ result: 'Executed', phase: 'Executed', results: state.execution!.results, statusRecorded: true })));

    const toast = await screen.findByText(/^Applied: /);
    fireEvent.click(within(toast.parentElement!).getByRole('button', { name: 'Open' }));
    // The Ask Kaddie tab opens on the session that drafted the change, at the change.
    await waitFor(() => expect(document.querySelector('#drawer [data-prop="reports"]')).toBeTruthy());
  });

  it('says nothing more when the change lands with its conversation on screen', async () => {
    const { b, state } = withChange();
    b.on('POST', EXECUTE, () => {
      state.execution = { phase: 'Executed', actedBy: 'alice', actedAt: new Date().toISOString(), results: [ran, { index: 1, outcome: 'Succeeded' }] };
      state.version += 1;
      return { result: 'Executed', phase: 'Executed', results: state.execution.results, statusRecorded: true };
    });
    await openChange(b);

    fireEvent.click(button('apply:reports'));
    expect(await screen.findByText('Change applied')).toBeTruthy();
    expect(screen.queryByText(/^Applied: /)).toBeNull();
  });

  it('gives the button back with the server’s message when the write fails', async () => {
    const { b } = withChange();
    b.on('POST', EXECUTE, apiError(500, 'Internal', 'the webhook did not answer'));
    await openChange(b);

    fireEvent.click(button('apply:reports'));
    expect(await screen.findByText('the webhook did not answer')).toBeTruthy();
    expect(button('apply:reports').disabled).toBe(false);
    expect(button('apply:reports').getAttribute('aria-busy')).toBeNull();
  });

  it('previews again just before applying, and sends what that preview showed', async () => {
    const { b, state } = withChange();
    pauses(b, state);
    await openChange(b);
    const before = b.callsTo('POST', '/api/proposals/reports/preview').length;

    fireEvent.click(button('apply:reports'));
    await waitFor(() => expect(b.callsTo('POST', EXECUTE)).toHaveLength(1));
    const calls = b.calls.map((c) => c.path);
    expect(calls.lastIndexOf('/api/proposals/reports/preview', calls.indexOf(EXECUTE))).toBeGreaterThan(-1);
    expect(b.callsTo('POST', '/api/proposals/reports/preview').length).toBeGreaterThan(before);
    expect(b.callsTo('POST', EXECUTE)[0]!.body).toEqual({ uid: 'uid-reports', resourceVersion: '1', previewHash: 'hash-1', confirmHighRisk: false });
  });

  it('stops before the step it can’t check, then goes on when asked', async () => {
    const { b, state } = withChange();
    pauses(b, state);
    await openChange(b);
    expect(talk().textContent).toContain('Applying stops before step 2 so it can be tested, and waits for you.');

    fireEvent.click(button('apply:reports'));
    await waitFor(() => expect(button('apply:reports').textContent).toBe('Continue'));
    expect(button('dismiss:reports').textContent).toBe('Stop here');
    expect(talk().textContent).toContain(`Stopped here. Its dry run did not pass when you approved: ${notFound.message}`);
    expect(within(talk()).getByText('Change to review')).toBeTruthy();
    expect(b.callsTo('POST', EXECUTE)).toHaveLength(1);

    await waitFor(() => expect(button('apply:reports').disabled).toBe(false));
    fireEvent.click(button('apply:reports'));
    expect(await screen.findByText('Change applied')).toBeTruthy();
    expect(b.callsTo('POST', EXECUTE)).toHaveLength(2);
    expect(b.callsTo('POST', EXECUTE)[1]!.body).toMatchObject({ resourceVersion: '2', previewHash: 'hash-2' });
  });

  it('turns Apply and Dismiss off and names the permission for someone who may not record the outcome', async () => {
    const { b } = withChange();
    const asked: unknown[] = [];
    b.on('POST', SSAR, (c) => {
      const about = (c.body as { spec: { resourceAttributes: { resource: string; subresource?: string; verb: string; namespace?: string } } }).spec.resourceAttributes;
      asked.push(about);
      return { status: { allowed: !(about.resource === 'sreproposals' && about.subresource === 'status') } };
    });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    const why = await screen.findByText('You aren’t allowed to apply or dismiss changes (update sreproposals/status).');
    expect(asked).toContainEqual({ verb: 'update', group: 'kaddie.org', resource: 'sreproposals', subresource: 'status', namespace: 'kaddie-system' });
    for (const act of ['apply:reports', 'dismiss:reports']) {
      expect(button(act).disabled).toBe(true);
      expect(button(act).getAttribute('aria-describedby')).toBe(why.id);
    }
    fireEvent.click(button('apply:reports'));
    fireEvent.click(button('dismiss:reports'));
    expect(b.callsTo('POST', EXECUTE)).toHaveLength(0);
    expect(b.callsTo('POST', DISMISS)).toHaveLength(0);
  });

  it('“Stop here” calls dismiss and writes nothing more', async () => {
    const { b, state } = withChange();
    pauses(b, state);
    b.on('POST', DISMISS, () => {
      state.execution = { ...state.execution!, phase: 'PartiallyExecuted', results: [ran, { index: 1, outcome: 'Skipped', message: 'Skipped: an operator stopped the proposal here' }] };
      state.version += 1;
      return { result: 'Stopped' };
    });
    await openChange(b);
    fireEvent.click(button('apply:reports'));
    await waitFor(() => expect(button('dismiss:reports').textContent).toBe('Stop here'));
    await waitFor(() => expect(button('dismiss:reports').disabled).toBe(false));

    fireEvent.click(button('dismiss:reports'));
    expect(await screen.findByText('Change partly applied')).toBeTruthy();
    expect(talk().textContent).toContain('Not run, because the change was stopped here');
    expect(b.callsTo('POST', EXECUTE)).toHaveLength(1);
  });

  it('shows a dismiss on its way, and says what was dismissed', async () => {
    const { b, state } = withChange();
    const answer = held<Response>();
    b.on('POST', DISMISS, () => answer.promise);
    await openChange(b);

    fireEvent.click(button('dismiss:reports'));
    await waitFor(() => expect(button('dismiss:reports').getAttribute('aria-busy')).toBe('true'));
    expect(button('dismiss:reports').disabled).toBe(true);
    expect(button('apply:reports').disabled).toBe(true);

    state.execution = { phase: 'Dismissed', actedBy: 'alice', actedAt: new Date().toISOString(), results: [] };
    state.version += 1;
    await act(async () => answer.answer(json({ result: 'Dismissed' })));
    expect(await screen.findByText(/^Dismissed: /)).toBeTruthy();
    expect(button('apply:reports')).toBeNull();
  });

  it('keeps Dismiss when the dismiss fails, with the server’s message', async () => {
    const { b } = withChange();
    b.on('POST', DISMISS, apiError(409, 'Conflict', 'someone else is applying it'));
    await openChange(b);

    fireEvent.click(button('dismiss:reports'));
    expect(await screen.findByText('someone else is applying it')).toBeTruthy();
    expect(button('dismiss:reports').disabled).toBe(false);
  });
});

/* ---------- The states of a read ---------- */

const forever = () => new Promise<never>(() => undefined);

describe('reads that are slow, fail or are refused', () => {
  it('draws nothing for 200 ms, then a still placeholder, then says what it is still reading', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    const b = defaultBackend()
      .on('GET', '/api/sessions', forever)
      .on('GET', `/api/sessions/${SESSION_ID}`, forever);
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await act(() => vi.advanceTimersByTimeAsync(100));
    expect(document.querySelector('#sessview .hold')).toBeNull();

    await act(() => vi.advanceTimersByTimeAsync(200));
    expect(talk().querySelector('.hold')).toBeTruthy();

    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(screen.getByText('Still reading the conversation…')).toBeTruthy();
    expect(screen.getByText('Still reading sessions…')).toBeTruthy();
  });

  it('says there are no sessions yet, and that no title matches', async () => {
    renderApp({ path: '/sessions' });
    expect(await screen.findByText('No sessions here yet.')).toBeTruthy();
    fireEvent.change(document.getElementById('sq')!, { target: { value: 'zzz' } });
    expect(screen.getByText('No session has “zzz” in its title.')).toBeTruthy();
  });

  it('names the permission that is missing for the list', async () => {
    const b = defaultBackend().on('GET', '/api/sessions', apiError(403, 'Forbidden', 'no'));
    renderApp({ path: '/sessions', backend: b });
    expect(await screen.findByText('You don’t have permission to list sresessions.kaddie.org across the cluster.')).toBeTruthy();
    expect(rail()).toBeTruthy();
  });

  it('names the permission that is missing for one session', async () => {
    const b = defaultBackend().on('GET', `/api/sessions/${SESSION_ID}`, apiError(403, 'Forbidden', 'no'));
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    expect(await screen.findByText('You don’t have permission to get sresessions.kaddie.org across the cluster.')).toBeTruthy();
  });

  it('says what couldn’t be read and reads it again on Retry', async () => {
    let fail = true;
    const b = withSession();
    b.on('GET', `/api/sessions/${SESSION_ID}`, () =>
      fail ? apiError(500, 'Internal', 'storage is down') : { summary: summary({ lastSeq: 8 }), records: basicRecords(), nextSeq: 8, more: false },
    );
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    expect(await screen.findByText('Couldn’t read this session. storage is down')).toBeTruthy();

    fail = false;
    fireEvent.click(within(talk()).getByRole('button', { name: 'Retry' }));
    expect(await within(document.body).findByText('Looking at the pod.')).toBeTruthy();
  });

  it('keeps what it has when the list can’t be refreshed, and says when it was read', async () => {
    let fail = false;
    const b = withSession().on('GET', '/api/sessions', () => (fail ? apiError(500, 'Internal', 'no') : { sessions: [summary()] }));
    const { services } = renderApp({ path: '/sessions', backend: b });
    await waitFor(() => expect(button(`sess:${SESSION_ID}`)).toBeTruthy());

    fail = true;
    await act(() => services.data.sessionList('all', '').pages.refresh());
    expect(screen.getByText(/^Couldn’t refresh\. Showing what was read at \d\d:\d\d\./)).toBeTruthy();
    expect(button(`sess:${SESSION_ID}`)).toBeTruthy();
  });

  it('says a change couldn’t be read, in its own place', async () => {
    const { b } = withChange();
    b.on('GET', '/api/proposals/reports', apiError(403, 'Forbidden', 'no'));
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    expect(await screen.findByText('You don’t have permission to get sreproposals.kaddie.org in the namespace kaddie-system.')).toBeTruthy();
    expect(within(talk()).getByText('Looking at the pod.')).toBeTruthy();
  });
});

/* ---------- What a model or a cluster wrote ---------- */

describe('hostile text', () => {
  it('is drawn as text through the whole conversation, its tool calls and its details', async () => {
    // What a row shows as arguments is what the model asked for, so the corpus's words go there too.
    const records = hostileRecords().map((r) =>
      r.type === 'llm_turn' ? { ...r, data: { ...(r.data as object), toolCalls: [{ id: 'c1', name: 'get_resource', arguments: { note: `LLM-ARGS ${LITERALS[0]}` } }] } } : r,
    );
    const b = withSession(records, { title: 'hostile <img src=x onerror=alert(1)>' });
    renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
    await waitFor(() => expect(talk().textContent).toContain('LLM-ASSIST'));
    // The groups of tool calls, then their rows, then the case file in Details.
    for (let pass = 0; pass < 2; pass++) for (const t of talk().querySelectorAll<HTMLButtonElement>('[aria-expanded="false"]')) fireEvent.click(t);
    fireEvent.click(button('det'));

    const page = document.getElementById('sessview')!;
    // Characters that hide or reorder text are drawn as their code points, so compare without them.
    const seen = page.textContent!;
    for (const literal of LITERALS.filter((l) => !/[\u{200B}\u{202E}\u{E0041}]/u.test(l))) expect(seen).toContain(literal);
    for (const hidden of ['\u{200B}', '\u{202E}', '\u{E0041}']) expect(seen).not.toContain(hidden);
    for (const marker of ['LLM-ARGS', 'RESULT-START', 'LLM-FINDING', 'LLM-HYPOTHESIS', 'LLM-QUESTION', 'LLM-STEP']) expect(seen).toContain(marker);

    expect(page.querySelectorAll('img, iframe, script, .banner')).toHaveLength(0);
    for (const a of page.querySelectorAll('a')) expect(PLANTED_URLS.some((u) => a.getAttribute('href')?.startsWith(u))).toBe(false);
    for (const a of page.querySelectorAll('a')) expect(a.getAttribute('href')).toMatch(/^\//);
    expect((window as unknown as { __pwned?: unknown }).__pwned).toBeUndefined();
  });
});
