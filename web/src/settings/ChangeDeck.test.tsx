import { waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { ProposalView, RepositoryRequest } from '../api/exec';
import { AGENT_READ_ROLE_PATH, type LiveProposal } from '../api/k8s';
import type { SettingsPage } from '../routes';
import { defaultBackend, renderApp } from '../test/harness';

type Status = NonNullable<LiveProposal['status']>;

const NAME = 'change';
const HOUR = 60 * 60 * 1000;
const ago = (ms: number) => new Date(Date.now() - ms).toISOString();

const patch = (apiVersion: string, resource: string, name: string, body: object, namespace = '') => ({
  verb: 'patch',
  apiVersion,
  resource,
  namespace,
  name,
  patchType: 'application/merge-patch+json',
  body: JSON.stringify(body),
});
const config = (spec: object) => patch('kaddie.org/v1alpha1', 'sreconfigs', 'default', { spec });
const configMap = (name: string) => patch('v1', 'configmaps', name, { data: { 'config.yaml': 'a: 1' } }, 'kaddie-system');
const rule = (resource: string) => ({ apiGroups: [''], resources: [resource], verbs: ['get', 'list', 'watch'] });
const role = (...resources: string[]) => patch('rbac.authorization.k8s.io/v1', 'clusterroles', 'kaddie-agent-read', { rules: resources.map(rule) });

const PAUSE = config({ mode: 'ExecutionPaused', reason: 'Audit', changedBy: 'sam' });
const SHOP = { name: 'shop', url: 'https://git.example.com/shop.git', targetBranch: 'main', deployPaths: [] };

const view = (spec: LiveProposal['spec'], status: Status, over: Partial<ProposalView> = {}): ProposalView => ({
  proposal: { metadata: { name: NAME, uid: 'uid-c', resourceVersion: '1', creationTimestamp: ago(HOUR) }, spec: { sessionId: 'ses_1', ...spec }, status },
  static: [],
  renderFailed: false,
  highRisk: false,
  ...over,
});
const git = (requests: object[], status: Status = {}, edits: object[] = [{ operation: 'Edit', path: 'values.yaml', oldText: 'a: 1', newText: 'a: 2' }]) =>
  view({ type: 'Git', git: { repository: 'platform', edits } }, { ...(requests.length ? { render: { phase: 'Rendered', requests } } : {}), ...status });

function open(page: SettingsPage, change: ProposalView, { synced = false, live = ['pods'] } = {}) {
  const requests = (change.proposal.status?.render?.requests ?? []).map((_, index) => ({ index, diff: [], findings: [], live: { state: 'AsExpected', noEffect: synced, liveOnly: [] } }));
  const kind = (name: string, kind: string) => ({ name, kind, namespaced: true, verbs: ['get', 'list', 'watch'] });
  const backend = defaultBackend()
    .on('GET', '/api/proposals', { items: [change] })
    .on('POST', `/api/proposals/${NAME}/preview`, { name: NAME, canAct: [], reasons: [], requests: [], git: { render: change.proposal.status?.render, requests, liveDiffers: 0, canDismiss: [] } })
    .on('GET', AGENT_READ_ROLE_PATH, { metadata: { name: 'kaddie-agent-read' }, rules: live.map(rule) })
    .on('GET', '/api/k8s/apis/kaddie.org/v1alpha1/sretriggers', { items: [] })
    .on('GET', '/api/k8s/api/v1', { groupVersion: 'v1', resources: [kind('pods', 'Pod'), kind('nodes', 'Node')] })
    .on('GET', '/api/k8s/apis', { groups: [] });
  const app = renderApp({ path: `/settings/${page}`, backend });
  // What the deck is worked out from has been read, whether or not it then draws a card.
  const settled = async () => {
    const { proposals, config, kinds } = app.services.data;
    await waitFor(() => expect([proposals, config, kinds].every((r) => r.get().value !== undefined)).toBe(true));
    if (synced) await waitFor(() => expect(backend.callsTo('POST', /\/preview$/).length).toBeGreaterThan(0));
    await new Promise((done) => setTimeout(done, 20));
  };
  return { ...app, settled };
}

const words = (selector: string) => document.querySelector(selector)?.textContent ?? null;
const card = () => (document.querySelector('.pane .prop') ? [words('.pane .prop .tag'), words('.pane .prop b'), words('.pane .prop > .btn')] : null);

const PAGES: SettingsPage[] = ['general', 'triggers', 'scope', 'repos', 'tools', 'limits', 'system'];
const editing = (oldText: string, newText: string) => [{ operation: 'Edit', path: 'kaddie.yaml', oldText, newText }];

describe('the page a Git change is shown on', () => {
  it.each<[string, SettingsPage, string, ProposalView]>([
    ['the run state', 'general', 'Pause changes', git([PAUSE])],
    ['automatic sessions', 'triggers', 'Pause automatic sessions', git([config({ triggersPaused: true })])],
    ['a trigger', 'triggers', 'Change the mode of pods', git([patch('kaddie.org/v1alpha1', 'sretriggers', 'pods', { spec: { mode: 'Active' } })])],
    ['a type to read', 'scope', 'Let Kaddie read nodes', git([role('pods', 'nodes')])],
    ['the registered repositories', 'repos', 'Change sreconfigs default', git([config({ repositories: [SHOP] })])],
    ['a tool source', 'tools', 'Change configmaps kaddie-tools', git([configMap('kaddie-tools')])],
    ['a limit', 'limits', 'Change configmaps kaddie-agent', git([configMap('kaddie-agent')])],
    ['the run state, not rendered yet', 'general', 'Edit kaddie.yaml', git([], {}, editing('  mode: Enabled\n  changedBy: a', '  mode: Halted\n  changedBy: b'))],
    ['the repositories, not rendered yet', 'repos', 'Edit kaddie.yaml', git([], {}, editing('  repositories: []', '  repositories:\n  - name: shop\n    targetBranch: main'))],
  ])('%s', async (_, page, head, change) => {
    for (const other of PAGES) {
      const { settled, unmount } = open(other, change);
      await settled();
      if (other === page) await waitFor(() => expect(card()).toEqual(['Change to review', head, 'Review change']));
      else expect([other, card()]).toEqual([other, null]);
      unmount();
    }
  });
});

const approval = { phase: 'ReadyForPR', actedBy: 'sam', actedAt: ago(7 * 24 * HOUR) };
const pr = (state: string, mergedAt = ago(HOUR)) => ({ approval, pr: { state, number: 7, ...(state === 'Merged' ? { mergedAt } : {}) } });

describe('how long a Git change is shown', () => {
  it.each<[string, Status, string | null, string?, boolean?]>([
    ['being opened as a pull request', { approval }, 'Opening pull request', 'prop'],
    ['open as a pull request', pr('Open'), 'Pull request open', 'prop waiting'],
    ['merged and not synced', pr('Merged'), 'Merged, rolling out', 'prop landing'],
    ['merged and live', pr('Merged'), null, '', true],
    ['merged long ago', pr('Merged', ago(48 * HOUR)), null],
    ['not opened', { approval, pushFailure: { reason: 'BaseTooOld' } }, null],
    ['closed', pr('Closed'), null],
    ['dismissed', { approval: { ...approval, phase: 'Dismissed' } }, null],
  ])('%s', async (_, status, tag, look, synced = false) => {
    const { settled } = open('general', git([PAUSE], status), { synced });
    if (tag === null) {
      await settled();
      return expect(card()).toBeNull();
    }
    await waitFor(() => expect(card()).toEqual([tag, 'Pause changes', 'Open change']));
    expect(document.querySelector('.pane .prop')!.className).toBe(look);
  });
});

it.each<[string, SettingsPage, ProposalView, string]>([
  [
    'a repository request',
    'repos',
    view(
      { type: 'Api', api: { requests: [{ ...config({}), patchType: 'application/json-patch+json', body: JSON.stringify([{ op: 'add', path: '/spec/repositories/-', value: SHOP }]) }] } },
      {},
      { repository: { action: 'Add', ...SHOP } satisfies RepositoryRequest },
    ),
    'Register the repository shop',
  ],
  ['the run state', 'general', view({ type: 'Api', api: { requests: [PAUSE] } }, {}), 'Pause changes'],
])('shows a change that Kaddie applies in the cluster on its page: %s', async (_, page, change, head) => {
  open(page, change);
  await waitFor(() => expect(card()).toEqual(['Change to review', head, 'Review change']));
});

describe('the row of a type with a Git change', () => {
  const button = (kind: string) => {
    const row = [...document.querySelectorAll('.kinds > li')].find((li) => li.querySelector('b')?.textContent === kind);
    return row?.querySelector('.act')?.textContent;
  };

  it.each<[string, object, Status, string[], Record<string, string>]>([
    ['in review', role('pods', 'nodes'), {}, ['pods'], { Node: 'Review change', Pod: 'Remove access' }],
    ['open as a pull request', role('pods', 'nodes'), pr('Open'), ['pods'], { Node: 'Open change', Pod: 'Remove access' }],
    ['merged and not synced', role('pods', 'nodes'), pr('Merged'), ['pods'], { Node: 'Open change', Pod: 'Remove access' }],
    ['closed', role('pods', 'nodes'), pr('Closed'), ['pods'], { Node: 'Grant access', Pod: 'Remove access' }],
    ['in review, to stop reading it', role('pods'), {}, ['pods', 'nodes'], { Node: 'Review change', Pod: 'Remove access' }],
  ])('leads to the change while it is %s', async (_, request, status, live, want) => {
    open('scope', git([request], status), { live });
    await waitFor(() => expect({ Node: button('Node'), Pod: button('Pod') }).toEqual(want));
  });

  it('names a change that stops Kaddie reading a type', async () => {
    open('scope', git([role('pods')]), { live: ['pods', 'nodes'] });
    await waitFor(() => expect(card()?.[1]).toBe('Stop Kaddie reading nodes'));
  });
});
