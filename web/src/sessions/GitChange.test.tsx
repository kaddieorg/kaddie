import { fireEvent, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { ApproveRequest, LiveComparison, Preview, ProposalView, Refusal, RenderedPreview } from '../api/exec';
import { AGENT_READ_ROLE_PATH, type LiveProposal } from '../api/k8s';
import { basicRecords, defaultBackend, json, rec, renderApp, serveSession, SESSION_ID, sreConfig, SRECONFIG_PATH, SSAR_PATH, sseStream, summary } from '../test/harness';

type Status = NonNullable<LiveProposal['status']>;

const NAME = 'api-memory';
const PREVIEW = `/api/proposals/${NAME}/preview`;
const EDIT = { operation: 'Edit', path: 'apps/api/values.yaml', oldText: 'memory: 64Mi\n', newText: 'memory: 128Mi\n' };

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
const rendered = (...requests: unknown[]): Status => ({ render: { phase: 'Rendered', requests } });

const compared = (live: Partial<LiveComparison> = {}, over: Partial<RenderedPreview> = {}): RenderedPreview => ({
  index: 0,
  diff: [{ path: 'spec.replicas', before: 2, after: 3, admission: false }],
  findings: [],
  live: { state: 'AsExpected', noEffect: false, liveOnly: [], ...live },
  ...over,
});

interface Served {
  status?: Status;
  requests?: RenderedPreview[];
  reasons?: Preview['reasons'];
  edits?: unknown[];
  justification?: string;
  /** The first preview is answered with an error. */
  failsOnce?: boolean;
  /** What a read of SREConfig/default answers. */
  config?: object;
  /** How many of `requests` differ from the live object. */
  liveDiffers?: number;
  /** The proposal version that the preview is of. */
  previewed?: string;
  /** Why it may be neither approved nor dismissed. */
  refusals?: Refusal[];
  /** Why it may not be approved, though it may be dismissed. */
  unapprovable?: Refusal[];
  mayAct?: boolean;
  /** The rules of the read role in the cluster. */
  role?: object[];
}

/** Opens the session that drafted the change, and returns the change's card. */
async function review({ status, requests = [], reasons = [], edits = [EDIT], justification = 'It runs out of memory.', failsOnce = false, config = sreConfig('Enabled'), liveDiffers = 0, previewed = '1', refusals = [], unapprovable = [], mayAct = true, role = [] }: Served) {
  const view: ProposalView = {
    proposal: {
      metadata: { name: NAME, uid: 'uid-g', resourceVersion: '1', creationTimestamp: new Date().toISOString() },
      spec: { type: 'Git', sessionId: SESSION_ID, justification, git: { repository: 'platform-config', edits } },
      ...(status ? { status } : {}),
    },
    static: [],
    renderFailed: false,
    highRisk: false,
  };
  const preview: Preview = {
    name: NAME,
    uid: 'uid-g',
    resourceVersion: previewed,
    canAct: [...refusals, ...unapprovable],
    static: [],
    requests: [],
    highRisk: reasons.length > 0,
    reasons,
    previewHash: 'h',
    git: { ...(status?.render ? { render: status.render } : {}), requests, liveDiffers, canDismiss: refusals },
  };
  const b = defaultBackend();
  const s = summary({ proposals: [NAME] });
  b.on('GET', '/api/sessions', { sessions: [s] }).on('GET', SRECONFIG_PATH, config).on('POST', SSAR_PATH, { status: { allowed: mayAct } });
  serveSession(b, { summary: s, records: [...basicRecords(), rec(9, 'proposal_created', { name: NAME, uid: 'uid-g', spec: {}, evidence: [] }, { run: 'run_01' })] });
  b.on('GET', `/api/sessions/${SESSION_ID}/follow`, (c) => sseStream(c.signal).response)
    .on('GET', '/api/proposals', () => ({ items: [view] }))
    .on('GET', `/api/proposals/${NAME}`, view)
    .on('POST', PREVIEW, () => (failsOnce && b.callsTo('POST', PREVIEW).length === 1 ? json({ error: { code: 'PreviewUnavailable', message: 'api down' } }, 502) : preview))
    .on('GET', AGENT_READ_ROLE_PATH, { metadata: { name: 'kaddie-agent-read' }, rules: role })
    .on('GET', '/api/k8s/api/v1', { resources: [] })
    .on('GET', '/api/k8s/apis', { groups: [] });
  renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });
  const card = await waitFor(() => {
    const found = document.querySelector<HTMLElement>(`.card[data-prop="${NAME}"]`);
    if (!found) throw new Error('the change is not drawn');
    return found;
  });
  return { b, card, view, preview };
}

const cells = (card: HTMLElement) => [...card.querySelectorAll('tbody td')].map((c) => c.textContent);

it('shows the file edits beside the values the cluster holds now, with the risk', async () => {
  const { card } = await review({
    status: rendered(request()),
    requests: [compared()],
    reasons: [{ reason: 'WorkloadField', request: 0, explanation: 'It replaces every pod.' }],
  });
  await waitFor(() => expect(cells(card)).toEqual(['2', '3']));
  expect(within(card).getByRole('heading', { name: 'In git' })).toBeTruthy();
  expect(within(card).getByRole('heading', { name: 'In the cluster' })).toBeTruthy();
  expect([...card.querySelectorAll('pre > span')].map((l) => l.textContent)).toEqual(['- memory: 64Mi', '+ memory: 128Mi']);
  expect(card.textContent).toContain('High risk. It replaces every pod.');
});

it('waits for the render with nothing to approve', async () => {
  const { card } = await review({});
  expect(within(card).getByRole('status').textContent).toBe('Working out what this changes in the cluster');
  expect(within(card).getByRole('heading', { name: 'Edit apps/api/values.yaml' })).toBeTruthy();
  expect(within(card).getAllByRole('button').map((b) => b.textContent)).toEqual(['Dismiss']);
});

it.each<[string, string | undefined, string]>([
  ['NoGitCredential', 'The Secret git-tokens has no key git.example.com.', 'The Secret git-tokens has no key git.example.com. Add a token for the git host to the git credentials Secret.'],
  ['GitCredentialRefused', undefined, 'Check the token’s scopes and its user’s access.'],
  ['RepositoryNotFound', undefined, 'Correct the address in SREConfig, or give the token’s user access to the repository.'],
  ['BranchNotFound', undefined, 'Create the branch, or correct the target branch in SREConfig.'],
  ['RepositoryURLNotSupported', undefined, 'Set an https address in SREConfig.'],
  ['HostNotSupported', undefined, 'Kaddie works with Gitea and Forgejo. Move the repository to such a host.'],
  ['UnregisteredRepository', undefined, 'Register the repository again, or dismiss this change.'],
  ['Later', 'Something is missing.', 'Something is missing.'],
])('says what a render waits for, with nothing to approve: %s', async (reason, message, line) => {
  const { card } = await review({ status: { render: { phase: 'Waiting', reason, ...(message ? { message } : {}) } } });
  expect(card.querySelector('.kube')?.textContent).toBe(`${reason} Kaddie can’t render this change yet. ${line}`);
  expect(within(card).queryByRole('status')).toBeNull();
  expect(card.textContent).not.toContain('Nothing changes in the cluster.');
  expect(within(card).getAllByRole('button').map((b) => b.textContent)).toEqual(['Dismiss']);
});

it('is no access request when part of it was not rendered', async () => {
  const pods = { apiGroups: [''], resources: ['pods'], verbs: ['get', 'list', 'watch'] };
  const role = request({
    apiVersion: 'rbac.authorization.k8s.io/v1',
    resource: 'clusterroles',
    namespace: '',
    name: 'kaddie-agent-read',
    body: JSON.stringify({ rules: [pods, { ...pods, resources: ['nodes'] }] }),
  });
  const { b, card } = await review({ status: { render: { phase: 'Unrenderable', deployPaths, requests: [role] } }, role: [pods] });
  await waitFor(() => expect(b.callsTo('GET', AGENT_READ_ROLE_PATH).length).toBeGreaterThan(0));
  expect(card.querySelector('.strip b')?.textContent).toBe('Change to review');
  expect(card.querySelector('h3')?.textContent).toBe('Change clusterroles kaddie-agent-read');
  expect(card.textContent).toContain('Kaddie couldn’t render this change.');
});

const deployPaths = [
  { name: 'eu', rendered: false, reason: 'values.yaml: bad indent.' },
  { name: 'us', rendered: true },
  { name: 'asia', rendered: false, reason: 'no such chart' },
];

it.each<[string, Status['render'], string]>([
  ['Unrenderable', { phase: 'Unrenderable', deployPaths }, 'Kaddie couldn’t render this change. eu: values.yaml: bad indent. asia: no such chart'],
  ['Failed for a known reason', { phase: 'Failed', reason: 'TooLarge' }, 'TooLarge The rendered result is too large to show.'],
  [
    'a file that nothing read',
    { phase: 'Unrenderable', reason: 'UnconsumedPath' },
    'UnconsumedPath Kaddie can’t show what every edited file does.',
  ],
  [
    'a file that nothing read, with the error of a deploy path',
    { phase: 'Unrenderable', reason: 'UnconsumedPath', deployPaths: [{ name: 'eu', rendered: false, reason: 'web.yaml: bad indent.' }, { name: 'us' }] },
    'UnconsumedPath Kaddie can’t show what every edited file does. eu: web.yaml: bad indent',
  ],
  ['Failed for another reason', { phase: 'Failed', reason: 'BaseTooOld' }, 'BaseTooOld Rendering this change failed.'],
])('says why there is no full render: %s', async (_, render, line) => {
  const { card } = await review({ status: { render } });
  expect(card.querySelector('.kube')?.textContent).toBe(line);
});

const arg = (name: string) => ({ list: 'args', name, path: 'spec.template.spec.containers[0].args[0]', in: [{ list: 'containers', name: 'api' }] });

it.each<[string, Partial<LiveComparison>, string | undefined]>([
  ['as expected', {}, undefined],
  ['already there', { state: 'AlreadyExists' }, 'This object is already in the cluster, but git expects to create it.'],
  ['missing', { state: 'Missing' }, 'This object isn’t in the cluster, though git expects it to be.'],
  ['no effect', { noEffect: true }, 'This change has no effect: the cluster already holds every value.'],
  ['not readable', { state: 'NotCompared', reason: 'Forbidden' }, 'Not compared: you can’t read this object.'],
  ['one entry only the cluster has', { liveOnly: [arg('--a')] }, 'The cluster has args --a on container api, and git doesn’t. Syncing this change may remove it.'],
  [
    'several entries only the cluster has',
    { liveOnly: [arg('--a'), arg('--b'), { list: 'rules', name: 'tmp', path: 'spec.rules[0]', in: [] }] },
    'The cluster has args --a on container api, args --b on container api and rules tmp, and git doesn’t. Syncing this change may remove them.',
  ],
])('compares a request with the live object: %s', async (_, live, line) => {
  const { card } = await review({ status: rendered(request()), requests: [compared(live)] });
  await waitFor(() => expect(cells(card)).toEqual(['2', '3']));
  expect(card.querySelector('.kube')?.textContent).toBe(line);
});

it('opens the request that has a finding in a long list', async () => {
  const names = ['a', 'b', 'c', 'd'];
  const { card } = await review({
    status: rendered(...names.map((name) => request({ name }))),
    requests: names.map((name, index) => compared({ noEffect: name === 'c' }, { index })),
  });
  await within(card).findByText(/This change has no effect/);
  expect([...card.querySelectorAll('ol > li')].map((li) => !!li.querySelector('table'))).toEqual([false, false, true, false]);
});

it('shows twenty requests of a longer list, and opens and closes them all', async () => {
  const { card } = await review({ status: rendered(...Array.from({ length: 60 }, (_, i) => request({ name: `api-${i}` }))) });
  const press = (name: string) => fireEvent.click(within(card).getByRole('button', { name }));
  const rows = () => card.querySelectorAll('ol > li').length;
  const tables = () => card.querySelectorAll('ol table').length;
  expect(within(card).getByText('60 steps · 60 fields')).toBeTruthy();
  expect([rows(), tables()]).toEqual([20, 0]);
  press('Show all fields');
  expect([rows(), tables()]).toEqual([20, 20]);
  press('Show all 60 steps');
  expect([rows(), tables()]).toEqual([60, 60]);
  press('Hide all fields');
  expect([rows(), tables()]).toEqual([60, 0]);
  press('Show the first 20 steps');
  expect([rows(), tables()]).toEqual([20, 0]);
});

const registered = (name: string) => {
  const config = sreConfig('Enabled');
  return { ...config, spec: { ...config.spec, repositories: [{ name, targetBranch: 'release' }] } };
};

it.each<[string, object, string]>([
  ['registered', registered('platform-config'), 'Pull request to platform-config, into release'],
  ['no longer registered', registered('other'), 'Pull request to platform-config'],
  ['not known', () => json({}, 500), 'Pull request to platform-config'],
])('names the branch of a registered repository only: %s', async (_, config, line) => {
  const { b, card } = await review({ status: rendered(request()), config });
  /* The preview is asked for once the read of SREConfig has answered. */
  await waitFor(() => expect(b.callsTo('POST', PREVIEW)).toHaveLength(1));
  expect(card.querySelector('.parthead .by')?.textContent).toBe(line);
});

it('does not say "Not set" for a value nobody read', async () => {
  const { card } = await review({
    status: rendered(request()),
    requests: [compared({ state: 'NotCompared', reason: 'Forbidden' }, { diff: [{ path: 'spec.replicas', after: 3, admission: false }] })],
  });
  await waitFor(() => expect(cells(card)).toEqual(['Couldn’t read', '3']));
});

it('withholds the values of a Secret and says so', async () => {
  const { card } = await review({
    status: rendered(request({ apiVersion: 'v1', resource: 'secrets', name: 'db', body: '{"data":{"password":"aHVudGVyMg=="}}' })),
    requests: [compared({ state: 'NotCompared', reason: 'Secret' }, { diff: [{ path: 'data.password', admission: false }], valuesWithheld: 'No value is shown.' })],
  });
  await within(card).findByText('No value is shown.');
  expect(cells(card)).toEqual(['Not shown', 'Not shown']);
  expect(document.body.textContent).not.toContain('aHVudGVyMg');
});

it('draws what the agent wrote as text', async () => {
  const markup = '<img src=x onerror=alert(1)>';
  const { card } = await review({
    justification: `${markup} **bold**`,
    edits: [{ operation: 'Create', path: `${markup}.yaml`, content: `${markup}\n` }],
  });
  expect(card.querySelector('img, strong')).toBeNull();
  expect(card.querySelector('.words')?.textContent).toBe(`${markup} **bold**`);
  expect(card.querySelector('pre')?.textContent).toBe(`+ ${markup}`);
});

it('says when the comparison failed, keeps the proposed values, and asks again', async () => {
  const { b, card } = await review({ status: rendered(request()), requests: [compared()], failsOnce: true });
  expect((await within(card).findByRole('alert')).textContent).toContain('Couldn’t read what the cluster holds now. api down');
  expect(cells(card)).toEqual(['Couldn’t read', '3']);
  fireEvent.click(within(card).getByRole('button', { name: 'Retry' }));
  await waitFor(() => expect(cells(card)).toEqual(['2', '3']));
  expect(b.callsTo('POST', PREVIEW)).toHaveLength(2);
});

it('shows who approved it with their name’s direction marks written out', async () => {
  const approval = { phase: 'ReadyForPR', actedBy: 'sam\u202Ecba', actedAt: new Date().toISOString() };
  const { card } = await review({ status: { ...rendered(request()), approval }, requests: [compared()] });
  expect(within(card).getByText(/^Approved by sam/).textContent).toBe('Approved by sam\\u{202E}cba for a pull request.');
});

describe('after a decision', () => {
  const approval = { phase: 'ReadyForPR', actedBy: 'sam@example.com', actedAt: new Date().toISOString() };

  it.each<[string, Status, string, string]>([
    ['approved', { ...rendered(request()), approval }, 'Change approved', 'Approved by sam@example.com for a pull request.'],
    ['merged', { ...rendered(request()), approval, pr: { state: 'Merged' } }, 'Change approved', 'Approved by sam@example.com for a pull request.'],
    ['dismissed', { ...rendered(request()), approval: { ...approval, phase: 'Dismissed' } }, 'Change dismissed', 'Dismissed by sam@example.com. Nothing was changed.'],
  ])('keeps the edits and the values: %s', async (_, status, label, by) => {
    const { card } = await review({ status, requests: [compared()] });
    await waitFor(() => expect(cells(card)).toContain('3'));
    expect(within(card).getByText(label)).toBeTruthy();
    expect(within(card).getByText(by)).toBeTruthy();
    expect(card.querySelector('pre')).toBeTruthy();
  });
});

describe('deciding on a change', () => {
  const APPROVE = `/api/proposals/${NAME}/approve`;
  const DISMISS = `/api/proposals/${NAME}/dismiss`;
  const OPEN = 'Open a pull request';
  const ready = (over: Status['render'] = {}): Status => ({ render: { phase: 'Rendered', headTreeSHA: 'tree-1', requests: [request()], ...over } });
  const approval = (phase: string) => ({ phase, actedBy: 'alice', actedAt: new Date().toISOString() });
  const riskOf = (explanation: string) => ({ reason: 'WorkloadField', request: 0, explanation });

  const button = (card: HTMLElement, name: string) => within(card).queryByRole<HTMLButtonElement>('button', { name });
  const press = async (card: HTMLElement, name: string) => {
    await waitFor(() => expect(button(card, name)?.disabled).toBe(false));
    fireEvent.click(button(card, name)!);
  };
  const listed = (card: HTMLElement) => [...card.querySelectorAll('.sure li')].map((li) => li.textContent);
  const asked = (card: HTMLElement, reasons: string[]) => waitFor(() => expect(listed(card)).toEqual(reasons));
  const sent = (b: Awaited<ReturnType<typeof review>>['b'], path: string) => b.callsTo('POST', path).map((c) => c.body);

  it('opens a pull request at once when there is nothing to confirm, and applies nothing', async () => {
    const { b, card, view } = await review({ status: ready(), requests: [compared()] });
    b.on('POST', APPROVE, () => {
      view.proposal.status = { ...ready(), approval: approval('ReadyForPR') };
      return { result: 'ReadyForPR', approval: approval('ReadyForPR') };
    });
    await press(card, OPEN);
    await within(card).findByText('Change approved');
    expect(within(card).getByText('Approved by you for a pull request.')).toBeTruthy();
    expect(within(card).queryByRole('button')).toBeNull();
    expect(sent(b, APPROVE)).toEqual([
      { uid: 'uid-g', headTreeSHA: 'tree-1', previewHash: 'h', confirmHighRisk: false, confirmUnrenderable: false, confirmLiveDiffers: false },
    ]);
    expect(b.callsTo('POST', /\/execute$|dryRun/)).toHaveLength(0);
  });

  const bad = { phase: 'Unrenderable', deployPaths: [{ name: 'eu', rendered: false, reason: 'no such chart' }] };
  const BAD = 'Kaddie couldn’t render this change. eu: no such chart';
  const NO_EFFECT = 'This change has no effect: the cluster already holds every value.';
  const API = 'deployments prod/api';

  it.each<[string, Served, string[], Partial<ApproveRequest>]>([
    ['a risk', { status: ready(), reasons: [riskOf('It replaces every pod.'), riskOf('It replaces every pod.')] }, [`It replaces every pod. ${API}`], { confirmHighRisk: true }],
    ['a deploy path not rendered', { status: ready(bad) }, [BAD], { confirmUnrenderable: true }],
    [
      'a file that no deploy path used',
      { status: ready({ phase: 'Unrenderable', reason: 'UnconsumedPath' }), reasons: [{ reason: 'UnconsumedPath', request: -1, explanation: 'No deploy path used one of the edited files.' }] },
      ['No deploy path used one of the edited files.', 'Kaddie can’t show what every edited file does.'],
      { confirmHighRisk: true, confirmUnrenderable: true },
    ],
    ['a difference from the cluster', { status: ready(), requests: [compared({ noEffect: true })], liveDiffers: 1 }, [`${NO_EFFECT} ${API}`], { confirmLiveDiffers: true }],
    ['an object not compared', { status: ready(), requests: [compared({ state: 'NotCompared', reason: 'Forbidden' })] }, [`Not compared: you can’t read this object. ${API}`], {}],
    [
      'all of them',
      { status: ready(bad), reasons: [riskOf('It replaces every pod.')], requests: [compared({ noEffect: true })], liveDiffers: 1 },
      [`It replaces every pod. ${API}`, `${NO_EFFECT} ${API}`, BAD],
      { confirmHighRisk: true, confirmUnrenderable: true, confirmLiveDiffers: true },
    ],
  ])('asks once with the reasons, and confirms only those: %s', async (_, served, reasons, confirmed) => {
    const { b, card } = await review(served);
    b.on('POST', APPROVE, { result: 'ReadyForPR', approval: approval('ReadyForPR') });
    await press(card, OPEN);
    await asked(card, reasons);
    fireEvent.click(button(card, 'Cancel')!);
    expect(sent(b, APPROVE)).toEqual([]);
    await press(card, OPEN);
    await press(card, 'Open it anyway');
    await waitFor(() =>
      expect(sent(b, APPROVE)).toEqual([
        { uid: 'uid-g', headTreeSHA: 'tree-1', previewHash: 'h', confirmHighRisk: false, confirmUnrenderable: false, confirmLiveDiffers: false, ...confirmed },
      ]),
    );
  });

  it('names every object and file that a reason holds for, also those that the cut hides', async () => {
    const names = Array.from({ length: 30 }, (_, i) => `api-${i}`);
    const { card } = await review({
      status: ready({ requests: names.map((name) => request({ name })) }),
      requests: names.map((_, index) => compared({ noEffect: index === 3 || index >= 28 }, { index })),
      liveDiffers: 3,
      reasons: [
        { ...riskOf('It replaces every pod.'), request: 25 },
        { ...riskOf('It has a secret.'), request: -1, edit: 0 },
      ],
    });
    await press(card, OPEN);
    expect(card.querySelectorAll('ol.steps > li')).toHaveLength(20);
    await asked(card, [
      'It replaces every pod. deployments prod/api-25',
      'It has a secret. apps/api/values.yaml',
      `${NO_EFFECT} 3 objects: deployments prod/api-3, deployments prod/api-28, deployments prod/api-29`,
    ]);
  });

  it('draws a change that moved again, and asks again before anything is approved', async () => {
    const { b, card, preview } = await review({ status: ready(), requests: [compared()], reasons: [riskOf('It replaces every pod.')] });
    const MOVED = 'The proposal, its risks or the live objects changed since you looked at it. Review it again.';
    const next: Preview = { ...preview, previewHash: 'h2', git: { ...preview.git!, requests: [compared({ noEffect: true })], liveDiffers: 1 } };
    b.on('POST', APPROVE, () => (b.on('POST', PREVIEW, next), { result: 'Changed', refusals: [{ reason: 'ProposalChanged', explanation: MOVED }], preview: next }));
    await press(card, OPEN);
    await press(card, 'Open it anyway');
    await within(card).findByText(MOVED);
    expect(within(card).getByText(NO_EFFECT)).toBeTruthy();
    expect(button(card, 'Open it anyway')).toBeNull();
    expect(sent(b, APPROVE)).toHaveLength(1);

    await press(card, OPEN);
    await asked(card, [`It replaces every pod. ${API}`, `${NO_EFFECT} ${API}`]);
    await press(card, 'Open it anyway');
    await waitFor(() => expect(sent(b, APPROVE)[1]).toMatchObject({ previewHash: 'h2', confirmHighRisk: true, confirmLiveDiffers: true }));
  });

  const MOVED = 'The cluster changed since you read this. Nothing was sent. Check the change, then open a pull request again.';
  const holding = (preview: Preview, before: number): Preview => ({
    ...preview,
    git: { ...preview.git!, requests: [compared({}, { diff: [{ path: 'spec.replicas', before, after: 3, admission: false }] })] },
  });

  it('sends nothing when a value in the cluster moved since it was read, and draws it again', async () => {
    const { b, card, preview } = await review({ status: ready(), requests: [compared()] });
    b.on('POST', APPROVE, { result: 'ReadyForPR', approval: approval('ReadyForPR') });
    await waitFor(() => expect(cells(card)).toEqual(['2', '3']));
    b.on('POST', PREVIEW, holding(preview, 50));
    await press(card, OPEN);
    await within(card).findByText(MOVED);
    expect(cells(card)).toEqual(['50', '3']);
    expect(sent(b, APPROVE)).toEqual([]);

    await press(card, OPEN);
    await waitFor(() => expect(sent(b, APPROVE)).toHaveLength(1));
  });

  it('reads the cluster again after the confirmation too', async () => {
    const { b, card, preview } = await review({ status: ready(), requests: [compared()], reasons: [riskOf('It replaces every pod.')] });
    await press(card, OPEN);
    await asked(card, [`It replaces every pod. ${API}`]);
    b.on('POST', PREVIEW, holding(preview, 50));
    await press(card, 'Open it anyway');
    await within(card).findByText(MOVED);
    expect(listed(card)).toEqual([]);
    expect(sent(b, APPROVE)).toEqual([]);
  });

  it('sends nothing when the change was updated since it was read', async () => {
    const { b, card, view, preview } = await review({ status: ready(), requests: [compared()] });
    await waitFor(() => expect(button(card, OPEN)?.disabled).toBe(false));
    const metadata = { ...view.proposal.metadata, resourceVersion: '2' };
    b.on('GET', `/api/proposals/${NAME}`, { ...view, proposal: { ...view.proposal, metadata } }).on('POST', PREVIEW, { ...preview, resourceVersion: '2', previewHash: 'h2' });
    fireEvent.click(button(card, OPEN)!);
    await within(card).findByText(/^This change was updated since you read it\. Nothing was sent\./);
    expect(sent(b, APPROVE)).toEqual([]);
  });

  it('approves nothing while the preview is of another version than the change on screen, and reads the change again', async () => {
    const newer = ready({ headTreeSHA: 'tree-2', requests: [request({ name: 'web' })] });
    const { b, card, view, preview } = await review({ status: ready(), requests: [compared()], previewed: '2' });
    b.on('POST', PREVIEW, { ...preview, git: { ...preview.git!, render: newer.render! } }).on('POST', APPROVE, { result: 'ReadyForPR', approval: approval('ReadyForPR') });
    // The first read and the one that the preview asks for.
    await waitFor(() => expect(b.callsTo('GET', `/api/proposals/${NAME}`)).toHaveLength(2));
    expect(card.querySelector('h3')?.textContent).toBe('Change the number of pods of api');
    expect(cells(card)).toEqual(['Checking…', '3']);
    expect(button(card, OPEN)?.disabled).toBe(true);

    view.proposal.metadata.resourceVersion = '2';
    view.proposal.status = newer;
    fireEvent(document, new Event('visibilitychange'));
    await waitFor(() => expect(card.querySelector('h3')?.textContent).toBe('Change the number of pods of web'));
    await press(card, OPEN);
    await waitFor(() => expect(sent(b, APPROVE)).toMatchObject([{ headTreeSHA: 'tree-2' }]));
  });

  it.each([
    [OPEN, APPROVE],
    ['Dismiss', DISMISS],
  ])('says in the server’s words why it refused: %s', async (name, path) => {
    const { b, card } = await review({ status: ready() });
    b.on('POST', path, { result: 'Refused', refusals: [{ reason: 'AlreadyApproved', explanation: 'A decision is never changed.' }] });
    await press(card, name);
    expect(await within(card).findByText('A decision is never changed.')).toBeTruthy();
    expect(within(card).getByText('Change to review')).toBeTruthy();
  });

  it('says when the answer never came, and shows what was recorded', async () => {
    const { b, card, view } = await review({ status: ready() });
    b.on('POST', APPROVE, () => json({ error: { code: 'UpstreamError', message: 'api down' } }, 502));
    await press(card, OPEN);
    expect((await within(card).findByRole('alert')).textContent).toBe('api down');
    b.on('POST', APPROVE, () => {
      view.proposal.status = { ...ready(), approval: approval('ReadyForPR') };
      return json({ error: { code: 'UpstreamError', message: 'api down' } }, 502);
    });
    await press(card, OPEN);
    expect(await within(card).findByText('Change approved')).toBeTruthy();
  });

  it('dismisses the change that is on screen', async () => {
    const { b, card, view } = await review({ status: ready() });
    b.on('POST', DISMISS, () => {
      view.proposal.status = { ...ready(), approval: approval('Dismissed') };
      return { result: 'Dismissed' };
    });
    await press(card, 'Dismiss');
    expect(await within(card).findByText('Dismissed by you. Nothing was changed.')).toBeTruthy();
    expect(sent(b, DISMISS)).toEqual([{ uid: 'uid-g' }]);
    expect(within(card).queryByRole('button')).toBeNull();
  });

  it('dismisses a change that is never rendered', async () => {
    const { b, card, view } = await review({});
    b.on('POST', DISMISS, () => {
      view.proposal.status = { approval: approval('Dismissed') };
      return { result: 'Dismissed' };
    });
    await press(card, 'Dismiss');
    expect(await within(card).findByText('Dismissed by you. Nothing was changed.')).toBeTruthy();
    expect(sent(b, DISMISS)).toEqual([{ uid: 'uid-g' }]);
  });

  const said = (reason: string): Refusal => ({ reason, explanation: `The server says ${reason}.` });

  /* null: the button is not drawn. */
  it.each<[string, Served, string, boolean | null, boolean | null]>([
    ['paused', { refusals: [said('ExecutionPaused')] }, 'The server says ExecutionPaused.', false, false],
    ['paused, where a dismissal is taken', { unapprovable: [said('ExecutionPaused')] }, 'The server says ExecutionPaused.', false, true],
    ['halted', { refusals: [said('Halted')] }, 'The server says Halted.', null, null],
    ['not permitted, by the server', { refusals: [said('NotPermitted')], mayAct: false }, 'The server says NotPermitted.', null, null],
    ['not permitted, by the access review', { mayAct: false }, 'You aren’t allowed to open a pull request or dismiss this change (update sreproposals/status).', null, null],
    ['paused, not rendered yet', { status: {}, refusals: [said('ExecutionPaused')] }, 'The server says ExecutionPaused.', null, false],
    ['halted, not rendered yet', { status: {}, refusals: [said('Halted')] }, 'The server says Halted.', null, null],
    ['not permitted, not rendered yet', { status: {}, mayAct: false }, 'You aren’t allowed to dismiss this change (update sreproposals/status).', null, null],
    ['the render failed', { status: { render: { phase: 'Failed', reason: 'TooLarge' } }, unapprovable: [said('RenderFailed')] }, 'The server says RenderFailed.', null, true],
  ])('offers only what the server takes, and says why: %s', async (_, served, line, open, dismiss) => {
    const { card } = await review({ status: ready(), ...served });
    expect(await within(card).findByText(line)).toBeTruthy();
    const works = (name: string) => {
      const found = button(card, name);
      return found && !found.disabled;
    };
    expect([works(OPEN), works('Dismiss')]).toEqual([open, dismiss]);
    expect(card.querySelectorAll('.cfoot p')).toHaveLength(1);
  });
});
