/* A change that asks for read access or for a repository reads the same in its conversation as on its Feed card. */
import { waitFor, within } from '@testing-library/react';
import { expect, it } from 'vitest';

import type { DryRun, Preview, ProposalView, RepositoryRequest } from '../api/exec';
import { AGENT_READ_ROLE_PATH, type LiveProposal } from '../api/k8s';
import { basicRecords, defaultBackend, rec, renderApp, serveSession, SESSION_ID, sreConfig, SRECONFIG_PATH, sseStream, summary } from '../test/harness';

type Status = NonNullable<LiveProposal['status']>;

const NAME = 'asked';
const rule = (group: string, resource: string) => ({ apiGroups: [group], resources: [resource], verbs: ['get', 'list', 'watch'] });
const PODS = rule('', 'pods');
const NODES = rule('', 'nodes');

const roleRequest = (patchType: string, body: unknown) => ({
  verb: 'patch',
  apiVersion: 'rbac.authorization.k8s.io/v1',
  resource: 'clusterroles',
  name: 'kaddie-agent-read',
  patchType,
  body: JSON.stringify(body),
});
const view = (spec: LiveProposal['spec'], status: Status, over: Partial<ProposalView> = {}): ProposalView => ({
  proposal: { metadata: { name: NAME, uid: 'uid-a', resourceVersion: '1', creationTimestamp: new Date(Date.now() - 60_000).toISOString() }, spec: { sessionId: SESSION_ID, ...spec }, status },
  static: [],
  renderFailed: false,
  highRisk: false,
  ...over,
});

const gitAccess = (status: Status = {}) =>
  view(
    {
      type: 'Git',
      git: {
        repository: 'platform',
        edits: [{ operation: 'Edit', path: 'values.yaml', oldText: 'extraResources: []', newText: 'extraResources:\n  - group: ""\n    resource: nodes' }],
      },
    },
    { render: { phase: 'Rendered', requests: [roleRequest('application/merge-patch+json', { rules: [PODS, NODES] })] }, ...status },
  );
const apiAccess = (status: Status = {}) =>
  view({ type: 'Api', api: { requests: [roleRequest('application/json-patch+json', [{ op: 'add', path: '/rules/-', value: NODES }])] } }, status, { readType: { group: '', resource: 'nodes' } });

const SHOP: RepositoryRequest = {
  action: 'Add',
  name: 'shop',
  url: 'https://git.example.com/shop.git',
  targetBranch: 'main',
  deployPaths: [{ name: 'web', path: 'charts/web', tool: 'Helm', namespace: 'shop' }],
};
const repository = (status: Status = {}) =>
  view(
    {
      type: 'Api',
      api: {
        requests: [
          { verb: 'patch', apiVersion: 'kaddie.org/v1alpha1', resource: 'sreconfigs', name: 'default', patchType: 'application/json-patch+json', body: JSON.stringify([{ op: 'add', path: '/spec/repositories/-', value: SHOP }]) },
        ],
      },
    },
    status,
    { repository: SHOP },
  );

const ACCESS = ['API group: core', 'Resource: nodes', 'Allows: get, list, watch', 'Where: Every namespace'];
const REPOSITORY = ['Name: shop', 'Address: https://git.example.com/shop.git', 'Target branch: main', 'Deploy paths: webFolder charts/web, namespace shophelm template . --namespace shop'];
const REFUSAL = 'admission webhook "policy.example.com" denied the request';
const failed: Status = { execution: { phase: 'Failed', actedBy: 'sam', actedAt: new Date().toISOString(), results: [{ outcome: 'Failed', message: REFUSAL }] } };

/** Opens the change's conversation, or the page at `path`. */
function show(
  v: ProposalView,
  { path = `/sessions/${SESSION_ID}`, live = [PODS], dryRun = { ok: true }, run = sreConfig('Enabled') }: { path?: string; live?: object[]; dryRun?: DryRun; run?: object } = {},
) {
  const s = summary({ proposals: [NAME] });
  const b = defaultBackend().on('GET', '/api/sessions', { sessions: [s] }).on('GET', SRECONFIG_PATH, run);
  serveSession(b, { summary: s, records: [...basicRecords(), rec(9, 'proposal_created', { name: NAME, uid: 'uid-a' }, { run: 'run_01' })] });
  const render = v.proposal.status?.render;
  const git = render && {
    render,
    requests: [{ index: 0, diff: [], findings: [], live: { state: 'AsExpected' as const, noEffect: live.includes(NODES), liveOnly: [] } }],
    liveDiffers: 0,
    canDismiss: [],
  };
  const preview: Preview = {
    name: NAME,
    uid: 'uid-a',
    resourceVersion: '1',
    canAct: [],
    static: [],
    requests: render ? [] : [{ index: 0, resolved: true, dryRun, diff: [], findings: [], likelyToFail: false }],
    highRisk: false,
    reasons: [],
    previewHash: 'h',
    ...(git ? { git } : {}),
  };
  b.on('GET', `/api/sessions/${SESSION_ID}/follow`, (c) => sseStream(c.signal).response)
    .on('GET', '/api/proposals', { items: [v] })
    .on('GET', `/api/proposals/${NAME}`, v)
    .on('POST', `/api/proposals/${NAME}/preview`, preview)
    .on('GET', AGENT_READ_ROLE_PATH, { metadata: { name: 'kaddie-agent-read' }, rules: live })
    .on('GET', '/api/events', { items: [] })
    .on('GET', '/api/k8s/apis/kaddie.org/v1alpha1/sretriggers', { items: [] })
    .on('GET', '/api/k8s/api/v1', { resources: [] })
    .on('GET', '/api/k8s/apis', { groups: [] });
  return renderApp({ path, backend: b });
}

const drawn = (selector: string) =>
  waitFor(() => {
    const found = document.querySelector<HTMLElement>(selector);
    if (!found) throw new Error(`${selector} is not drawn`);
    return found;
  });
const card = () => drawn(`.card[data-prop="${NAME}"]`);
const text = (el: HTMLElement, selector: string) => el.querySelector(selector)?.textContent;
const rows = (el: HTMLElement) => [...el.querySelectorAll('tr')].map((r) => [...r.children].map((c) => c.textContent).join(': '));

it.each([
  ['an access request through git', gitAccess(), 'Access request', 'Let Kaddie read nodes', ACCESS],
  ['an access request', apiAccess(), 'Access request', 'Let Kaddie read nodes', ACCESS],
  ['a repository request', repository(), 'Repository request', 'Register the repository shop', REPOSITORY],
])('%s is drawn as what it asks for', async (_, v, strip, head, table) => {
  show(v);
  const c = await card();
  expect([text(c, '.strip b'), text(c, 'h3'), rows(c)]).toEqual([strip, head, table]);
});

it('says where a registered repository is when only its deploy paths change', async () => {
  const { url, targetBranch, ...paths } = SHOP;
  const registered = { ...sreConfig('Enabled'), spec: { mode: 'Enabled', repositories: [{ name: 'shop', url, targetBranch }] } };
  show({ ...repository(), repository: { ...paths, action: 'Set' } }, { run: registered });
  const c = await card();
  await waitFor(() => expect(rows(c)).toEqual(REPOSITORY));
  expect(text(c, 'h3')).toBe('Set the deploy paths of shop');
});

const applied: Status = { execution: { phase: 'Executed', actedBy: 'sam', actedAt: new Date().toISOString(), results: [{ outcome: 'Succeeded' }] } };
const button = (c: HTMLElement, name: string) => within(c).queryByRole('button', { name });

it('offers no undo for a registration, which nothing in Kaddie removes', async () => {
  const { unmount } = show(apiAccess(applied));
  await waitFor(async () => expect(button(await card(), 'Ask Kaddie to undo')).toBeTruthy());
  unmount();

  show(repository(applied));
  const c = await card();
  await waitFor(() => expect(text(c, '.strip b')).toBe('Change applied'));
  expect([button(c, 'Ask Kaddie to undo'), button(c, 'Show on the Cluster page')]).toEqual([null, null]);
});

const approval = { phase: 'ReadyForPR', actedBy: 'sam', actedAt: new Date().toISOString() };
it.each([
  ['open', [PODS], { approval, pr: { state: 'Open', number: 7 } }],
  ['merged', [PODS], { approval, pr: { state: 'Merged', number: 7 } }],
])('a Git access request keeps its name once its pull request is %s', async (_, live, status) => {
  show(gitAccess(status), { live });
  expect(text(await drawn(`[data-pr="${NAME}"]`), 'h3')).toBe('Let Kaddie read nodes');
  const c = await card();
  expect(text(c, 'h3')).toBe('Let Kaddie read nodes');
  expect(rows(c)).toEqual(ACCESS);
});

it('names a merged change by its object once the live role no longer says what it added', async () => {
  show(gitAccess({ approval, pr: { state: 'Merged', number: 7 } }), { live: [PODS, NODES] });
  expect(text(await drawn(`[data-pr="${NAME}"]`), 'h3')).toBe('Change clusterroles kaddie-agent-read');
  expect(text(await card(), 'h3')).toBe('Change clusterroles kaddie-agent-read');
});

it.each([
  ['an access request', apiAccess, ACCESS],
  ['a repository request', repository, REPOSITORY],
])('says why the cluster refused %s, in the conversation and in the Feed', async (_, of, table) => {
  const { unmount } = show(of(failed));
  const c = await card();
  expect(text(c, '.strip b')).toBe('Change failed');
  expect(rows(c)).toEqual(table);
  expect(text(c, '.res1')).toBe(`Refused by the cluster: ${REFUSAL}`);
  unmount();

  show(of(failed), { path: '/cluster' });
  const inFeed = await drawn(`#feedpane .card[data-key="failed:${NAME}"]`);
  expect(text(inFeed, '.res1')).toBe(`Refused by the cluster: ${REFUSAL}`);
});

it.each([
  ['an access request', apiAccess],
  ['a repository request', repository],
])('says why the cluster would refuse %s before it is applied', async (_, of) => {
  show(of(), { dryRun: { ok: false, status: 403, reason: 'Denied', message: REFUSAL } });
  const c = await card();
  await waitFor(() => expect(text(c, '.check.fail')).toBe('Dry run failed. The cluster would refuse this change as it is written (403 Denied)'));
  expect(text(c, 'pre')).toBe(REFUSAL);
});
