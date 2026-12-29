import { describe, expect, it } from 'vitest';

import type { DryRun, Preview, ProposalView } from '../api/exec';
import type { LiveProposal } from '../api/k8s';
import {
  afterExecute,
  changeBlock,
  changeSummary,
  headline,
  isOpenChange,
  kindLookup,
  stepsOf,
  type ChangeBlock,
  type ChangeInput,
  type ClosedBlock,
  type OpenBlock,
} from './change';
import { addedReadType } from './changeWords';
import { fieldTable } from './fields';

/* Sample changes in the shapes of GET /api/proposals/{name} and its preview. */

const NOW = new Date(2026, 11, 26, 14, 20).getTime();
const at = (minutesAgo: number) => new Date(NOW - minutesAgo * 60_000).toISOString();

const KINDS: [string, string, string][] = [
  ['', 'configmaps', 'ConfigMap'],
  ['', 'namespaces', 'Namespace'],
  ['', 'persistentvolumeclaims', 'PersistentVolumeClaim'],
  ['', 'resourcequotas', 'ResourceQuota'],
  ['', 'services', 'Service'],
  ['apps', 'deployments', 'Deployment'],
  ['apps', 'statefulsets', 'StatefulSet'],
  ['cert-manager.io', 'certificates', 'Certificate'],
  ['policy', 'poddisruptionbudgets', 'PodDisruptionBudget'],
];
const kindOf = kindLookup(KINDS.map(([group, resource, kind]) => ({ group, resource, kind })));

type Value = string | number | boolean;

/** A body that sets each path, with `list[name]` an element of that name and `list[0]` one at that place. */
function bodyOf(rows: [string, Value][]): Record<string, unknown> {
  const body: Record<string, unknown> = {};
  for (const [path, v] of rows) {
    let node: Record<string, unknown> = body;
    const parts = path.match(/\["[^"]*"\]|\[[^\]]*\]|[^.[\]]+/g) ?? [];
    parts.forEach((part, i) => {
      const last = i === parts.length - 1;
      const next = parts[i + 1];
      const child = () => (next?.startsWith('[') && !next.startsWith('["') ? [] : {});
      if (part.startsWith('["')) part = part.slice(2, -2);
      if (part.startsWith('[')) {
        const key = part.slice(1, -1);
        const list = node as unknown as Record<string, unknown>[];
        let el: Record<string, unknown> | undefined = /^\d+$/.test(key) ? list[Number(key)] : list.find((e) => e.name === key);
        if (!el) {
          el = /^\d+$/.test(key) ? {} : { name: key };
          list.push(el);
        }
        node = el;
      } else if (last) node[part] = v;
      else node = (node[part] ??= child()) as Record<string, unknown>;
    });
  }
  return body;
}

const APPS: Record<string, string> = {
  deployments: 'apps/v1',
  statefulsets: 'apps/v1',
  certificates: 'cert-manager.io/v1',
  poddisruptionbudgets: 'policy/v1',
};

function req(verb: 'create' | 'patch' | 'delete', resource: string, namespace: string, name: string, rows: [string, Value][] = []) {
  const apiVersion = APPS[resource] ?? 'v1';
  const body = verb === 'delete' ? '' : JSON.stringify(verb === 'create' ? { apiVersion, metadata: { name, namespace }, ...bodyOf(rows) } : bodyOf(rows));
  return { verb, apiVersion, resource, namespace, name, body, ...(verb === 'patch' ? { patchType: 'application/strategic-merge-patch+json' } : {}) };
}

interface Over {
  age?: number;
  session?: string;
  why?: string;
  status?: LiveProposal['status'];
  highRisk?: string;
}

function view(name: string, requests: ReturnType<typeof req>[], over: Over = {}): ProposalView {
  const findings = over.highRisk ? [{ reason: 'WorkloadField', request: 0, explanation: over.highRisk }] : [];
  return {
    proposal: {
      metadata: { name, uid: `uid-${name}`, resourceVersion: '1', creationTimestamp: at(over.age ?? 6) },
      spec: { type: 'Api', api: { requests }, justification: over.why ?? 'why', sessionId: over.session ?? 'ses_1' },
      ...(over.status ? { status: over.status } : {}),
    },
    static: findings,
    renderFailed: false,
    highRisk: findings.length > 0,
  };
}

const OK: DryRun = { ok: true, status: 200 };
const refused = (status: number, reason: string, message: string): DryRun => ({ ok: false, status, reason, message, ...(status === 403 ? { forbidden: true } : {}) });

function preview(dryRuns: DryRun[], over: Partial<Preview> = {}): Preview {
  return {
    name: 'p',
    uid: 'u',
    resourceVersion: '1',
    canAct: [],
    static: [],
    highRisk: false,
    reasons: [],
    previewHash: 'h',
    requests: dryRuns.map((dryRun, index) => ({ index, resolved: true, dryRun, diff: [], findings: [], likelyToFail: false })),
    ...over,
  };
}

const allOk = (n: number) => preview(Array.from({ length: n }, () => OK));

function input(v: ProposalView, over: Partial<ChangeInput> = {}): ChangeInput {
  return {
    name: v.proposal.metadata.name,
    view: v,
    preview: null,
    ran: null,
    live: () => ({ state: 'absent' }),
    kindOf,
    siblings: [],
    me: 'alex',
    expirySeconds: 0,
    now: NOW,
    ...over,
  };
}

const open = (b: ChangeBlock): OpenBlock => {
  if (b.state !== 'open') throw new Error(`the change is ${b.state}`);
  return b;
};
const closed = (b: ChangeBlock): ClosedBlock => {
  if (b.state !== 'closed') throw new Error(`the change is ${b.state}`);
  return b;
};

const ran = (status: { phase?: string; actedBy?: string; results: [('Succeeded' | 'Failed' | 'Skipped'), string?][] }, age = 1): LiveProposal['status'] => ({
  execution: {
    ...(status.phase ? { phase: status.phase } : {}),
    actedBy: status.actedBy ?? 'alex',
    actedAt: at(age),
    results: status.results.map(([outcome, message], index) => ({ index, outcome, ...(message ? { message } : {}) })),
  },
});

const MEMORY = 'spec.template.spec.containers[checkout].resources.limits.memory';
const checkout = view('checkout-memory', [req('patch', 'deployments', 'payments', 'checkout', [[MEMORY, '768Mi']])]);
const liveCheckout = () => ({ state: 'read' as const, object: bodyOf([[MEMORY, '512Mi']]) });

/* sessions: the change sits in the conversation with its table, its dry run and its two actions. */
describe('a change of one request, open', () => {
  const block = open(changeBlock(input(checkout, { preview: allOk(1), live: liveCheckout })));

  it('is a change to review, with its headline and its table', () => {
    expect(block).toMatchObject({ label: 'Change to review', icon: 'edit', tone: 'ask', headline: 'Change the memory limit of checkout', count: null, access: null, risk: null });
    expect(block.requests).toMatchObject([
      {
        verbWord: 'Change',
        object: { apiGroup: 'apps', kind: 'Deployment', namespace: 'payments', name: 'checkout' },
        now: true,
        valueHeader: 'Proposed',
        fields: [{ path: MEMORY, now: { kind: 'value', text: '512Mi' }, proposed: { kind: 'value', text: '768Mi' } }],
        test: null,
        toggle: null,
        startsOpen: true,
      },
    ]);
    expect(block.time?.text).toBe('6 min ago');
  });

  it('says the dry run passed and offers Apply and Dismiss', () => {
    expect(block.dryRun).toEqual({ kind: 'passed', lead: 'Dry run passed.', text: 'The cluster would accept 1 request with your permissions.', message: null });
    expect(block.apply).toEqual({ label: 'Apply this change', primary: true, enabled: true, confirm: null });
    expect(block).toMatchObject({ started: false, dismissLabel: 'Dismiss' });
    expect(block.fix).toBeNull();
  });

  it('shows the proposed values at once, and says it is checking until the preview and the object are read', () => {
    const early = open(changeBlock(input(checkout, { live: () => ({ state: 'loading' }) })));
    expect(early.requests[0]?.fields[0]).toMatchObject({ now: { kind: 'checking' }, proposed: { text: '768Mi' } });
    expect(early.dryRun).toMatchObject({ kind: 'checking', text: 'Checking…' });
    expect(early.apply.enabled).toBe(false);
  });

  it('shows each refusal in place of the dry run, and turns Apply off', () => {
    const canAct = [{ reason: 'ExecutionPaused', explanation: 'Execution is paused.' }];
    const paused = open(changeBlock(input(checkout, { preview: preview([{ ok: false, reason: 'NotPreviewed' }], { canAct }) })));
    expect(paused.refusals).toEqual(canAct);
    expect(paused.dryRun).toBeNull();
    expect(paused.requests[0]?.test).toBeNull();
    expect(paused.apply).toMatchObject({ enabled: false, primary: true, label: 'Apply this change' });
  });

  it('counts as one of Details’ changes, with its values', () => {
    expect(changeSummary(block)).toEqual({ name: 'checkout-memory', headline: 'Change the memory limit of checkout', detail: '512Mi to 768Mi · Waiting for review' });
    expect(isOpenChange(checkout.proposal, 0, NOW)).toBe(true);
  });
});

describe('a change that is closed', () => {
  it('says who applied it and offers to undo, with no old value left to show', () => {
    const applied = view('checkout-memory', [req('patch', 'deployments', 'payments', 'checkout', [[MEMORY, '768Mi']])], { status: ran({ phase: 'Executed', results: [['Succeeded']] }) });
    const block = closed(changeBlock(input(applied, { live: liveCheckout })));
    expect(block).toMatchObject({ label: 'Change applied', icon: 'check', tone: 'ok', by: 'Applied by you.', undo: 'Draft a change that undoes checkout-memory', redo: null });
    // The header says it was applied, so the one row does not repeat it. A row of several does (see the stopped change below).
    expect(block.requests[0]).toMatchObject({ now: false, fields: [{ now: null }], result: null });
    expect(changeSummary(block).detail).toBe('Applied');
    expect(isOpenChange(applied.proposal, 0, NOW)).toBe(false);
  });

  it('says who dismissed it', () => {
    const dismissed = view('dashboards-old', [req('delete', 'configmaps', 'monitoring', 'dashboards-old')], { status: ran({ phase: 'Dismissed', actedBy: 'sam@example.com', results: [] }) });
    const block = closed(changeBlock(input(dismissed)));
    expect(block).toMatchObject({ label: 'Change dismissed', tone: 'calm', headline: 'Delete ConfigMap dashboards-old', by: 'Dismissed by sam@example.com. Nothing was changed.', undo: null, redo: null });
    expect(block.requests[0]).toMatchObject({ verbWord: 'Delete', fields: [], toggle: null });
  });

  it('expires when nobody acted, unless a request has been applied', () => {
    const old = view('refunds-probe', [req('patch', 'deployments', 'payments', 'refunds', [['spec.replicas', 3]])], { age: 8 * 24 * 60 });
    const block = closed(changeBlock(input(old, { expirySeconds: 7 * 24 * 3600 })));
    expect(block).toMatchObject({ label: 'Change expired', icon: 'clock', outcome: 'Expired', by: 'Nobody acted on it in time. Ask Kaddie for a new one.' });
    expect(changeSummary(block).detail).toBe('Expired');
    expect(open(changeBlock(input(old))).state).toBe('open');
    const started = view('x', [req('patch', 'deployments', 'n', 'a'), req('patch', 'deployments', 'n', 'b')], { age: 8 * 24 * 60, status: ran({ results: [['Succeeded']] }) });
    expect(changeBlock(input(started, { expirySeconds: 60 })).state).toBe('open');
  });

  it('is only its name once it is no longer stored', () => {
    expect(changeBlock({ ...input(checkout), view: null })).toEqual({ state: 'gone', name: 'checkout-memory', lead: 'Kaddie drafted the change ', tail: '. It is no longer stored.' });
  });

  it('is no longer stored when another change has taken its name since Kaddie drafted it', () => {
    const uid = checkout.proposal.metadata.uid;
    expect(uid).not.toBe('');
    expect(changeBlock(input(checkout, { drafted: 'uid-of-the-one-kaddie-drafted' })).state).toBe('gone');
    expect(changeBlock(input(checkout, { drafted: uid })).state).toBe('open');
    expect(changeBlock(input(checkout, { drafted: '' })).state).toBe('open');
  });
});

/* dryrun: a change the dry run refuses shows the cluster's own message, and asking for a new one comes before applying. */
const KAFKA = 'StatefulSet.apps "kafka" is invalid: spec: Forbidden: updates to statefulset spec for fields other than \'replicas\' are forbidden';
const kafka = view('kafka-volumes', [req('patch', 'statefulsets', 'data', 'kafka', [['spec.volumeClaimTemplates[data].spec.resources.requests.storage', '200Gi']])], { session: 'ses_kafkavol', age: 28 });

describe('a change the dry run refuses', () => {
  const block = open(changeBlock(input(kafka, { preview: preview([refused(422, 'Invalid', KAFKA)]) })));

  it('says so once, on the request, with the cluster’s message', () => {
    expect(block.label).toBe('Change to review');
    expect(block.dryRun).toBeNull();
    expect(block.requests[0]?.test).toEqual({
      tone: 'Failed',
      icon: 'bad',
      lead: 'Dry run failed.',
      text: 'The cluster would refuse this change as it is written (422 Invalid)',
      message: KAFKA,
    });
  });

  it('puts asking for a working change first and Apply second', () => {
    expect(block.fix).toBe(`The dry run of kafka-volumes failed: ${KAFKA}. Draft a change that works.`);
    expect(block.apply).toMatchObject({ label: 'Apply anyway', primary: false, enabled: true });
  });

  it('closes when applied anyway, and no longer asks once a newer change took its place', () => {
    const failed = view('kafka-volumes', [req('patch', 'statefulsets', 'data', 'kafka', [['spec.replicas', 3]])], {
      session: 'ses_kafkavol',
      status: ran({ phase: 'Failed', results: [['Failed', KAFKA]] }),
    });
    const alone = closed(changeBlock(input(failed)));
    expect(alone).toMatchObject({ label: 'Change failed', tone: 'bad', redo: 'Part of this change was refused. Draft a new change for the rest.' });
    expect(alone.requests[0]?.result?.text).toBe(`Refused by the cluster: ${KAFKA}`);
    const newer = view('kafka-volumes-r1', [], { session: 'ses_kafkavol', age: 0 }).proposal;
    expect(closed(changeBlock(input(failed, { siblings: [failed.proposal, newer] }))).redo).toBeNull();
    const elsewhere = view('other', [], { session: 'ses_other', age: 0 }).proposal;
    expect(closed(changeBlock(input(failed, { siblings: [elsewhere] }))).redo).not.toBeNull();
  });

  const steps = view('kafka-volumes-r1', [
    req('delete', 'statefulsets', 'data', 'kafka'),
    req('patch', 'persistentvolumeclaims', 'data', 'data-kafka-0', [['spec.resources.requests.storage', '200Gi']]),
    req('create', 'statefulsets', 'data', 'kafka', [['spec.replicas', 3]]),
  ]);

  it('numbers several requests, opens up to three of them, and says the dry run passed for all', () => {
    const three = open(changeBlock(input(steps, { preview: allOk(3) })));
    expect(three.headline).toBe('Delete StatefulSet kafka and 2 more changes');
    expect(three.requests.map((r) => [r.index + 1, r.startsOpen])).toEqual([
      [1, true],
      [2, true],
      [3, true],
    ]);
    expect(three.count).toBeNull();
    expect(three.dryRun?.text).toBe('The cluster would accept 3 requests with your permissions.');
    expect(three.requests.every((r) => r.test === null)).toBe(true);
  });

  it('says each of the three steps applied', () => {
    const done = view('kafka-volumes-r1', [req('delete', 'statefulsets', 'data', 'kafka'), req('patch', 'persistentvolumeclaims', 'data', 'd'), req('create', 'statefulsets', 'data', 'kafka')], {
      status: ran({ phase: 'Executed', results: [['Succeeded'], ['Succeeded'], ['Succeeded']] }),
    });
    expect(closed(changeBlock(input(done))).requests.map((r) => r.result?.text)).toEqual(['Applied', 'Applied', 'Applied']);
  });
});

/* dryrun-steps: three steps, two of which wait for the first. */
const reports = view('reports-namespace', [
  req('create', 'namespaces', '', 'reports', [['metadata.labels.team', 'reports']]),
  req('create', 'resourcequotas', 'reports', 'compute', [['spec.hard.pods', 40]]),
  req('create', 'configmaps', 'reports', 'defaults', [['data.a', 'b']]),
]);
const missing = refused(404, 'NotFound', 'namespaces "reports" not found');

describe('steps that need an earlier one', () => {
  const block = open(changeBlock(input(reports, { preview: preview([OK, missing, missing]) })));

  it('says they can’t be tested yet, and keeps Apply first', () => {
    expect(block.dryRun).toEqual({
      kind: 'waiting',
      lead: 'Steps 2 and 3 can’t be tested yet.',
      text: 'They may need an earlier step to run first. Applying stops before step 2 so it can be tested, and waits for you.',
      message: null,
    });
    expect(block.requests.map((r) => r.test?.tone)).toEqual(['Succeeded', 'Wait', 'Wait']);
    expect(block.requests[1]?.test).toMatchObject({ text: 'Can’t be tested yet (404 NotFound)', message: 'namespaces "reports" not found' });
    expect(block.requests.map((r) => r.mark?.word)).toEqual(['Dry run passed', 'Not tested yet', 'Not tested yet']);
    expect(block.apply).toMatchObject({ label: 'Apply this change', primary: true });
    expect(block.fix).toBeNull();
  });

  it('says "Step" for one', () => {
    const two = view('backup-storage', [req('delete', 'persistentvolumeclaims', 'data', 'backup-data'), req('create', 'persistentvolumeclaims', 'data', 'backup-data', [['spec.storageClassName', 'standard']])]);
    const b = open(changeBlock(input(two, { preview: preview([OK, refused(409, 'AlreadyExists', 'exists')]) })));
    expect(b.headline).toBe('Recreate PersistentVolumeClaim backup-data');
    expect(b.dryRun?.lead).toBe('Step 2 can’t be tested yet.');
    expect(b.dryRun?.text.startsWith('It may need')).toBe(true);
    expect(b.requests[1]?.test?.text).toBe('Can’t be tested yet (409 AlreadyExists)');
    expect(b.requests[0]?.test?.text).toBe('Dry run passed');
  });

  it('asks for a working change when the first step is refused, or one the viewer may not make', () => {
    const first = open(changeBlock(input(reports, { preview: preview([refused(422, 'Invalid', 'bad name'), missing, missing]) })));
    expect(first.dryRun).toMatchObject({ kind: 'failed', lead: 'Dry run failed.', text: 'The cluster would refuse step 1, so no step would run.' });
    expect(first.fix).toBe('The dry run of reports-namespace failed at step 1: bad name. Draft a change that works.');
    const third = open(changeBlock(input(reports, { preview: preview([OK, OK, refused(403, 'Forbidden', 'no')]) })));
    expect(third.dryRun?.text).toBe('You aren’t allowed to make the request in step 3. Applying would run steps 1 to 2 and stop at step 3.');
    expect(third.requests[2]).toMatchObject({ mark: { word: 'You aren’t allowed to do this', tone: 'Failed' }, startsOpen: true });
    expect(third.apply.label).toBe('Apply anyway');
    const second = open(changeBlock(input(reports, { preview: preview([OK, refused(403, 'Forbidden', 'no'), OK]) })));
    expect(second.dryRun?.text).toContain('Applying would run step 1 and stop at step 2.');
  });

  it('writes step numbers in words', () => {
    expect([stepsOf([2, 3]), stepsOf([2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13]), stepsOf([2, 4, 5, 6, 7, 8, 9, 12])]).toEqual(['2 and 3', '2 to 13', '2, 4 to 9 and 12']);
  });
});

/* execute stops before a request it has not checked and leaves the change open. */
describe('an execute that stopped before a step', () => {
  const answer = { result: 'Paused' as const, results: [{ index: 0, outcome: 'Succeeded' as const }], stoppedBefore: 1, stopReason: 'Its dry run now fails: exists' };

  it('keeps the change open, with what ran and why it stopped', () => {
    const after = afterExecute(answer, 'alex', at(0));
    if (after.kind !== 'ran') throw new Error('did not run');
    const block = open(changeBlock(input(reports, { ran: after, preview: preview([{ ok: true, reason: 'Applied' }, OK, OK]) })));
    expect(block.paused).toEqual({ before: 1, reason: 'Its dry run now fails: exists' });
    expect(block.requests.map((r) => r.result?.text ?? null)).toEqual(['Applied', 'Stopped here. Its dry run now fails: exists', null]);
    expect(block.requests[1]).toMatchObject({ mark: { tone: 'Failed', word: 'Stopped here' }, startsOpen: true });
    expect(block.dryRun?.text).toBe('The cluster would accept 2 requests with your permissions.');
    expect(block).toMatchObject({ started: true, dismissLabel: 'Stop here', apply: { label: 'Continue', enabled: true } });
  });

  it('offers to continue or stop a started change opened later, without the reason the execute call gave', () => {
    const started = view('reports-namespace', reports.proposal.spec.api!.requests as Parameters<typeof view>[1], { status: ran({ phase: '', results: [['Succeeded']] }) });
    const block = open(changeBlock(input(started, { preview: preview([{ ok: false, reason: 'Applied' }, OK, OK]) })));
    expect(block).toMatchObject({ paused: null, started: true, dismissLabel: 'Stop here', apply: { label: 'Continue' } });
    expect(block.requests.map((r) => r.result?.text ?? null)).toEqual(['Applied', null, null]);
  });

  it('speaks of the steps that are left', () => {
    const after = afterExecute(answer, 'alex', at(0));
    if (after.kind !== 'ran') throw new Error('did not run');
    const next = open(changeBlock(input(reports, { ran: after, preview: preview([{ ok: true, reason: 'Applied' }, refused(422, 'Invalid', 'no'), OK]) })));
    expect(next.dryRun?.text).toBe('The cluster would refuse step 2, so no step would run.');
  });

  it('passes a changed preview and a refusal on', () => {
    expect(afterExecute({ result: 'Changed', preview: allOk(1) }, 'alex', at(0))).toMatchObject({ kind: 'changed', preview: { previewHash: 'h' } });
    expect(afterExecute({ result: 'Refused', refusals: [{ reason: 'Halted', explanation: 'no' }] }, 'alex', at(0))).toEqual({ kind: 'refused', refusals: [{ reason: 'Halted', explanation: 'no' }] });
    const done = afterExecute({ result: 'Executed', phase: 'Executed', results: [{ index: 0, outcome: 'Succeeded' }] }, 'alex', at(0));
    if (done.kind !== 'ran') throw new Error('did not run');
    expect(closed(changeBlock(input(checkout, { ran: done }))).by).toBe('Applied by you.');
  });
});

/* sessions-other: a change that stopped partway says where, shows each step's result and cannot be applied again. */
describe('a change that stopped partway', () => {
  const FORBIDDEN = 'deployments.apps "fraud-check" is forbidden';
  const fraud = view(
    'fraud-capacity',
    [
      req('patch', 'configmaps', 'payments', 'payments-config', [['data.FRAUD_TIMEOUT', '5s']]),
      req('patch', 'deployments', 'payments', 'fraud-check', [['spec.replicas', 3]]),
      req('patch', 'poddisruptionbudgets', 'payments', 'fraud-check', [['spec.minAvailable', 2]]),
    ],
    { status: ran({ phase: 'PartiallyExecuted', actedBy: 'sam@example.com', results: [['Succeeded'], ['Failed', FORBIDDEN], ['Skipped', 'Skipped: an earlier request failed']] }) },
  );
  const block = closed(changeBlock(input(fraud)));

  it('says where it stopped and what each step did', () => {
    expect(block).toMatchObject({ label: 'Change partly applied', by: 'Stopped at step 2 of 3. Step 1 was applied by sam@example.com and stays in place. A change runs once, so the rest needs a new one.' });
    expect(block.requests.map((r) => r.result?.text)).toEqual(['Applied', `Refused by the cluster: ${FORBIDDEN}`, 'Not run, because an earlier step stopped']);
    expect(block.requests.map((r) => r.mark?.word)).toEqual(['Applied', 'Stopped here', 'Not run']);
    expect(block.redo).toBe('Part of this change was refused. Draft a new change for the rest.');
    expect(block.undo).toBeNull();
  });

  it('says so without a step number when the first request failed, or nothing says which', () => {
    const none = view('x', [req('patch', 'deployments', 'n', 'a')], { status: ran({ phase: 'PartiallyExecuted', results: [] }) });
    expect(closed(changeBlock(input(none))).by).toBe('Partly applied by you. A change runs once, so the rest needs a new one.');
    const tried = view('x', [req('patch', 'deployments', 'n', 'a')], { status: ran({ phase: 'Failed', results: [['Failed', 'no']] }) });
    expect(closed(changeBlock(input(tried))).by).toBe('Tried by you. A change runs once, so the rest needs a new one.');
  });
});

describe('an access request', () => {
  const scope: ProposalView = {
    ...view('scope-poddisruptionbudgets-add', [
      { verb: 'patch', apiVersion: 'rbac.authorization.k8s.io/v1', resource: 'clusterroles', namespace: '', name: 'kaddie-agent-read', patchType: 'application/json-patch+json', body: '[{"op":"add","path":"/rules/-","value":{}}]' },
    ]),
    readType: { group: 'policy', resource: 'poddisruptionbudgets' },
  };

  it('is granted from the conversation and shows the access it adds', () => {
    const block = open(changeBlock(input(scope, { preview: allOk(1) })));
    expect(block).toMatchObject({ label: 'Access request', icon: 'key', headline: 'Let Kaddie read poddisruptionbudgets', access: { group: 'policy', resource: 'poddisruptionbudgets', allows: 'get, list, watch', where: 'Every namespace' } });
    expect(block.apply.label).toBe('Grant this access');
    expect(block.dryRun?.text).toBe('The cluster would accept this with your permissions.');
    expect(headline(scope, kindOf)).toBe('Let Kaddie read poddisruptionbudgets');
  });

  it('names the type a change stops Kaddie reading, which the server does not', () => {
    const rule = { apiGroups: ['policy'], resources: ['poddisruptionbudgets'], verbs: ['get', 'list', 'watch'] };
    const remove = view('scope-pdb-remove', [
      {
        verb: 'patch',
        apiVersion: 'rbac.authorization.k8s.io/v1',
        resource: 'clusterroles',
        namespace: '',
        name: 'kaddie-agent-read',
        patchType: 'application/json-patch+json',
        body: JSON.stringify([
          { op: 'test', path: '/rules/3', value: rule },
          { op: 'remove', path: '/rules/3' },
        ]),
      },
    ]);
    expect(headline(remove, kindOf)).toBe('Stop Kaddie reading poddisruptionbudgets');
  });

  it('says when its dry run failed, though it draws no request row', () => {
    const block = open(changeBlock(input(scope, { preview: preview([refused(403, 'Forbidden', 'no')]) })));
    expect(block.dryRun).toEqual({ kind: 'failed', lead: 'Dry run failed.', text: 'You aren’t allowed to make this request, so someone who is has to apply it (403 Forbidden)', message: 'no' });
  });
});

/* large: thirteen requests are thirteen closed rows, each with how its dry run went. */
const POD = (name: string, image: string, cpu: string, mem: string, port?: number): [string, Value][] => {
  const c = `spec.template.spec.containers[${name}]`;
  return [
    ['spec.replicas', 1],
    ['spec.selector.matchLabels.app', name],
    ['spec.template.metadata.labels.app', name],
    ['spec.template.spec.serviceAccountName', 'orders'],
    [`${c}.image`, image],
    [`${c}.envFrom[0].configMapRef.name`, 'orders-config'],
    [`${c}.resources.requests.cpu`, cpu],
    [`${c}.resources.requests.memory`, mem],
    [`${c}.resources.limits.memory`, mem],
    ...(port
      ? ([
          [`${c}.ports[0].containerPort`, port],
          [`${c}.readinessProbe.httpGet.path`, '/ready'],
          [`${c}.readinessProbe.httpGet.port`, port],
          [`${c}.livenessProbe.httpGet.path`, '/live'],
          [`${c}.livenessProbe.httpGet.port`, port],
          [`${c}.livenessProbe.initialDelaySeconds`, 20],
        ] satisfies [string, Value][])
      : []),
  ];
};

const fields = (resource: string, name: string, rows: [string, Value][]) => req('create', resource, 'orders-staging', name, rows);

const staging = view(
  'orders-staging',
  [
    req('create', 'namespaces', '', 'orders-staging', [['metadata.labels.team', 'orders'], ['metadata.labels.env', 'staging']]),
    fields('resourcequotas', 'compute', [['spec.hard["requests.cpu"]', 4], ['spec.hard["requests.memory"]', '8Gi'], ['spec.hard.pods', 20]]),
    fields('limitranges', 'defaults', [['spec.limits[0].type', 'Container'], ['spec.limits[0].default.memory', '512Mi'], ['spec.limits[0].defaultRequest.cpu', '100m'], ['spec.limits[0].defaultRequest.memory', '256Mi']]),
    fields('configmaps', 'orders-config', [['data.LOG_LEVEL', 'debug'], ['data.QUEUE_URL', 'q'], ['data.DB_HOST', 'db'], ['data.DB_NAME', 'n'], ['data.PAYMENTS_URL', 'p'], ['data.SEND_EMAILS', 'false']]),
    fields('serviceaccounts', 'orders', [['metadata.labels.app', 'orders']]),
    fields('deployments', 'orders-api', POD('orders-api', 'orders-api:6.0.3', '100m', '384Mi', 8080)),
    fields('deployments', 'worker', POD('worker', 'orders-worker:6.0.3', '100m', '256Mi')),
    fields('deployments', 'scheduler', POD('scheduler', 'orders-scheduler:6.0.3', '50m', '128Mi')),
    fields('services', 'orders-api', [['spec.selector.app', 'orders-api'], ['spec.ports[0].port', 80], ['spec.ports[0].targetPort', 8080]]),
    fields('horizontalpodautoscalers', 'orders-api', [['spec.scaleTargetRef.kind', 'Deployment'], ['spec.scaleTargetRef.name', 'orders-api'], ['spec.minReplicas', 1], ['spec.maxReplicas', 3], ['spec.metrics[0].resource.name', 'cpu'], ['spec.metrics[0].resource.target.averageUtilization', 70]]),
    fields('poddisruptionbudgets', 'orders-api', [['spec.maxUnavailable', 1], ['spec.selector.matchLabels.app', 'orders-api']]),
    fields('networkpolicies', 'from-ingress-only', [['spec.podSelector.matchLabels.app', 'orders-api'], ['spec.policyTypes[0]', 'Ingress'], ['spec.ingress[0].from[0].namespaceSelector.matchLabels["kubernetes.io/metadata.name"]', 'platform']]),
    fields('ingresses', 'orders-api', [['spec.ingressClassName', 'nginx'], ['spec.rules[0].host', 'staging-api.example.com'], ['spec.rules[0].http.paths[0].path', '/'], ['spec.rules[0].http.paths[0].backend.service.name', 'orders-api'], ['spec.rules[0].http.paths[0].backend.service.port.number', 80]]),
  ],
  { highRisk: 'The request changes what code a workload runs.' },
);

describe('a large change', () => {
  const none = refused(404, 'NotFound', 'namespaces "orders-staging" not found');
  const block = open(changeBlock(input(staging, { preview: preview([OK, ...Array.from({ length: 12 }, () => none)], { highRisk: true, reasons: staging.static }) })));

  it('is thirteen closed rows under a count of steps and fields', () => {
    expect(block.requests).toHaveLength(13);
    expect(block.requests.filter((r) => r.startsOpen)).toEqual([]);
    expect(block.count).toBe('13 steps · 68 fields');
    expect(block.dryRun?.lead).toBe('Steps 2 to 13 can’t be tested yet.');
    expect(block.requests.filter((r) => r.mark?.tone === 'Wait')).toHaveLength(12);
    expect(block.requests.filter((r) => r.mark?.tone === 'Succeeded')).toHaveLength(1);
  });

  it('opens a row to its first six fields and what the dry run said, and the rest is an outline', () => {
    const row = block.requests[5];
    if (!row) throw new Error('no sixth request');
    expect(row.toggle).toBe('15 fields');
    expect(row.now).toBe(false);
    expect(row.valueHeader).toBe('Value');
    const short = fieldTable(row.fields, false);
    expect(short.rows.filter((r) => r.kind === 'field')).toHaveLength(6);
    expect(short.toggle).toBe('Show all 15 fields');
    expect(row.test?.text).toBe('Can’t be tested yet (404 NotFound)');
    const all = fieldTable(row.fields, true).rows;
    expect(all.filter((r) => r.kind === 'field')).toHaveLength(15);
    expect(all.filter((r) => r.kind === 'group').map((r) => r.label)).toEqual(['spec.template', 'spec.containers[orders-api]']);
    expect(all.some((r) => r.kind === 'field' && r.label === 'image')).toBe(true);
  });

  it('asks before a high-risk change is applied', () => {
    expect(block.risk).toBe('The request changes what code a workload runs.');
    expect(block.apply.confirm).toEqual({ lead: 'Apply a high-risk change?', risk: 'The request changes what code a workload runs.' });
  });

  it('asks on a high-risk change from the list too, before its preview, and says each reason once', () => {
    const risky = view('x', [req('create', 'deployments', 'n', 'a')], { highRisk: 'Same.' });
    risky.static.push({ reason: 'WorkloadField', request: 1, explanation: 'Same.' });
    expect(open(changeBlock(input(risky))).apply.confirm?.risk).toBe('Same.');
  });
});

/* large-stopped: fourteen rows, and only the one that stopped the change is open. */
describe('a large change that stopped', () => {
  const ids = ['web', 'search', 'returns', 'images', 'ledger', 'refunds', 'fraud-check', 'orders-api', 'scheduler', 'redis', 'grafana', 'alertmanager', 'ingress-nginx', 'cert-manager'];
  const rows = (name: string): [string, Value][] => [
    [`spec.template.spec.containers[web].resources.requests.cpu`, name === 'web' ? '250m' : '50m'],
    [`spec.template.spec.containers[web].resources.requests.memory`, '384Mi'],
  ];
  const refusal = 'deployments.apps "ingress-nginx" is forbidden';
  const requests = view(
    'memory-requests',
    ids.map((id) => req('patch', 'deployments', 'platform', id, rows(id))),
    { status: ran({ phase: 'PartiallyExecuted', results: ids.map((_, i): ['Succeeded' | 'Failed' | 'Skipped', string?] => (i < 12 ? ['Succeeded'] : i === 12 ? ['Failed', refusal] : ['Skipped'])) }) },
  );
  const block = closed(changeBlock(input(requests)));

  it('says where it stopped and opens only that row', () => {
    expect(block.label).toBe('Change partly applied');
    expect(block.by).toBe('Stopped at step 13 of 14. Steps 1 to 12 were applied by you and stay in place. A change runs once, so the rest needs a new one.');
    expect(block.requests).toHaveLength(14);
    expect(block.requests.filter((r) => r.result?.outcome === 'Succeeded')).toHaveLength(12);
    expect(block.requests.filter((r) => r.result?.outcome === 'Skipped')).toHaveLength(1);
    expect(block.requests.filter((r) => r.startsOpen).map((r) => r.index)).toEqual([12]);
    expect(block.requests[12]?.result?.text).toBe(`Refused by the cluster: ${refusal}`);
    expect(block.count).toBe('14 steps · 28 fields');
  });

  it('writes the path both fields share once', () => {
    const table = fieldTable(block.requests[0]?.fields ?? [], false).rows;
    expect(table.map((r) => [r.kind, r.label])).toEqual([
      ['group', 'spec.template.spec.containers[web].resources.requests'],
      ['field', 'cpu'],
      ['field', 'memory'],
    ]);
  });

  it('opens both rows of the two-request change drafted for the rest', () => {
    const rest = view('platform-requests', [req('patch', 'deployments', 'platform', 'ingress-nginx', rows('a')), req('patch', 'deployments', 'platform', 'cert-manager', rows('b'))]);
    const next = open(changeBlock(input(rest, { preview: allOk(2) })));
    expect(next.requests.map((r) => [r.object.name, r.startsOpen])).toEqual([
      ['ingress-nginx', true],
      ['cert-manager', true],
    ]);
  });
});

/* backup, grafana, build, scale: the words a drafted change goes by. */
describe('the type a Git change lets Kaddie read', () => {
  const rule = (group: string, resources: string[], verbs = ['get', 'list', 'watch']) => ({ apiGroups: [group], resources, verbs });
  const live = [rule('', ['pods', 'services']), rule('apps', ['deployments'])];
  const NODES = rule('', ['nodes']);
  const patch = (body: object, name = 'kaddie-agent-read') => ({
    verb: 'patch',
    apiVersion: 'rbac.authorization.k8s.io/v1',
    resource: 'clusterroles',
    name,
    patchType: 'application/merge-patch+json',
    body: JSON.stringify(body),
  });
  const added = (requests: object[], type = 'Git') =>
    addedReadType({ metadata: { name: 'read', uid: 'u' }, spec: { type, git: { repository: 'platform', edits: [] } }, status: { render: { phase: 'Rendered', requests } } }, live);

  it('is the one rule that the live role lacks, whatever the order', () => {
    expect(added([patch({ rules: [rule('apps', ['deployments'], ['watch', 'get', 'list']), NODES, rule('', ['services', 'pods'])] })])).toEqual({ group: '', resource: 'nodes' });
  });

  it.each<[string, object[]]>([
    ['adds nothing', [patch({ rules: live })]],
    ['adds two rules', [patch({ rules: [...live, NODES, rule('batch', ['jobs'])] })]],
    ['adds a rule for two types', [patch({ rules: [...live, rule('', ['nodes', 'events'])] })]],
    ['adds a rule that writes', [patch({ rules: [...live, rule('', ['nodes'], ['get', 'list', 'watch', 'delete'])] })]],
    ['adds a rule for named objects', [patch({ rules: [...live, { ...NODES, resourceNames: ['node-1'] }] })]],
    ['adds a rule for every group', [patch({ rules: [...live, rule('*', ['nodes'])] })]],
    ['adds a rule for every type', [patch({ rules: [...live, rule('', ['*'])] })]],
    ['drops a live rule', [patch({ rules: [live[0]!, NODES] })]],
    ['changes more of the role', [patch({ metadata: { labels: { a: 'b' } }, rules: [...live, NODES] })]],
    ['is about another role', [patch({ rules: [...live, NODES] }, 'other')]],
    ['changes another object', [patch({ rules: [...live, NODES] }), patch({ rules: [] }, 'other')]],
    ['is not rendered', []],
  ])('is none for a change that %s', (_, requests) => {
    expect(added(requests)).toBeUndefined();
  });
});

describe('the headline', () => {
  it.each([
    ['Rendered', 'Pause changes'],
    ['Unrenderable', 'Change the mode of default'],
  ])('says that a Git change only sets the run state when all of it is rendered: %s', (phase, words) => {
    const requests = [{ ...req('patch', 'sreconfigs', '', 'default'), apiVersion: 'kaddie.org/v1alpha1', patchType: 'application/merge-patch+json', body: '{"spec":{"mode":"ExecutionPaused"}}' }];
    const { proposal, ...rest } = view('x', []);
    expect(headline({ ...rest, proposal: { ...proposal, spec: { type: 'Git', git: { repository: 'platform', edits: [] } }, status: { render: { phase, requests } } } }, kindOf)).toBe(words);
  });

  it.each<['create' | 'patch', object, string]>([
    ['patch', { spec: { mode: 'ExecutionPaused', reason: 'Bad deploy', changedBy: 'alice' } }, 'Pause changes'],
    ['patch', { spec: { mode: 'Halted' } }, 'Halt Kaddie'],
    ['patch', { spec: { mode: 'Enabled' } }, 'Resume Kaddie'],
    ['patch', { spec: { triggersPaused: true } }, 'Pause automatic sessions'],
    ['patch', { spec: { triggersPaused: false } }, 'Turn automatic sessions on'],
    ['patch', [{ op: 'replace', path: '/spec/mode', value: 'Halted' }], 'Halt Kaddie'],
    ['patch', { spec: { mode: 'ExecutionPaused', triggersPaused: true } }, 'Change sreconfigs default'],
    ['patch', { metadata: { labels: { a: 'b' } }, spec: { mode: 'ExecutionPaused' } }, 'Change sreconfigs default'],
    ['create', { spec: { mode: 'Enabled' } }, 'Create sreconfigs default'],
  ])('names a change of the settings by what it does, when that is all it does: %s %j', (verb, body, words) => {
    const patchType = verb === 'create' ? '' : Array.isArray(body) ? 'application/json-patch+json' : 'application/merge-patch+json';
    expect(headline(view('x', [{ ...req('patch', 'sreconfigs', '', 'default'), verb, apiVersion: 'kaddie.org/v1alpha1', patchType, body: JSON.stringify(body) }]), kindOf)).toBe(words);
  });

  const of = (...requests: ReturnType<typeof req>[]) => headline(view('x', requests), kindOf);

  it('is built from the verb, kind, name and changed field', () => {
    expect(of(req('patch', 'certificates', 'monitoring', 'grafana-tls', [['spec.issuerRef.name', 'letsencrypt-prod']]))).toBe('Change the issuer of grafana-tls');
    expect(of(req('patch', 'deployments', 'storefront', 'web', [['spec.replicas', 4]]))).toBe('Change the number of pods of web');
    expect(of(req('patch', 'services', 'storefront', 'returns', [['spec.selector.app', 'returns']]))).toBe('Change the selector of returns');
    expect(of(req('patch', 'deployments', 'n', 'a', [['spec.paused', true]]))).toBe('Change Deployment a');
    expect(of(req('create', 'deployments', 'storefront', 'search-cache'), req('create', 'services', 'storefront', 'search-cache'))).toBe('Create Deployment search-cache and 1 more change');
    expect(of(req('delete', 'configmaps', 'n', 'a'))).toBe('Delete ConfigMap a');
  });

  it.each([
    [{ action: 'Add', name: 'platform', url: 'https://git.example.com/platform.git', targetBranch: 'main', deployPaths: [] }, 'Register the repository platform', 'Register this repository'],
    [{ action: 'Set', name: 'platform', deployPaths: [] }, 'Set the deploy paths of platform', 'Set these deploy paths'],
  ] as const)('names the repository of a repository request, which its block calls one: %o', (repository, words, button) => {
    const asked = { ...view('x', [req('patch', 'sreconfigs', '', 'default')]), repository: { ...repository, deployPaths: [] } };
    expect(headline(asked, kindOf)).toBe(words);
    expect(changeBlock({ name: 'x', view: asked, preview: null, ran: null, live: () => ({ state: 'loading' }), kindOf, siblings: [], me: 'alice', expirySeconds: 0, now: NOW })).toMatchObject({
      headline: words,
      label: 'Repository request',
      apply: { label: button },
    });
  });

  it('uses the resource name for a kind the cluster’s types do not list', () => {
    expect(of(req('delete', 'widgets', 'n', 'a'))).toBe('Delete widgets a');
  });
});
