import { act, fireEvent, waitFor, within } from '@testing-library/react';
import { expect, it, vi } from 'vitest';

import type { LiveComparison, Preview, ProposalView } from '../api/exec';
import type { LiveProposal, PRStatus } from '../api/k8s';
import { basicRecords, defaultBackend, json, rec, renderApp, serveSession, SESSION_ID, sreConfig, SRECONFIG_PATH, sseStream, summary } from '../test/harness';

type Status = NonNullable<LiveProposal['status']>;

const NAME = 'api-memory';
const PREVIEW = `/api/proposals/${NAME}/preview`;
const DEPLOYMENT = '/api/k8s/apis/apps/v1/namespaces/prod/deployments/api';
const PR_URL = 'https://git.example.com/platform/config/pulls/41';
const DRAFT_AGAIN = 'The pull request wasn’t opened. Draft a new change.';
const NEXT_SYNC = 'The cluster changes at the next sync.';

const request = (over: Record<string, string> = {}) => ({
  verb: 'patch',
  apiVersion: 'apps/v1',
  resource: 'deployments',
  namespace: 'prod',
  name: 'api',
  patchType: 'application/merge-patch+json',
  body: '{"spec":{"replicas":3}}',
  ...over,
});
const live = (over: Partial<LiveComparison> = {}): LiveComparison => ({ state: 'AsExpected', noEffect: false, liveOnly: [], ...over });
const HELD = live({ noEffect: true });

const config = (mode: 'Enabled' | 'ExecutionPaused' = 'Enabled', name = 'platform-config') => {
  const c = sreConfig(mode);
  return { ...c, spec: { ...c.spec, repositories: [{ name, url: 'git@git.example.com:platform/config.git', targetBranch: 'release' }] } };
};

interface Served {
  status?: Status;
  requests?: object[];
  phase?: string;
  /** What the comparison with the cluster finds, by request. */
  compared?: () => LiveComparison[];
  run?: object;
  integrity?: 'IntegrityFailed';
  /** Seconds since the approval, or since the merge of a change that was approved a week before it. */
  age?: number;
  /** A newer change of the same session. */
  newer?: boolean;
  /** Nobody approved it yet. */
  inReview?: boolean;
  /** Starts on Settings, General in place of the conversation. */
  onSettings?: boolean;
}

async function show({ status = {}, requests = [request()], phase = 'Rendered', compared = () => [live()], run = config(), integrity, age = 30, newer = false, inReview = false, onSettings = false }: Served) {
  const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString();
  const merged = status.pr?.state === 'Merged';
  const actedAt = ago(merged ? age + 7 * 24 * 3600 : age);
  if (merged) status = { ...status, pr: { ...status.pr, mergedAt: ago(age) } };
  const render = { phase, headTreeSHA: 'tree-1', requests };
  const edits = [{ operation: 'Edit', path: 'apps/api/values.yaml', oldText: 'a\n', newText: 'b\n' }];
  const view: ProposalView = {
    proposal: {
      metadata: { name: NAME, uid: 'uid-g', resourceVersion: '1', creationTimestamp: actedAt },
      spec: { type: 'Git', sessionId: SESSION_ID, git: { repository: 'platform-config', edits } },
      status: { render, ...(inReview ? {} : { approval: { phase: 'ReadyForPR', actedBy: 'sam', actedAt } }), ...status },
    },
    static: [],
    renderFailed: false,
    highRisk: false,
  };
  const later: ProposalView = {
    ...view,
    proposal: { ...view.proposal, metadata: { name: 'later', uid: 'uid-l', creationTimestamp: new Date(Date.now() + 1000).toISOString() } },
  };
  const preview = (): Preview => ({
    name: NAME,
    uid: 'uid-g',
    resourceVersion: '1',
    canAct: [],
    static: [],
    requests: [],
    highRisk: false,
    reasons: [],
    previewHash: 'h',
    git: { render, requests: compared().map((c, index) => ({ index, diff: [], findings: [], live: c })), liveDiffers: 0, canDismiss: [] },
  });
  const b = defaultBackend();
  const s = summary({ proposals: [NAME], ...(integrity ? { integrity } : {}) });
  b.on('GET', '/api/sessions', { sessions: [s] }).on('GET', SRECONFIG_PATH, run);
  serveSession(b, { summary: s, records: [...basicRecords(), rec(9, 'proposal_created', { name: NAME, uid: 'uid-g' }, { run: 'run_01' })] });
  b.on('GET', `/api/sessions/${SESSION_ID}/follow`, (c) => sseStream(c.signal).response)
    .on('POST', `/api/sessions/${SESSION_ID}/messages`, {})
    .on('GET', '/api/proposals', { items: newer ? [view, later] : [view] })
    .on('GET', `/api/proposals/${NAME}`, view)
    .on('POST', PREVIEW, preview)
    .on('GET', '/api/k8s/api/v1', { resources: [] })
    .on('GET', '/api/k8s/apis', { groups: [{ name: 'apps', versions: [{ groupVersion: 'apps/v1', version: 'v1' }], preferredVersion: { groupVersion: 'apps/v1', version: 'v1' } }] })
    .on('GET', '/api/k8s/apis/apps/v1', { resources: [{ name: 'deployments', kind: 'Deployment', namespaced: true, verbs: ['get', 'list'] }] });
  renderApp({ path: onSettings ? '/settings/general' : `/sessions/${SESSION_ID}${inReview ? `?change=${NAME}` : ''}`, backend: b });
  const drawn = () =>
    waitFor(() => {
      const found = document.querySelector<HTMLElement>(`.talk > [data-pr="${NAME}"]`);
      if (!found) throw new Error('the pull request is not drawn');
      return found;
    });
  return { b, view, drawn };
}

const pr = (over: PRStatus = {}): Status => ({ pr: { state: 'Open', number: 41, url: PR_URL, branch: 'kaddie/uid-g', ...over } });
const rows = (block: HTMLElement) => [...block.querySelectorAll('tr')].map((r) => [...r.children].map((c) => c.textContent).join(': '));
const warnings = (block: HTMLElement) => [...block.querySelectorAll('.kube')].map((w) => w.textContent);

it('is a second block, under the whole card of the change', async () => {
  const { drawn } = await show({ status: pr() });
  const block = await drawn();
  const card = document.querySelector<HTMLElement>(`.card[data-prop="${NAME}"]`)!;
  expect(card.compareDocumentPosition(block) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(within(card).getByText('Change approved')).toBeTruthy();
  expect(within(card).getByRole('heading', { name: 'In git' })).toBeTruthy();
  expect(within(card).getByRole('heading', { name: 'In the cluster' })).toBeTruthy();
  await waitFor(() => expect(rows(block)).toEqual([`Pull request: #41 ${PR_URL}`, 'Repository: platform-config', 'Target branch: release', 'Branch: kaddie/uid-g']));
  expect(within(block).getByText('Kaddie picks this up again when the pull request is merged or closed.')).toBeTruthy();
});

it.each<[string, Status, string, string | null]>([
  ['the branch moved', { pushFailure: { reason: 'BaseTooOld' } }, 'Pull request not opened', 'The branch moved on.'],
  ['the edits', { pushFailure: { reason: 'EditsDontApply' } }, 'Pull request not opened', 'The edits no longer fit the files.'],
  ['another tree', { pushFailure: { reason: 'TreeMismatch' } }, 'Pull request not opened', 'What would be pushed is not what was reviewed.'],
  ['too large', { pushFailure: { reason: 'TooLarge' } }, 'Pull request not opened', 'It is too large for one pull request.'],
  ['a refused push', { pushFailure: { reason: 'PushRejected' } }, 'Pull request not opened', 'The git host refused the push. Check its branch rules and hooks.'],
  ['a branch of someone else', { pushFailure: { reason: 'ForeignBranch' } }, 'Pull request not opened', 'Someone else pushed to the branch for this change.'],
  ['another kind of host', { pushFailure: { reason: 'HostNotSupported' } }, 'Pull request not opened', 'Kaddie can’t open pull requests on this git host. Check its kind in gitAdapter.hostKinds.'],
  ['an unknown failure', { pushFailure: { reason: 'constructor' } }, 'Pull request not opened', 'The pull request couldn’t be opened: constructor.'],
  ['a reviewer closed it', pr({ state: 'Closed', closedReason: 'ClosedByReviewer' }), 'Pull request closed', 'Closed on the git host without merging.'],
  ['it expired', pr({ state: 'Closed', closedReason: 'Expired' }), 'Pull request closed', 'Nobody merged it in time.'],
  ['a halt', pr({ state: 'Closed', closedReason: 'Halted' }), 'Pull request closed', 'Closed because Kaddie was halted. It isn’t reopened.'],
  ['another commit', pr({ state: 'Closed', closedReason: 'ForeignCommit' }), 'Pull request closed', 'Closed because its branch got a commit Kaddie did not write.'],
  ['an unknown close', pr({ state: 'Closed', closedReason: 'Later' }), 'Pull request closed', 'The pull request was closed: Later.'],
  ['a close without a reason', pr({ state: 'Closed' }), 'Pull request closed', 'The pull request was closed.'],
  ['a merge', pr({ state: 'Merged', mergedBy: 'sam', approvedBy: ['ana', 'li'] }), 'Merged, rolling out', 'Merged by sam, approved by ana and li.'],
  ['a merge by someone unknown', pr({ state: 'Merged' }), 'Merged, rolling out', 'Merged.'],
  ['still open', pr(), 'Pull request open', null],
])('says how it went: %s', async (_, status, strip, line) => {
  const { drawn } = await show({ status });
  const block = await drawn();
  expect(block.querySelector('.strip b')?.textContent).toBe(strip);
  expect(block.querySelector('.cleft .by')?.textContent ?? null).toBe(line);
  // The status holds no time for a pull request that was opened or closed.
  expect(!!block.querySelector('.strip time')).toBe('pushFailure' in status || status.pr?.state === 'Merged');
});

it('shows when the git host merged it', async () => {
  const { view, drawn } = await show({ status: pr({ state: 'Merged' }), age: 6 * 60 });
  const time = (await drawn()).querySelector('.strip time');
  expect(time?.getAttribute('datetime')).toBe(view.proposal.status?.pr?.mergedAt);
  expect(time?.textContent).toBe('6 min ago');
});

it('names the file of each check that failed', async () => {
  const { drawn } = await show({ status: { pushFailure: { reason: 'EditsDontApply', details: [{ edit: 0, check: 'OldTextNotFound' }, { check: 'MalformedTree' }] } } });
  expect((await drawn()).querySelector('pre')?.textContent).toBe('apps/api/values.yaml: OldTextNotFound\nMalformedTree');
});

it.each<[string, PRStatus, object, string | null, string[]]>([
  ['on the registered host', {}, config(), PR_URL, []],
  ['on another host', { url: 'https://evil.test/41' }, config(), null, ['Not a link: this address isn’t a page of the registered repository platform-config.']],
  ['in another repository', { url: 'https://git.example.com/evil/other/pulls/41' }, config(), null, ['Not a link: this address isn’t a page of the registered repository platform-config.']],
  ['no longer registered', {}, config('Enabled', 'other'), null, ['Not a link: platform-config is no longer registered, so this address can’t be checked.']],
  ['settings not read', {}, () => json({}, 500), null, ['Not a link: the registered repositories couldn’t be read, so this address can’t be checked.']],
])('links to the pull request only when its address was checked: %s', async (_, over, run, href, why) => {
  const { drawn } = await show({ status: pr(over), run });
  const block = await drawn();
  await waitFor(() => expect(warnings(block)).toEqual(why));
  await waitFor(() => expect(within(block).queryByRole('link')?.getAttribute('href') ?? null).toBe(href));
  expect(rows(block)[0]).toBe(`Pull request: #41 ${over.url ?? PR_URL}`);
});

it('says that a pause fails an open pull request', async () => {
  const { drawn } = await show({ status: pr(), run: config('ExecutionPaused') });
  const block = await drawn();
  await waitFor(() => expect(warnings(block)).toEqual(['Changes are paused. Kaddie marks this pull request as failing until someone resumes.']));
});

it.each([
  [30, []],
  [150, ['kaddie-git-adapter hasn’t opened it yet. Check Settings, System.']],
])('says where to look when it is not opened for two minutes: %d s', async (age, lines) => {
  const { drawn } = await show({ age });
  const block = await drawn();
  expect(within(block).getByRole('status').textContent).toBe('Opening a pull request in platform-config');
  expect(warnings(block)).toEqual(lines);
});

const configMap = request({ apiVersion: 'v1', resource: 'configmaps', name: 'api' });
const create = request({ verb: 'create', apiVersion: 'v1', resource: 'configmaps', name: 'new' });
const remove = request({ verb: 'delete', apiVersion: 'v1', resource: 'configmaps', name: 'old' });

it.each<[string, Served, boolean]>([
  ['nothing holds yet', { compared: () => [live()] }, true],
  ['one of two holds', { requests: [configMap, configMap], compared: () => [HELD, live()] }, true],
  ['one was not compared', { requests: [configMap, configMap], compared: () => [HELD, live({ state: 'NotCompared', reason: 'Forbidden' })] }, false],
  ['one can’t be compared and one doesn’t hold', { requests: [configMap, configMap], compared: () => [live(), live({ state: 'NotCompared', reason: 'Secret' })] }, true],
  ['all hold', { requests: [configMap, configMap], compared: () => [HELD, HELD] }, false],
  ['created and deleted', { requests: [create, remove], compared: () => [live({ state: 'AlreadyExists' }), live({ state: 'Missing' })] }, false],
  ['not created or deleted', { requests: [create, remove], compared: () => [live(), live()] }, true],
  ['not all of it was rendered', { requests: [configMap], phase: 'Unrenderable', compared: () => [HELD] }, false],
])('waits for the sync until the cluster holds every request that can be compared: %s', async (_, served, waits) => {
  const { b, drawn } = await show({ status: pr({ state: 'Merged' }), ...served });
  const block = await drawn();
  await waitFor(() => expect(b.callsTo('POST', PREVIEW)).toHaveLength(1));
  await act(async () => {});
  await waitFor(() => expect(!!within(block).queryByText(NEXT_SYNC)).toBe(waits));
  expect(within(block).getByRole('button', { name: 'Ask Kaddie to undo' })).toBeTruthy();
});

/** What the strip of the pull request says, and whether it spins and is green. */
const strip = (block: HTMLElement) => [block.querySelector('.strip b')?.textContent, !!block.querySelector('.strip .spin'), block.classList.contains('ok')];
const ROLLING = ['Merged, rolling out', true, false];
const LIVE = ['Merged and live', false, true];
const MERGED = ['Pull request merged', false, false];

it('spins from the merge until the cluster holds the change and its pods are updated', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    let held = false;
    let updated = 1;
    const { b, drawn } = await show({ status: pr({ state: 'Merged' }), compared: () => [held ? HELD : live()] });
    b.on('GET', DEPLOYMENT, () => ({ kind: 'Deployment', metadata: { name: 'api', generation: 2 }, spec: { replicas: 3 }, status: { observedGeneration: 2, updatedReplicas: updated, availableReplicas: 3 } }));
    const block = await drawn();
    await within(block).findByText(NEXT_SYNC);
    expect(strip(block)).toEqual(ROLLING);

    held = true;
    await act(() => vi.advanceTimersByTimeAsync(31_000));
    expect(strip(block)).toEqual(ROLLING);
    expect(block.querySelector('.roll')?.textContent).toBe('Rolling out: 1 of 3 pods updated');
    expect(within(block).queryByText(NEXT_SYNC)).toBeNull();

    updated = 3;
    await act(() => vi.advanceTimersByTimeAsync(3000));
    expect(strip(block)).toEqual(LIVE);
    expect(block.querySelector('.roll')).toBeNull();
    expect(within(block).queryByText(NEXT_SYNC)).toBeNull();
    const asked = b.callsTo('POST', PREVIEW).length;
    await act(() => vi.advanceTimersByTimeAsync(90_000));
    expect(b.callsTo('POST', PREVIEW)).toHaveLength(asked);
  } finally {
    vi.useRealTimers();
  }
});

it.each([
  ['once the cluster holds it', 'AlreadyExists', true],
  ['not before', 'Missing', false],
] as const)('offers the Cluster page for an object a merged change created, %s', async (_, state, offered) => {
  const rule = request({ verb: 'create', apiVersion: 'monitoring.coreos.com/v1', resource: 'prometheusrules', name: 'latency', patchType: '', body: '{"kind":"PrometheusRule"}' });
  const { drawn } = await show({ status: pr({ state: 'Merged' }), requests: [rule], compared: () => [live({ state })] });
  const block = await drawn();
  await waitFor(() => expect(!!within(block).queryByText(NEXT_SYNC)).toBe(!offered));
  await waitFor(() => expect(!!within(block).queryByRole('button', { name: 'Show on the Cluster page' })).toBe(offered));
});

const uncompared = (reason: string) => live({ state: 'NotCompared', reason });
const DAY = 24 * 3600;
const LATE = 'The cluster doesn’t hold all of this change. It was merged more than a day ago, so a later change may have replaced it.';

/* `again`: whether it is compared again after a poll. */
it.each<[string, Served, string[], boolean, (string | boolean)[]]>([
  ['a request that never can be compared', { requests: [configMap, configMap, configMap], compared: () => [HELD, uncompared('Secret'), uncompared('Unnamed')] }, ['2 of 3 requests can’t be compared with the cluster from here.'], false, LIVE],
  ['only requests that never can be compared', { requests: [configMap], compared: () => [uncompared('Secret')] }, ['1 of 1 request can’t be compared with the cluster from here.'], false, MERGED],
  ['a read that failed', { requests: [configMap], compared: () => [uncompared('ReadFailed')] }, ['1 of 1 request can’t be compared with the cluster from here.'], true, ROLLING],
  ['a part that was not rendered', { requests: [configMap], phase: 'Unrenderable', compared: () => [HELD] }, ['Part of this change wasn’t rendered, so that part can’t be compared with the cluster.'], false, LIVE],
  ['a value that something overrode', { requests: [configMap] }, [NEXT_SYNC], true, ROLLING],
  ['the same a day later', { requests: [configMap], age: DAY + 60 }, [LATE], false, MERGED],
  ['a change that is live a day later', { requests: [configMap], compared: () => [HELD], age: DAY + 60 }, [], false, LIVE],
  ['a merge dated far ahead', { requests: [configMap], age: -365 * DAY }, [LATE], false, MERGED],
])('follows a merged change no longer than it can learn something: %s', async (_, served, lines, again, look) => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    const { b, drawn } = await show({ status: pr({ state: 'Merged' }), ...served });
    const block = await drawn();
    await waitFor(() => expect([...block.querySelectorAll('.cright .by')].map((p) => p.textContent)).toEqual(lines));
    await waitFor(() => expect(strip(block)).toEqual(look));
    // The card of the change itself reads no preview once it is merged.
    expect(b.callsTo('POST', PREVIEW)).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(95_000));
    expect(b.callsTo('POST', PREVIEW).length > 1).toBe(again);
  } finally {
    vi.useRealTimers();
  }
});

it('compares a merged change once for its card in the conversation and the one on a Settings page', async () => {
  const pause = request({ apiVersion: 'kaddie.org/v1alpha1', resource: 'sreconfigs', namespace: '', name: 'default', body: '{"spec":{"mode":"ExecutionPaused"}}' });
  const { b, drawn } = await show({ status: pr({ state: 'Merged' }), requests: [pause], onSettings: true });
  await waitFor(() => expect(document.querySelector('.pane .prop .tag')?.textContent).toBe('Merged, rolling out'));
  fireEvent.click(document.querySelector(`.pane [data-do="prop:${NAME}"]`)!);
  await within(await drawn()).findByText(NEXT_SYNC);
  expect(b.callsTo('POST', PREVIEW)).toHaveLength(1);
});

it('stops following a merged change a day after the merge, while it is on screen', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    const { b, drawn } = await show({ status: pr({ state: 'Merged' }), requests: [configMap], age: DAY - 60 });
    const block = await drawn();
    await within(block).findByText(NEXT_SYNC);
    await act(() => vi.advanceTimersByTimeAsync(130_000));
    expect(within(block).getByText(LATE)).toBeTruthy();
    expect(strip(block)).toEqual(MERGED);
    const asked = b.callsTo('POST', PREVIEW).length;
    await act(() => vi.advanceTimersByTimeAsync(300_000));
    expect(b.callsTo('POST', PREVIEW)).toHaveLength(asked);
  } finally {
    vi.useRealTimers();
  }
});

const failed: Status = { pushFailure: { reason: 'BaseTooOld' } };
const AGAIN = 'Ask Kaddie for a new change';
const box = () => document.getElementById('smsg') as HTMLTextAreaElement;

it('asks for a new change in the same conversation', async () => {
  const { b, drawn } = await show({ status: failed });
  fireEvent.click(within(await drawn()).getByRole('button', { name: AGAIN }));
  await waitFor(() => expect(b.callsTo('POST', `/api/sessions/${SESSION_ID}/messages`).map((c) => (c.body as { text: string }).text)).toEqual([DRAFT_AGAIN]));
});

it('leaves the request in the box of a new session when this one takes no message', async () => {
  const { b, drawn } = await show({ status: failed, integrity: 'IntegrityFailed' });
  fireEvent.click(within(await drawn()).getByRole('button', { name: AGAIN }));
  await waitFor(() => expect(box().value).toBe(DRAFT_AGAIN));
  expect(document.querySelector('#shead h1')?.textContent).toBe('New session');
  expect(b.callsTo('POST', /^\/api\/sessions/)).toHaveLength(0);
});

it('does not ask again once the session drafted a newer change', async () => {
  const { b, drawn } = await show({ status: failed, newer: true });
  const block = await drawn();
  await waitFor(() => expect(b.callsTo('GET', '/api/proposals').length).toBeGreaterThan(0));
  await waitFor(() => expect(within(block).queryByRole('button')).toBeNull());
});

it('comes into view when the change is approved, also after a link brought the person to the change', async () => {
  const { b, view } = await show({ inReview: true });
  const talk = document.querySelector<HTMLElement>('.talk')!;
  await within(talk).findByText('Change to review');
  let top = 0;
  const card = talk.querySelector<HTMLElement>('[data-prop]')!;
  card.scrollIntoView = () => {
    top = 0;
    fireEvent.scroll(talk);
  };
  Object.defineProperties(talk, {
    clientHeight: { get: () => 100 },
    scrollHeight: { get: () => talk.children.length * 200 },
    scrollTop: { get: () => top, set: (v: number) => (top = v) },
  });
  fireEvent.scroll(talk);
  const approval = { phase: 'ReadyForPR', actedBy: 'alice', actedAt: new Date().toISOString() };
  b.on('POST', `/api/proposals/${NAME}/approve`, () => {
    view.proposal.status = { ...view.proposal.status, approval };
    view.proposal.metadata.resourceVersion = '2';
    return { result: 'ReadyForPR', approval };
  });
  const open = await within(talk).findByRole<HTMLButtonElement>('button', { name: 'Open a pull request' });
  await waitFor(() => expect(open.disabled).toBe(false));
  fireEvent.click(open);
  await waitFor(() => expect(talk.lastElementChild?.getAttribute('data-pr')).toBe(NAME));
  await act(async () => {});
  expect(top).toBe(talk.scrollHeight);
});
