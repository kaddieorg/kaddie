/* The rules of the Feed, over what the API returns. */
import { describe, expect, it } from 'vitest';

import type { WarningEvent } from '../api/events';
import type { ProposalView } from '../api/exec';
import type { TriggerItem } from '../api/k8s';
import type { SessionSummary, TriggerInstance } from '../api/types';
import { cutSteps } from '../sessions/change';
import type { LiveProposal } from '../api/k8s';
import { obj, summary } from '../test/harness';
import { cardSessions, faceOf, feedItems, feedView, inNamespaces, isShadowFiring, isWaiting, lastLook, openByNamespace, signalsOf, type FeedInput, type FeedItem, type Signal } from './feed';
import { feedMarks } from './cluster';
import { askText, brokenLine, lookedLine, times, warningHead } from './words';

const NOW = new Date(2026, 11, 26, 14, 20).getTime();
const ago = (minutes: number) => new Date(NOW - minutes * 60_000).toISOString();

const kindOf = (_apiVersion: string, resource: string) =>
  ({ deployments: 'Deployment', configmaps: 'ConfigMap', services: 'Service', namespaces: 'Namespace', clusterroles: 'ClusterRole' })[resource];

const patchImage = (namespace: string, name: string) => ({
  verb: 'patch',
  apiVersion: 'apps/v1',
  resource: 'deployments',
  namespace,
  name,
  patchType: 'strategic',
  body: JSON.stringify({ spec: { replicas: 3 } }),
});
const createMap = (namespace: string, name: string) => ({
  verb: 'create',
  apiVersion: 'v1',
  resource: 'configmaps',
  namespace,
  name: '',
  body: JSON.stringify({ kind: 'ConfigMap', metadata: { name } }),
});

interface ChangeOptions {
  session?: string;
  requests?: object[];
  created?: number;
  execution?: { phase?: string; actedAt?: number; results?: string[] };
  readType?: string;
  repository?: ProposalView['repository'];
}

function change(name: string, o: ChangeOptions = {}): ProposalView {
  const e = o.execution;
  return {
    proposal: {
      metadata: { name, uid: `uid-${name}`, creationTimestamp: ago(o.created ?? 10) },
      spec: {
        type: 'API',
        api: { requests: o.requests ?? [patchImage('payments', 'checkout')] },
        ...(o.session ? { sessionId: o.session } : {}),
      },
      ...(e
        ? {
            status: {
              execution: {
                ...(e.phase ? { phase: e.phase } : {}),
                actedBy: 'alice',
                actedAt: ago(e.actedAt ?? 5),
                results: (e.results ?? []).map((outcome, index) => ({ index, outcome })),
              },
            },
          }
        : {}),
    },
    static: [],
    renderFailed: false,
    highRisk: false,
    ...(o.readType ? { readType: { group: 'policy', resource: o.readType } } : {}),
    ...(o.repository ? { repository: o.repository } : {}),
  } as ProposalView;
}

type GitStatus = NonNullable<LiveProposal['status']>;

const rendered = (...requests: object[]): GitStatus => ({ render: { phase: 'Rendered', requests } });
const approved = (minutes = 5): GitStatus => ({ ...rendered(patchImage('edge', 'gateway')), approval: { phase: 'ReadyForPR', actedBy: 'alice', actedAt: ago(minutes) } });
const withPR = (state: string): GitStatus => ({ ...approved(), pr: { state, number: 7 } });
const notOpened = (minutes: number): GitStatus => ({ ...approved(minutes + 1), pushFailure: { reason: 'BaseTooOld', at: ago(minutes) } });

function gitChange(name: string, status: GitStatus = {}, o: ChangeOptions = {}): ProposalView {
  const view = change(name, o);
  const edits = [{ operation: 'Edit', path: 'charts/gateway/values.yaml', oldText: 'replicas: 2', newText: 'replicas: 3' }];
  return { ...view, proposal: { ...view.proposal, spec: { ...view.proposal.spec, type: 'Git', api: undefined, git: { repository: 'platform', edits } }, status } };
}

const warning = (name: string, o: { first?: number; last?: number; reason?: string; namespace?: string; count?: number } = {}): WarningEvent => ({
  owner: obj('Deployment', o.namespace ?? 'payments', name, 'apps'),
  involvedObject: obj('Pod', o.namespace ?? 'payments', `${name}-x1`),
  reason: o.reason ?? 'BackOff',
  message: 'Back-off restarting failed container',
  count: o.count ?? 31,
  firstTimestamp: ago(o.first ?? 30),
  lastTimestamp: ago(o.last ?? 2),
  reportingComponent: 'kubelet',
});

interface LookOptions {
  object?: string;
  namespace?: string;
  ended?: number;
  outcome?: 'Completed' | 'Failed';
  running?: boolean;
  trigger?: string;
}

/** A session that read the Deployment `object`, and finished a run `ended` minutes ago. */
function session(id: string, o: LookOptions = {}): SessionSummary {
  return summary({
    id,
    ...(o.trigger ? { source: 'Trigger', trigger: o.trigger } : {}),
    objects: [obj('Deployment', o.namespace ?? 'payments', o.object ?? 'checkout', 'apps')],
    ...(o.ended === undefined ? {} : { lastRun: { id: 'run_1', outcome: o.outcome ?? 'Completed', reason: 'Done', endedAt: ago(o.ended), summary: '' } }),
    ...(o.running ? { currentRun: { id: 'run_2', phase: 'Running' } } : {}),
  } as Partial<SessionSummary>);
}

const brokenTrigger = (name: string, reason = 'InvalidExpression'): TriggerItem => ({
  metadata: {
    name,
    creationTimestamp: ago(600),
    managedFields: [{ manager: 'kubectl', time: ago(120) }, { manager: 'controller', subresource: 'status', time: ago(1) }],
  },
  spec: {} as TriggerItem['spec'] & object,
  status: { conditions: [{ type: 'Valid', status: 'False', reason, message: 'ERROR: <input>:1:8' }] },
});

interface Given {
  proposals?: ProposalView[];
  events?: WarningEvent[];
  instances?: TriggerInstance[];
  sessions?: SessionSummary[];
  triggers?: TriggerItem[];
  fetched?: FeedInput['fetched'];
}

const items = (g: Given = {}): FeedItem[] =>
  feedItems({
    proposals: g.proposals ?? [],
    listed: g.sessions ?? [],
    fetched: g.fetched ?? (() => undefined),
    signals: signalsOf(g.events ?? [], g.instances ?? [], kindOf),
    triggers: g.triggers ?? [],
    kindOf,
    me: 'alice',
    expirySeconds: 3600,
    now: NOW,
  });

const keys = (list: readonly FeedItem[]) => list.map((i) => i.key);

describe('what has a card', () => {
  it('a change to review, an access request, a failed change, a warning and a trigger that cannot run, each with its own face', () => {
    const list = items({
      proposals: [
        change('open', { requests: [patchImage('storefront', 'web')] }),
        change('read', { readType: 'poddisruptionbudgets', requests: [] }),
        change('stopped', { execution: { phase: 'Failed' }, requests: [patchImage('data', 'kafka')] }),
        change('half', { execution: { phase: 'PartiallyExecuted' }, requests: [patchImage('data', 'redis')] }),
      ],
      events: [warning('api')],
      triggers: [brokenTrigger('node-not-ready')],
    });
    const faces = Object.fromEntries(list.map((i) => [i.key, [faceOf(i).label, faceOf(i).tone]]));
    expect(faces).toEqual({
      'review:open': ['Change to review', 'ask'],
      'access:read': ['Access request', 'ask'],
      'failed:stopped': ['Change failed', 'bad'],
      'failed:half': ['Change partly applied', 'bad'],
      'warning:payments/Deployment/api': ['Warning from Kubernetes', 'warn'],
      'broken:node-not-ready': ['Trigger not working', 'alarm'],
    });
  });

  it('a change that is applied, dismissed or expired, and a session have none', () => {
    const list = items({
      proposals: [
        change('applied', { execution: { phase: 'Executed' } }),
        change('dismissed', { execution: { phase: 'Dismissed' } }),
        change('expired', { created: 120 }),
      ],
      sessions: [session('ses_1', { ended: 5 })],
    });
    expect(list).toEqual([]);
  });

  it('a change that stopped before a step, and so has no phase, is still to review', () => {
    expect(keys(items({ proposals: [change('paused', { execution: { results: ['Succeeded'] } })] }))).toEqual(['review:paused']);
  });

  it('a failed change leaves once its session has drafted a newer one', () => {
    const list = items({
      proposals: [change('first', { session: 'ses_1', created: 30, execution: { phase: 'Failed', actedAt: 20 } }), change('second', { session: 'ses_1', created: 5 })],
    });
    expect(keys(list)).toEqual(['review:second']);
  });
});

describe('a change that goes through a pull request', () => {
  const REVIEW = 'Change to review';
  it.each<[string, ProposalView, [string, string, boolean] | null]>([
    ['not rendered yet', gitChange('g'), ['review:g', REVIEW, true]],
    ['in review', gitChange('g', rendered(patchImage('edge', 'gateway'))), ['review:g', REVIEW, true]],
    ['in review, asking for read access', gitChange('g', rendered(patchImage('', 'read')), { readType: 'nodes' }), ['access:g', 'Access request', true]],
    ['approved, no pull request yet', gitChange('g', approved()), null],
    ['pull request not opened', gitChange('g', notOpened(4)), ['failed:g', 'Pull request not opened', false]],
    ['pull request open, long after it would have expired', gitChange('g', withPR('Open'), { created: 6000 }), ['pr:g', 'Pull request open', true]],
    ['merged', gitChange('g', withPR('Merged')), null],
    ['closed', gitChange('g', withPR('Closed')), null],
    ['dismissed', gitChange('g', { approval: { phase: 'Dismissed', actedBy: 'alice' } }), null],
    ['expired', gitChange('g', rendered(), { created: 120 }), null],
  ])('%s', (_name, view, card) => {
    const list = items({ proposals: [view] });
    expect(list.map((i) => [i.key, faceOf(i).label, isWaiting(i)])).toEqual(card ? [card] : []);
    expect(feedView(list, [], 'changes', NOW).counts).toEqual({ all: list.length, changes: list.length, warnings: 0 });
  });

  it('that was not opened leaves once its session has drafted a newer change', () => {
    const failed = gitChange('first', notOpened(20), { session: 'ses_1', created: 30 });
    const newer = (created: number, session: string) => keys(items({ proposals: [failed, gitChange('second', {}, { session, created })] }));
    expect(newer(5, 'ses_1')).toEqual(['review:second']);
    expect(newer(25, 'ses_1')).toContain('failed:first');
    expect(newer(5, 'ses_2')).toContain('failed:first');
  });

  it('is about the namespaces and objects of its rendered requests, and marks what it would create', () => {
    const view = gitChange('g', rendered(patchImage('edge', 'gateway'), createMap('data', 'limits')));
    const [item] = items({ proposals: [view] });
    expect(item).toMatchObject({ spaces: ['edge', 'data'], marks: [{ name: 'gateway' }], creates: [{ name: 'limits' }] });
    expect(openByNamespace([view, gitChange('open', withPR('Open')), gitChange('merged', withPR('Merged'))], 3600, NOW)).toEqual({ edge: 2, data: 1 });
  });

  it('covers a warning its session looked at, also while its pull request is being opened', () => {
    const given = (status: GitStatus) => ({
      events: [warning('checkout', { first: 40, last: 1 })],
      proposals: [gitChange('g', status, { session: 'ses_1' })],
      sessions: [session('ses_1', { ended: 20 })],
    });
    expect(items(given(approved()))).toEqual([]);
    expect(items(given(withPR('Open')))).toMatchObject([{ key: 'pr:g', warned: { reason: 'BackOff' } }]);
    expect(keys(items(given(withPR('Closed'))))).toEqual(['warning:payments/Deployment/checkout']);
  });
});

describe('the numbers in the namespace picker', () => {
  it('are the waiting cards about each namespace, of changes applied directly and through a pull request', () => {
    const proposals = [
      change('api'),
      change('two', { requests: [patchImage('payments', 'web'), patchImage('payments', 'api'), patchImage('data', 'kafka')] }),
      change('repository', { requests: [patchImage('', 'default')], repository: { action: 'Set', name: 'platform', deployPaths: [] } }),
      change('failed', { execution: { phase: 'Failed' } }),
      change('applied', { execution: { phase: 'Executed' } }),
      gitChange('rendering'),
      gitChange('review', rendered(patchImage('payments', 'web'), createMap('data', 'limits'))),
      gitChange('opening', approved()),
      gitChange('not-opened', notOpened(4)),
      gitChange('open', withPR('Open')),
      gitChange('merged', withPR('Merged')),
    ];
    const waiting = items({ proposals }).filter(isWaiting);
    const cards = (namespace: string) => waiting.filter((i) => i.spaces.includes(namespace)).length;
    expect(openByNamespace(proposals, 3600, NOW)).toEqual({ payments: cards('payments'), data: cards('data'), edge: cards('edge') });
    expect([cards('payments'), cards('data'), cards('edge')]).toEqual([3, 2, 1]);
  });
});

describe('groups and order', () => {
  const list = items({
    proposals: [
      change('old-ask', { created: 50, requests: [patchImage('storefront', 'web')] }),
      change('read', { created: 3, readType: 'poddisruptionbudgets', requests: [] }),
      change('yesterday', { created: 24 * 60, execution: { phase: 'Failed', actedAt: 24 * 60 } }),
    ],
    events: [warning('api', { last: 2 }), warning('cron', { last: 3 * 24 * 60 })],
    triggers: [brokenTrigger('node-not-ready')],
  });
  const view = feedView(list, [], 'all', NOW);

  it('open changes and access requests wait for you, newest first, whatever their age', () => {
    expect(keys(view.waiting)).toEqual(['access:read', 'review:old-ask']);
  });

  it('everything else is newest first and split by the day of its own time', () => {
    expect(view.days.map((d) => [d.day, keys(d.items)])).toEqual([
      ['Today', ['warning:payments/Deployment/api', 'broken:node-not-ready']],
      ['Yesterday', ['failed:yesterday']],
      ['Earlier', ['warning:payments/Deployment/cron']],
    ]);
  });

  it('a warning is never in the waiting group', () => {
    expect(view.waiting.some((i) => i.kind === 'warning' || i.kind === 'broken')).toBe(false);
  });

  it('a trigger is dated by the last edit of its spec, not of its status', () => {
    expect(list.find((i) => i.kind === 'broken')?.at).toBe(Date.parse(ago(120)));
  });

  it('the tabs split by type, and their numbers are what each holds', () => {
    expect(view.counts).toEqual({ all: 6, changes: 3, warnings: 3 });
    const changes = feedView(list, [], 'changes', NOW);
    expect(keys([...changes.waiting, ...changes.days.flatMap((d) => d.items)])).toEqual(['access:read', 'review:old-ask', 'failed:yesterday']);
    expect(feedView(list, [], 'warnings', NOW).waiting).toEqual([]);
  });
});

describe('the namespace choice', () => {
  const proposals = [
    change('pay', { requests: [patchImage('payments', 'checkout'), patchImage('payments', 'fraud')] }),
    change('two', { created: 20, requests: [patchImage('storefront', 'web'), patchImage('data', 'kafka')] }),
    change('cluster', { created: 30, readType: 'poddisruptionbudgets', requests: [{ ...patchImage('', 'kaddie-read'), resource: 'clusterroles' }] }),
  ];
  const list = items({ proposals, events: [warning('api', { namespace: 'storefront' })], triggers: [brokenTrigger('node-not-ready')] });

  it('keeps the cards of the picked namespaces and the cards that have no namespace', () => {
    const view = feedView(list, ['payments'], 'all', NOW);
    expect(keys([...view.waiting, ...view.days.flatMap((d) => d.items)])).toEqual(['review:pay', 'access:cluster', 'broken:node-not-ready']);
  });

  it('counts every tab under the choice', () => {
    expect(feedView(list, ['payments'], 'all', NOW).counts).toEqual({ all: 3, changes: 2, warnings: 1 });
  });

  it('keeps a change that touches any of the picked namespaces', () => {
    expect(list.filter((i) => inNamespaces(i, ['data'])).map((i) => i.key)).toContain('review:two');
  });

  it('says what it is narrowed to: up to three by name, more by number', () => {
    expect(feedView(list, ['payments'], 'all', NOW).scope).toEqual({ names: ['payments'], nowhere: true });
    expect(feedView(list, ['a', 'b', 'c'], 'all', NOW).scope).toMatchObject({ names: ['a', 'b', 'c'] });
    expect(feedView(list, ['a', 'b', 'c', 'payments'], 'all', NOW).scope).toEqual({ count: '4 namespaces', nowhere: true });
    expect(feedView(list, [], 'all', NOW).scope).toBeNull();
  });

  it('the last line says the list is complete, or that there is nothing', () => {
    expect(feedView(list, [], 'all', NOW).end).toBe('That’s everything you can act on.');
    expect(feedView(list, ['payments'], 'all', NOW).end).toBe('That’s everything you can act on in those namespaces.');
    expect(feedView([], [], 'all', NOW).end).toBe('There’s nothing to act on.');
    expect(feedView([], ['edge'], 'all', NOW).end).toBe('There’s nothing to act on in those namespaces.');
  });

  it('the picker numbers count the open changes that touch each namespace, once each', () => {
    const closed = change('done', { execution: { phase: 'Executed' }, requests: [patchImage('monitoring', 'x')] });
    expect(openByNamespace([...proposals, closed], 3600, NOW)).toEqual({ payments: 1, storefront: 1, data: 1 });
  });
});

describe('a warning and what covers it', () => {
  const events = [warning('checkout', { first: 40, last: 10 })];
  const WARN = 'warning:payments/Deployment/checkout';

  it('is not on its own card while an open change from a session that looked at it is, which says so in a line', () => {
    const list = items({ events, proposals: [change('limit', { session: 'ses_1' })], sessions: [session('ses_1', { ended: 20 })] });
    expect(keys(list)).toEqual(['review:limit']);
    expect(list[0]).toMatchObject({ warned: { source: 'kubernetes', reason: 'BackOff', count: 31 } });
    expect(list[0]!.marks.map((m) => `${m.kind}/${m.name}`)).toContain('Pod/checkout-x1');
  });

  it('leaves once Kaddie has investigated it, until Kubernetes reports it again', () => {
    expect(items({ events, sessions: [session('ses_1', { ended: 5 })] })).toEqual([]);
    const again = items({ events: [warning('checkout', { first: 40, last: 1 })], sessions: [session('ses_1', { ended: 5 })] });
    expect(keys(again)).toEqual([WARN]);
    expect(again[0]).toMatchObject({ looked: { session: 'ses_1', completed: true } });
  });

  it('is off the Feed while a run that looked at it is under way', () => {
    expect(items({ events, sessions: [session('ses_1', { running: true })] })).toEqual([]);
  });

  it('stays when the run that looked did not finish', () => {
    const list = items({ events, sessions: [session('ses_1', { ended: 5, outcome: 'Failed' })] });
    expect(keys(list)).toEqual([WARN]);
    expect(list[0]).toMatchObject({ looked: { completed: false } });
  });

  it('stays when the run that looked ended before the warning began', () => {
    const list = items({ events, sessions: [session('ses_1', { ended: 60 })] });
    expect(keys(list)).toEqual([WARN]);
    expect(list[0]).toMatchObject({ looked: null });
  });

  it('comes back after the change is applied only if it is seen after that', () => {
    const applied = change('limit', { session: 'ses_1', execution: { phase: 'Executed', actedAt: 5 } });
    const sessions = [session('ses_1', { ended: 20 })];
    expect(items({ events, proposals: [applied], sessions })).toEqual([]);
    const after = [warning('checkout', { first: 40, last: 1 })];
    expect(keys(items({ events: after, proposals: [applied], sessions }))).toEqual([WARN]);
  });

  it('has no covering change once it is dismissed and the warning is seen again', () => {
    const dismissed = change('limit', { session: 'ses_1', execution: { phase: 'Dismissed', actedAt: 15 } });
    expect(keys(items({ events, proposals: [dismissed], sessions: [session('ses_1', { ended: 20 })] }))).toEqual([WARN]);
  });

  it('is covered through a session outside the pages of the list, read on its own', () => {
    const proposals = [change('limit', { session: 'ses_old' })];
    const list = items({ events, proposals, fetched: (id) => (id === 'ses_old' ? session('ses_old', { ended: 20 }) : undefined) });
    expect(keys(list)).toEqual(['review:limit']);
  });

  it('takes the newest session that finished a run as the last look', () => {
    const [w] = signalsOf(events, [], kindOf) as [Signal];
    expect(lastLook([session('ses_1', { ended: 30 }), session('ses_2', { ended: 8 }), session('ses_3', { running: true })], w)).toMatchObject({ session: 'ses_2' });
    expect(lastLook([session('ses_1', { ended: 8, object: 'other' })], w)).toBeNull();
  });
});

describe('a trigger in shadow mode', () => {
  const instance = (over: Partial<TriggerInstance> = {}): TriggerInstance => ({
    id: 'i1',
    trigger: 'certificate-not-ready',
    mode: 'Shadow',
    source: 'watch',
    subject: { apiVersion: 'apps/v1', resource: 'deployments', namespace: 'payments', name: 'checkout' },
    currentlyFiring: true,
    lastFired: ago(4),
    countFired: 1,
    ...over,
  });

  it('that matches an object right now makes a card that says it is in shadow mode', () => {
    const list = items({ instances: [instance()] });
    expect(keys(list)).toEqual(['warning:certificate-not-ready:payments/Deployment/checkout']);
    expect(faceOf(list[0]!)).toEqual({ label: 'Trigger fired in shadow mode', icon: 'eye', tone: 'info' });
    expect(list[0]!.head).toBe('checkout matched certificate-not-ready');
  });

  it('that has stopped matching, or matches no object, makes none', () => {
    expect(items({ instances: [instance({ currentlyFiring: false }), instance({ subject: 'nightly' }), instance({ subject: null as never })] })).toEqual([]);
  });

  it('is the only kind whose instances are read, and only while something matches', () => {
    const t = (mode: string, firingInstances: number) => ({ metadata: { name: 't' }, spec: { mode }, status: { firingInstances } }) as unknown as TriggerItem;
    expect([t('Shadow', 1), t('Shadow', 0), t('Active', 3)].map(isShadowFiring)).toEqual([true, false, false]);
  });
});

describe('a change card', () => {
  it('rings the objects it changes, not the ones it would still create', () => {
    const [open] = items({ proposals: [change('mixed', { requests: [patchImage('payments', 'checkout'), createMap('payments', 'limits')] })] });
    expect(open!.marks.map((m) => m.name)).toEqual(['checkout']);
    const [half] = items({
      proposals: [change('mixed', { requests: [createMap('payments', 'limits'), patchImage('payments', 'checkout')], execution: { phase: 'PartiallyExecuted', results: ['Succeeded', 'Failed'] } })],
    });
    expect(half!.marks.map((m) => m.name)).toEqual(['limits', 'checkout']);
  });

  it('marks the proposed card of an object it would create', () => {
    const list = items({ proposals: [change('add', { requests: [createMap('payments', 'limits')] })] });
    expect(list[0]!.marks).toEqual([]);
    const marks = feedMarks(list, [], null).byObject.get('/ConfigMap/payments/limits' as never);
    expect(marks?.map((m) => m.button)).toEqual([{ words: 'Review the change', to: 'change' }]);
  });

  it('says who it came from: a trigger, you, or nobody it can name', () => {
    const origin = (sessions: SessionSummary[], fetched?: FeedInput['fetched']) => {
      const [c] = items({ proposals: [change('c', { session: 'ses_1' })], sessions, ...(fetched ? { fetched } : {}) });
      return c && 'origin' in c ? c.origin : null;
    };
    expect(origin([session('ses_1', { trigger: 'pod-restarts' })])).toEqual({ from: 'trigger', trigger: 'pod-restarts' });
    expect(origin([summary({ id: 'ses_1', requestedBy: 'alice', title: 'Give kafka more room' })])).toEqual({ from: 'person', who: 'You', title: 'Give kafka more room' });
    expect(origin([], () => null)).toEqual({ from: 'unknown' });
    expect(origin([])).toEqual({ from: 'reading' });
  });

  it('asks for the sessions of the changes that have a card, and no others', () => {
    const proposals = [change('a', { session: 'ses_a' }), change('b', { session: 'ses_b', execution: { phase: 'Executed' } }), gitChange('c', withPR('Open'), { session: 'ses_c' }), gitChange('d', withPR('Merged'), { session: 'ses_d' })];
    expect(cardSessions(proposals, 3600, NOW)).toEqual(['ses_a', 'ses_c']);
  });

  it('cuts a list of more than seven to six and a button', () => {
    expect(cutSteps(7, false)).toEqual({ shown: 7, toggle: null });
    expect(cutSteps(8, false)).toEqual({ shown: 6, toggle: 'Show all 8 steps' });
    expect(cutSteps(13, true)).toEqual({ shown: 13, toggle: 'Show the first 6 steps' });
  });
});

describe('the words made from fields', () => {
  const signal = (reason: string) => signalsOf([warning('orders-api', { reason })], [], kindOf)[0]!;

  it('turns a common reason into words and leaves another as it is', () => {
    expect(warningHead(signal('Unhealthy'))).toBe('Health check failing on orders-api');
    expect(warningHead(signal('BackOff'))).toBe('A container keeps failing in orders-api');
    expect(warningHead(signal('ProvisioningFailed'))).toBe('No volume can be made for orders-api');
    expect(warningHead(signal('OOMKilling'))).toBe('OOMKilling on orders-api');
  });

  it('says when Kaddie last looked, and whether it finished', () => {
    expect(lookedLine(null, NOW)).toBe('Kaddie hasn’t looked at this since it began.');
    expect(lookedLine({ session: 's', endedAt: Date.parse(ago(40)), completed: true }, NOW)).toBe('Kaddie last looked at this 40 min ago.');
    expect(lookedLine({ session: 's', endedAt: Date.parse(ago(40)), completed: false }, NOW)).toBe('Kaddie started looking at this 40 min ago but didn’t finish.');
  });

  it('says why a trigger cannot run', () => {
    expect(brokenLine('InvalidExpression')).toBe('Its condition has a mistake in it. It won’t match anything until someone fixes it.');
    expect(brokenLine('Unreadable')).toBe('Kaddie isn’t allowed to read what it watches. It won’t match anything until someone fixes it.');
    expect(brokenLine('Other')).toBe('Its settings aren’t valid. It won’t match anything until someone fixes it.');
  });

  it('writes the message the agent expects, word for word', () => {
    const [w] = items({ events: [warning('api')] });
    const [again] = items({ events: [warning('api', { first: 40, last: 1 })], sessions: [session('ses_1', { object: 'api', ended: 5 })] });
    const [broken] = items({ triggers: [brokenTrigger('node-not-ready')] });
    expect([w, again, broken].map((i) => (i!.kind === 'warning' || i!.kind === 'broken' ? askText(i!) : ''))).toEqual([
      'Investigate Deployment payments/api: ',
      'Investigate Deployment payments/api again: ',
      'Fix the trigger node-not-ready: ',
    ]);
  });

  it('counts in the singular and the plural', () => {
    expect([times(1), times(31)]).toEqual(['1 time', '31 times']);
  });
});

describe('what the Cluster page is given', () => {
  const list = items({
    proposals: [change('limit', { created: 1 }), change('read', { readType: 'poddisruptionbudgets', requests: [] })],
    events: [warning('checkout', { last: 2 }), warning('api', { namespace: 'storefront', last: 3 })],
  });

  it('for each object, the items that name it, with where their button leads', () => {
    const marks = feedMarks(list, [], null).byObject.get('apps/Deployment/payments/checkout' as never);
    expect(marks?.map((m) => [m.label, m.button])).toEqual([
      ['Change to review', { words: 'Review the change', to: 'change' }],
      ['Warning from Kubernetes', { words: 'Open in Feed', to: 'card' }],
    ]);
  });

  it('rings what the picked card names, and nothing when none is picked or the namespace choice hides it', () => {
    expect(feedMarks(list, [], null).picked.size).toBe(0);
    expect(feedMarks(list, [], 'review:limit').picked.size).toBe(1);
    expect(feedMarks(list, ['storefront'], 'review:limit').picked.size).toBe(0);
  });
});
