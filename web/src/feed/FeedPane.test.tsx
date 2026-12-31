/* The Feed pane: refreshing, hidden tabs, what is kept across a visit to Ask Kaddie, focus, the writes of a
   card, and the states of the reads. */
import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { apiError, defaultBackend, json, kubeForbidden, renderApp, sreConfig, SRECONFIG_PATH, summary, type FakeBackend } from '../test/harness';

const TRIGGERS = '/api/k8s/apis/kaddie.org/v1alpha1/sretriggers';
const DISMISS = '/api/proposals/limit/dismiss';

const minutesAgo = (n: number) => new Date(Date.now() - n * 60_000).toISOString();

const proposal = (name: string, namespace = 'payments', phase = '') => ({
  proposal: {
    metadata: { name, uid: `uid-${name}`, creationTimestamp: minutesAgo(10) },
    spec: {
      type: 'API',
      sessionId: 'ses_1',
      api: {
        requests: [
          { verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace, name: 'checkout', patchType: 'application/merge-patch+json', body: '{"spec":{"replicas":3}}' },
        ],
      },
    },
    ...(phase ? { status: { execution: { phase, actedBy: 'alice', actedAt: minutesAgo(1), results: [] } } } : {}),
  },
  static: [],
  renderFailed: false,
  highRisk: false,
});

const event = (name: string, namespace = 'payments') => ({
  owner: { apiGroup: 'apps', kind: 'Deployment', namespace, name },
  involvedObject: { apiGroup: '', kind: 'Pod', namespace, name: `${name}-x1` },
  reason: 'BackOff',
  message: 'Back-off restarting failed container',
  count: 4,
  firstTimestamp: minutesAgo(30),
  lastTimestamp: minutesAgo(2),
  reportingComponent: 'kubelet',
});

function backend(): FakeBackend {
  return defaultBackend()
    .on('GET', '/api/proposals', { items: [proposal('limit')] })
    .on('GET', '/api/events', { items: [event('api', 'storefront')] })
    .on('GET', TRIGGERS, { items: [] })
    .on('GET', '/api/sessions', { sessions: [] })
    .on('GET', '/api/sessions/ses_1', { summary: summary({ id: 'ses_1' }), records: [], nextSeq: 0, more: false });
}

const pane = () => document.getElementById('feedpane')!;
const stream = () => document.getElementById('stream')!;
const cards = () => [...pane().querySelectorAll<HTMLElement>('li.card')];
const cardKeys = () => cards().map((c) => c.dataset.key);
const press = (act_: string, within: ParentNode = document) => fireEvent.click(within.querySelector<HTMLElement>(`[data-do="${act_}"]`)!);
const tabs = () => [...pane().querySelectorAll('.tabs button')].map((b) => `${b.textContent}:${b.getAttribute('aria-pressed')}`);
const WARNING = 'warning:storefront/Deployment/api';
const read = () => waitFor(() => expect(cards()).toHaveLength(2));

let visibility: DocumentVisibilityState = 'visible';
const setVisibility = (v: DocumentVisibilityState) => {
  visibility = v;
  document.dispatchEvent(new Event('visibilitychange'));
};

// jsdom lays nothing out, so an element keeps no scroll position. These tests give it one.
const scrolled = new WeakMap<Element, number>();

beforeEach(() => {
  visibility = 'visible';
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => visibility });
  Object.defineProperty(HTMLElement.prototype, 'scrollTop', {
    configurable: true,
    get(this: Element) {
      return scrolled.get(this) ?? 0;
    },
    set(this: Element, top: number) {
      scrolled.set(this, top);
    },
  });
  window.localStorage.clear();
});

afterEach(() => {
  vi.useRealTimers();
  delete (HTMLElement.prototype as { scrollTop?: number }).scrollTop;
});

describe('keeping up', () => {
  it('reads again every inboxRefreshSeconds without loading again or losing the place, and not while the tab is hidden', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const b = backend();
    renderApp({ backend: b });
    await read();
    const first = cards()[0];
    stream().scrollTop = 120;
    fireEvent.scroll(stream());

    b.on('GET', '/api/events', { items: [event('api', 'storefront'), event('worker', 'storefront')] });
    await act(() => vi.advanceTimersByTimeAsync(31_000));
    await waitFor(() => expect(cards()).toHaveLength(3));
    expect(pane().querySelector('.hold')).toBeNull();
    expect(cards()).toContain(first);
    expect(stream().scrollTop).toBe(120);

    setVisibility('hidden');
    const reads = b.callsTo('GET', '/api/events').length;
    await act(() => vi.advanceTimersByTimeAsync(120_000));
    expect(b.callsTo('GET', '/api/events')).toHaveLength(reads);

    setVisibility('visible');
    await waitFor(() => expect(b.callsTo('GET', '/api/events').length).toBeGreaterThan(reads));
  });

  it('keeps the values it had when a refresh fails, and says from when they are', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const b = backend();
    renderApp({ backend: b });
    await read();
    b.on('GET', '/api/events', () => apiError(500, 'Internal', 'down'));
    await act(() => vi.advanceTimersByTimeAsync(31_000));
    await waitFor(() => expect(pane().querySelector('.stale')).toBeTruthy());
    expect(cards()).toHaveLength(2);
  });
});

describe('what is kept', () => {
  it('the scroll place, the tab and the picked card survive a visit to Ask Kaddie', async () => {
    renderApp({ backend: backend() });
    await read();
    press(`filter:warnings`);
    stream().scrollTop = 90;
    fireEvent.scroll(stream());
    press(`sel:${WARNING}`);

    press('drawer:ask');
    expect(document.getElementById('stream')).toBeNull();
    press('drawer:feed');
    expect(stream().scrollTop).toBe(90);
    expect(tabs()[2]).toBe('Warnings1:true');
    expect(cards()[0]!.classList.contains('picked')).toBe(true);
  });

  it('says which tab and which card are on, to a screen reader too', async () => {
    renderApp({ backend: backend() });
    await read();
    expect(tabs()).toEqual(['All2:true', 'Changes1:false', 'Warnings1:false']);
    const tab = document.getElementById('tab-feed')!;
    expect(tab.getAttribute('aria-selected')).toBe('true');

    const headline = () => pane().querySelector<HTMLElement>(`[data-key="${WARNING}"] .hl`)!;
    expect(headline().getAttribute('aria-pressed')).toBe('false');
    fireEvent.click(headline());
    expect(headline().getAttribute('aria-pressed')).toBe('true');
    expect(pane().querySelectorAll('li.card.picked')).toHaveLength(1);
    fireEvent.click(headline());
    expect(headline().getAttribute('aria-pressed')).toBe('false');
  });

  it('lets go of the picked card when the drawer closes, and returns the focus to the button', async () => {
    renderApp({ backend: backend() });
    await read();
    press(`sel:${WARNING}`);
    fireEvent.click(screen.getByRole('button', { name: 'Close the drawer' }));
    await waitFor(() => expect(document.activeElement?.id).toBe('feedbtn'));
    fireEvent.click(document.getElementById('feedbtn')!);
    await waitFor(() => expect(document.activeElement?.id).toBe('tab-feed'));
    expect(pane().querySelector('li.card.picked')).toBeNull();
  });
});

describe('the picked card follows the card acted on', () => {
  const pickedKeys = () => cards().filter((c) => c.classList.contains('picked')).map((c) => c.dataset.key);
  const creating = () => {
    const view = proposal('new');
    const request = { verb: 'create', apiVersion: 'v1', resource: 'configmaps', namespace: 'payments', name: '', body: '{"kind":"ConfigMap","metadata":{"name":"limits"}}' };
    return { ...view, proposal: { ...view.proposal, spec: { ...view.proposal.spec, api: { requests: [request] } } } };
  };

  it('moves to another card when its button is pressed, and stays when its own is', async () => {
    renderApp({ backend: backend() });
    await read();
    press(`sel:${WARNING}`);
    press('prop:limit');
    press('drawer:feed');
    expect(pickedKeys()).toEqual(['review:limit']);
    press('prop:limit');
    press('drawer:feed');
    expect(pickedKeys()).toEqual(['review:limit']);
  });

  it('picks nothing when no card was picked', async () => {
    renderApp({ backend: backend() });
    await read();
    press('prop:limit');
    press('drawer:feed');
    expect(pickedKeys()).toEqual([]);
  });

  it('clears when the other card names no object', async () => {
    renderApp({ backend: backend().on('GET', '/api/proposals', { items: [creating()] }) });
    await read();
    press(`sel:${WARNING}`);
    press('prop:new');
    press('drawer:feed');
    expect(cards()).toHaveLength(2);
    expect(pickedKeys()).toEqual([]);
  });

  it.each(['review:limit', WARNING])('clears when a change is dismissed while %s is picked', async (key) => {
    // The list still has the change, so its card is there to show that it isn't picked.
    const b = backend().on('POST', DISMISS, { result: 'Dismissed' });
    renderApp({ backend: b });
    await read();
    press(`sel:${key}`);
    press('dismiss:limit');
    expect(pickedKeys()).toEqual(['review:limit']);
    await waitFor(() => expect(pickedKeys()).toEqual([]));
    expect(cards()).toHaveLength(2);
  });

  it('stays on a card whose Dismiss failed', async () => {
    renderApp({ backend: backend().on('POST', DISMISS, () => apiError(409, 'Conflict', 'someone else is applying it')) });
    await read();
    press(`sel:${WARNING}`);
    press('dismiss:limit');
    await screen.findByText('someone else is applying it');
    expect(pickedKeys()).toEqual(['review:limit']);
  });
});

describe('what a card does', () => {
  it('Investigate pins the card and writes the message, and sends nothing', async () => {
    const b = backend();
    renderApp({ backend: b });
    await read();
    press(`askcard:${WARNING}`);
    const msg = () => document.getElementById('msg') as HTMLTextAreaElement;
    await waitFor(() => expect(msg().value).toBe('Investigate Deployment storefront/api: '));
    await waitFor(() => expect(document.activeElement).toBe(msg()));
    expect(document.getElementById('tab-ask')!.getAttribute('aria-selected')).toBe('true');
    expect(document.getElementById('pin')!.textContent).toContain('A container keeps failing in api');
    expect(b.calls.filter((c) => c.method === 'POST' && c.path.startsWith('/api/sessions'))).toEqual([]);
  });

  it('Review change opens Ask Kaddie on the session that drafted it', async () => {
    const b = backend();
    renderApp({ backend: b });
    await read();
    press('prop:limit');
    expect(document.getElementById('tab-ask')!.getAttribute('aria-selected')).toBe('true');
    await waitFor(() => expect(b.callsTo('GET', '/api/sessions/ses_1').length).toBeGreaterThan(0));
    expect(document.getElementById('pin')!.textContent).toBe('');
  });

  it('Dismiss is off, with the permission named, for someone who may not record the outcome', async () => {
    const b = backend();
    b.on('POST', '/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews', (c) => {
      const about = (c.body as { spec: { resourceAttributes: { resource: string; subresource?: string } } }).spec.resourceAttributes;
      return { status: { allowed: !(about.resource === 'sreproposals' && about.subresource === 'status') } };
    });
    renderApp({ backend: b });
    await read();
    const dismiss = () => pane().querySelector<HTMLButtonElement>('[data-do="dismiss:limit"]')!;
    await waitFor(() => expect(dismiss().disabled).toBe(true));
    const why = document.getElementById(dismiss().getAttribute('aria-describedby') ?? '');
    expect(why?.textContent).toBe('You aren’t allowed to apply or dismiss changes (update sreproposals/status).');
    // Once for the Feed, not once a card.
    expect(why?.closest('li')).toBeNull();
    expect(screen.getAllByText(why!.textContent!)).toHaveLength(1);
    fireEvent.click(dismiss());
    expect(b.callsTo('POST', DISMISS)).toHaveLength(0);
  });

  it('Dismiss is busy while it is sent, then the card leaves and it says so', async () => {
    const b = backend();
    let answer!: (r: Response) => void;
    b.on('POST', DISMISS, () => new Promise<Response>((resolve) => (answer = resolve)));
    renderApp({ backend: b });
    await read();
    const dismiss = () => pane().querySelector<HTMLButtonElement>('[data-do="dismiss:limit"]')!;
    fireEvent.click(dismiss());
    expect(dismiss().getAttribute('aria-busy') ?? String(dismiss().disabled)).toBe('true');
    fireEvent.click(dismiss());
    expect(b.callsTo('POST', DISMISS)).toHaveLength(1);
    expect(b.callsTo('POST', DISMISS)[0]!.body).toMatchObject({ uid: 'uid-limit' });

    b.on('GET', '/api/proposals', { items: [proposal('limit', 'payments', 'Dismissed')] });
    await act(async () => answer(json({ result: 'Dismissed' })));
    await waitFor(() => expect(cardKeys()).toEqual([WARNING]));
    expect(document.getElementById('say')!.textContent).toContain('Dismissed: Change the number of pods of checkout');
  });

  it('a Dismiss that fails says why on the card, and can be pressed again', async () => {
    const b = backend().on('POST', DISMISS, () => apiError(409, 'Conflict', 'someone else is applying it'));
    renderApp({ backend: b });
    await read();
    press('dismiss:limit');
    expect(await screen.findByText('someone else is applying it')).toBeTruthy();
    expect(pane().querySelector<HTMLButtonElement>('[data-do="dismiss:limit"]')!.disabled).toBe(false);
  });

  it('has no Apply button: applying is done in the conversation, where the dry run is', async () => {
    renderApp({ backend: backend() });
    await read();
    expect([...pane().querySelectorAll('[data-do="prop:limit"], [data-do="dismiss:limit"]')].map((e) => e.textContent)).toEqual(['Review change', 'Dismiss']);
    expect(pane().textContent).not.toContain('Apply');
  });

  it('on a narrow window, following a trigger’s name gets the drawer out of the way', async () => {
    window.innerWidth = 390;
    const trigger = { metadata: { name: 'node-not-ready' }, spec: {}, status: { conditions: [{ type: 'Valid', status: 'False', reason: 'Unreadable', message: 'forbidden' }] } };
    renderApp({ backend: backend().on('GET', TRIGGERS, { items: [trigger] }) });
    await waitFor(() => expect(document.getElementById('n')!.textContent).toBe('3'));
    fireEvent.click(document.getElementById('feedbtn')!);
    press('opentrig:node-not-ready', pane());
    await waitFor(() => expect(document.getElementById('drawer')!.hidden).toBe(true));
    await waitFor(() => expect(document.title).toBe('Triggers · Kaddie'));
    window.innerWidth = 1024;
  });

  it('the line above the first card shows all namespaces again, in the address too', async () => {
    renderApp({ path: '/cluster?ns=payments', backend: backend() });
    await waitFor(() => expect(cards()).toHaveLength(1));
    expect(pane().querySelector('.scope')!.textContent).toContain('Only payments');
    expect(tabs()).toEqual(['All1:true', 'Changes1:false', 'Warnings0:false']);
    press('nsclear', pane());
    await read();
    expect(pane().querySelector('.scope')).toBeNull();
  });
});

describe('a change that goes through a pull request', () => {
  const PATCH = proposal('any').proposal.spec.api.requests[0]!;
  const approval = { phase: 'ReadyForPR', actedBy: 'alice', actedAt: minutesAgo(4) };
  const render = { phase: 'Rendered', requests: [PATCH] };
  const edits = [{ operation: 'Edit', path: 'charts/shop/values.yaml', oldText: 'replicas: 2', newText: 'replicas: 3' }];
  const pr = (url: string) => ({ render, approval, pr: { state: 'Open', number: 12, branch: 'kaddie/u1', url } });
  const git = (status: object) => {
    const view = proposal('shop');
    return { ...view, proposal: { ...view.proposal, spec: { type: 'Git', sessionId: 'ses_1', git: { repository: 'platform', edits } }, status } };
  };
  const config = (mode = 'Enabled') => ({
    metadata: { name: 'default', resourceVersion: '1' },
    spec: { mode, repositories: [{ name: 'platform', url: 'https://git.example.com/ops/platform.git', targetBranch: 'main' }] },
  });
  const serving = (status: object, mode?: string) =>
    backend()
      .on('GET', '/api/proposals', { items: [git(status)] })
      .on('GET', SRECONFIG_PATH, config(mode));
  const card = () => cards().find((c) => c.dataset.key !== WARNING)!;
  const buttons = () => [...card().querySelectorAll<HTMLButtonElement>('.acts .btn')].map((b) => `${b.textContent}${b.disabled ? ' (off)' : ''}`);

  it.each<[string, object, string | undefined, string[]]>([
    ['not rendered yet', {}, undefined, ['Review change', 'Dismiss']],
    ['not rendered yet while changes are paused', {}, 'ExecutionPaused', ['Review change', 'Dismiss (off)']],
    ['not rendered yet while Kaddie is halted', {}, 'Halted', ['Review change']],
    ['waiting for a person', { render: { phase: 'Waiting', reason: 'NoGitCredential' } }, undefined, ['Review change', 'Dismiss']],
    ['in review', { render }, undefined, ['Review change', 'Dismiss']],
    ['in review while changes are paused', { render }, 'ExecutionPaused', ['Review change', 'Dismiss (off)']],
    ['in review while Kaddie is halted', { render }, 'Halted', ['Review change']],
    ['pull request open', pr('https://git.example.com/ops/platform/pulls/12'), undefined, ['View pull request', 'Open change']],
    ['pull request not opened', { render, approval, pushFailure: { reason: 'BaseTooOld' } }, undefined, ['Ask Kaddie for a new change', 'Open change']],
  ])('%s: its buttons', async (_name, status, mode, want) => {
    renderApp({ backend: serving(status, mode) });
    await read();
    await waitFor(() => expect(buttons()).toEqual(want));
    expect(document.getElementById('n')!.textContent).toBe('2');
  });

  it('shows the edited files until it is rendered, then what it changes in the cluster', async () => {
    const b = serving({});
    const { unmount } = renderApp({ backend: b });
    await read();
    await waitFor(() => expect(card().textContent).toContain('Pull request to platform, into main'));
    expect(card().querySelector('h3')!.textContent).toBe('Edit charts/shop/values.yaml');
    expect(card().querySelector('pre.diff')).toBeTruthy();
    unmount();

    renderApp({ backend: serving({ render }).on('GET', '/api/k8s/apis/apps/v1/namespaces/payments/deployments/checkout', { spec: { replicas: 2 } }) });
    await read();
    await waitFor(() => expect([...card().querySelectorAll('td')].map((d) => d.textContent)).toEqual(['2', '3']));
    expect(card().querySelector('pre.diff')).toBeNull();
  });

  it.each([
    [{ phase: 'Unrenderable', requests: [PATCH], deployPaths: [{ name: 'eu', rendered: false, reason: 'no such chart' }] }, 'Kaddie couldn’t render this change. eu: no such chart'],
    [{ phase: 'Failed', reason: 'TooLarge' }, 'TooLarge The rendered result is too large to show.'],
    [
      { phase: 'Waiting', reason: 'BranchNotFound', message: 'The repository platform has no branch main.' },
      'BranchNotFound Kaddie can’t render this change yet. The repository platform has no branch main. Create the branch, or correct the target branch in SREConfig.',
    ],
  ])('says why there is no full render: %o', async (partly, line) => {
    renderApp({ backend: serving({ render: partly }) });
    await read();
    await waitFor(() => expect(card().querySelector('.cright .kube')?.textContent).toBe(line));
  });

  it('reads no object of a long list until its row is opened', async () => {
    const names = ['a', 'b', 'c', 'd'];
    const b = serving({ render: { phase: 'Rendered', requests: names.map((name) => ({ ...PATCH, name })) } });
    names.forEach((n) => b.on('GET', `/api/k8s/apis/apps/v1/namespaces/payments/deployments/${n}`, { spec: { replicas: 2 } }));
    const reads = () => b.calls.filter((c) => /\/deployments\/[a-d]$/.test(c.path)).map((c) => c.path.slice(-1));
    renderApp({ backend: b });
    await read();
    expect(reads()).toEqual([]);
    press('fold:req:shop:2');
    await waitFor(() => expect([...card().querySelectorAll('td')].map((d) => d.textContent)).toEqual(['2', '3']));
    expect(reads()).toEqual(['c']);
  });

  const NOT_A_LINK = 'Not a link: this address isn’t a page of the registered repository platform.';
  it.each([
    ['https://git.example.com/ops/platform/pulls/12', false],
    ['https://git.example.net/ops/platform/pulls/12', true],
    ['https://git.example.com/evil/platform/pulls/12', true],
    ['javascript:alert(1)', true],
  ])('an open pull request says its number and address %s, links to it, or warns when the address is not the repository’s: %s', async (url, warns) => {
    renderApp({ backend: serving(pr(url)) });
    await read();
    await waitFor(() => expect(card().textContent).toContain('Target branchmain'));
    expect(card().textContent).toContain('#12');
    expect(card().textContent).toContain(url);
    expect(card().textContent!.includes(NOT_A_LINK)).toBe(warns);
    expect(card().querySelector('a.btn')?.getAttribute('href') ?? null).toBe(warns ? null : url);
  });

  it('says that an address can’t be checked when its repository is no longer registered', async () => {
    renderApp({ backend: serving(pr('https://git.example.com/ops/platform/pulls/12')).on('GET', SRECONFIG_PATH, { ...config(), spec: { mode: 'Enabled' } }) });
    await read();
    await waitFor(() => expect(card().querySelector('.cright .kube')?.textContent).toBe('Not a link: platform is no longer registered, so this address can’t be checked.'));
  });

  it('that was not opened says why, and asks for a new change in the session that drafted it', async () => {
    const pushFailure = { reason: 'EditsDontApply', details: [{ edit: 0, check: 'OldTextNotFound' }] };
    const b = serving({ render, approval, pushFailure }).on('POST', '/api/sessions/ses_1/messages', {});
    renderApp({ backend: b });
    await read();
    expect(card().textContent).toContain('The edits no longer fit the files.');
    expect(card().querySelector('pre')!.textContent).toBe('charts/shop/values.yaml: OldTextNotFound');
    press('redo:shop');
    await waitFor(() => expect(b.callsTo('POST', '/api/sessions/ses_1/messages')[0]?.body).toMatchObject({ text: 'The pull request wasn’t opened. Draft a new change.' }));
  });

  it('is an access request when all it does is let Kaddie read one more type', async () => {
    const pods = { apiGroups: [''], resources: ['pods'], verbs: ['get', 'list', 'watch'] };
    const body = JSON.stringify({ rules: [pods, { ...pods, resources: ['nodes'] }] });
    const role = { ...PATCH, apiVersion: 'rbac.authorization.k8s.io/v1', resource: 'clusterroles', namespace: '', name: 'kaddie-agent-read', body };
    const b = serving({ render: { phase: 'Rendered', requests: [role] } });
    b.on('GET', '/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read', { metadata: { name: 'kaddie-agent-read' }, rules: [pods] });
    renderApp({ backend: b });
    await read();
    expect(card().querySelector('.strip b')!.textContent).toBe('Access request');
    expect(card().querySelector('h3')!.textContent).toBe('Let Kaddie read nodes');
    expect([...card().querySelectorAll('tr')].map((r) => r.textContent)).toEqual(['API groupcore', 'Resourcenodes', 'Allowsget, list, watch', 'WhereEvery namespace']);
  });

  it('moves the pick to its card when its button is pressed, and lets go of it once dismissed', async () => {
    renderApp({ backend: serving({ render }).on('POST', '/api/proposals/shop/dismiss', { result: 'Dismissed' }) });
    await read();
    press(`sel:${WARNING}`);
    press('prop:shop');
    press('drawer:feed');
    expect(card().classList.contains('picked')).toBe(true);
    press('dismiss:shop');
    await waitFor(() => expect(pane().querySelector('li.card.picked')).toBeNull());
  });
});

describe('a repository request', () => {
  const deployPaths = [
    { name: 'shop', path: 'charts/shop', tool: 'Helm', namespace: 'payments', extraArgs: ['--set', 'title=My shop'] },
    { name: 'base', path: 'base', tool: 'Kustomize', extraArgs: ['--enable-helm'] },
    { name: 'crds', path: 'crds', tool: 'Plain' },
  ];
  it.each([
    [
      { action: 'Add', name: 'platform', url: 'https://git.example.com/platform.git', targetBranch: 'main', deployPaths: [] },
      'Register the repository platform',
      ['Nameplatform', 'Addresshttps://git.example.com/platform.git', 'Target branchmain', 'Deploy pathsNone yet'],
    ],
    [
      { action: 'Set', name: 'platform', deployPaths },
      'Set the deploy paths of platform',
      [
        'Nameplatform',
        'Deploy pathsshopFolder charts/shop, namespace paymentshelm template . --namespace payments --set \'title=My shop\'' +
          'baseFolder basekubectl kustomize . --enable-helm' +
          'crdsFolder crdsPlain YAML files, read as they are',
      ],
    ],
  ])('says what it asks for: $action', async (repository, head, rows) => {
    renderApp({ backend: backend().on('GET', '/api/proposals', { items: [{ ...proposal('ask', ''), repository }] }) });
    await read();
    const card = cards().find((c) => c.dataset.key === 'repo:ask')!;
    expect(card.querySelector('.strip b')!.textContent).toBe('Repository request');
    expect(card.querySelector('h3')!.textContent).toBe(head);
    expect([...card.querySelectorAll('tr')].map((r) => r.textContent)).toEqual(rows);
    expect([...card.querySelectorAll('.acts .btn')].map((b) => b.textContent)).toEqual(['Review request', 'Dismiss']);
  });

  const marked = { ...sreConfig('Enabled'), metadata: { name: 'default', labels: { 'kustomize.toolkit.fluxcd.io/name': 'kaddie', 'kustomize.toolkit.fluxcd.io/namespace': 'flux-system' } } };
  const BY = 'Flux Kustomization (flux-system/kaddie) deploys Kaddie’s settings from git, so a sync may ';
  const added = { action: 'Add', name: 'platform', url: 'https://git.example.com/platform.git', targetBranch: 'main', deployPaths };
  it.each<[string, object, string, object, string | null]>([
    ['open, and marked', marked, '', added, `${BY}remove this entry. Once this is applied, Kaddie drafts a pull request that adds it to the manifest, or tells you that it has to be added there by hand.`],
    ['open, marked, for a repository that is registered', marked, '', { action: 'Set', name: 'platform', deployPaths }, `${BY}undo this change. Once this is applied, Kaddie drafts a pull request that makes it in the manifest, or tells you that it has to be made there by hand.`],
    ['open, and not marked', sreConfig('Enabled'), '', added, null],
    ['failed, and marked', marked, 'Failed', added, null],
  ])('says that a sync may undo it only while it is open and the settings are deployed from git: %s', async (_, config, phase, repository, note) => {
    const { services } = renderApp({ backend: backend().on('GET', SRECONFIG_PATH, config).on('GET', '/api/proposals', { items: [{ ...proposal('ask', '', phase), repository }] }) });
    await read();
    await waitFor(() => expect(services.data.runState.get().value).toBeDefined());
    const card = cards().find((c) => c.dataset.key !== WARNING)!;
    expect(card.querySelector('.kube')?.textContent ?? null).toBe(note);
  });
});

describe('reads that are slow, fail or are refused', () => {
  const forever = () => new Promise<never>(() => undefined);

  it('draws nothing for 200 ms, then three still placeholders, with every number blank', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    renderApp({ backend: backend().on('GET', '/api/proposals', forever) });
    await act(() => vi.advanceTimersByTimeAsync(100));
    expect(pane().querySelectorAll('.hold')).toHaveLength(0);
    await act(() => vi.advanceTimersByTimeAsync(200));
    expect(pane().querySelectorAll('.hold')).toHaveLength(3);
    expect([...pane().querySelectorAll('.tabs button span')].map((s) => s.textContent)).toEqual(['', '', '']);
    expect(document.getElementById('n2')!.textContent).toBe('');
    expect(document.getElementById('n')!.textContent).toBe('');

    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(pane().textContent).toContain('Still reading the changes…');
    expect(cardKeys()).toEqual([WARNING]);
  });

  it('shows the cards it has and names the source that failed, without claiming the list is complete', async () => {
    renderApp({ backend: backend().on('GET', TRIGGERS, () => apiError(500, 'Internal', 'down')) });
    await read();
    expect(pane().textContent).toContain('Couldn’t read the triggers.');
    expect(pane().querySelector('.end')).toBeNull();
  });

  it('names the verb, the kind and the scope of a permission that is missing', async () => {
    renderApp({ backend: backend().on('GET', TRIGGERS, () => kubeForbidden('list', 'sretriggers', 'kaddie.org')) });
    await read();
    expect(pane().textContent).toContain('You don’t have permission to list sretriggers.kaddie.org across the cluster.');
  });

  it('works without Kubernetes warnings where the server does not serve them, and says so in one line', async () => {
    renderApp({ backend: backend().on('GET', '/api/events', () => apiError(404, 'NotFound', 'no route')) });
    await waitFor(() => expect(cardKeys()).toEqual(['review:limit']));
    expect(pane().textContent).toContain('Warnings from Kubernetes aren’t shown here: this version of Kaddie can’t collect them yet.');
    expect(pane().querySelector('.readfail')).toBeNull();
    expect(pane().querySelector('.end')).toBeTruthy();
    press('filter:changes');
    expect(pane().textContent).not.toContain('Warnings from Kubernetes aren’t shown here');
  });

  it('says when there is nothing to act on, with zeroes', async () => {
    renderApp({ backend: backend().on('GET', '/api/proposals', { items: [] }).on('GET', '/api/events', { items: [] }) });
    expect(await screen.findByText('There’s nothing to act on.')).toBeTruthy();
    expect(tabs()).toEqual(['All0:true', 'Changes0:false', 'Warnings0:false']);
  });
});
