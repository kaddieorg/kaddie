import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import axe from 'axe-core';
import { describe, expect, it } from 'vitest';

import { apiError, kubeForbidden, kubeNotFound, proposalPath, renderApp, SRECONFIG_PATH, sreConfig, SSAR_PATH, type FakeBackend } from '../../test/harness';
import {
  BODY_A,
  BODY_B,
  configBody,
  highRiskPreview,
  HIGH_RISK_REASONS,
  NAME,
  NOT_CHECKED,
  preview,
  proposal,
  reviewBackend,
  riskyView,
  secondRequestPreview,
  startedPreview,
  startedProposal,
  UID,
  view,
} from './fixtures';

const PREVIEW_PATH = `/api/proposals/${NAME}/preview`;
const EXECUTE_PATH = `/api/proposals/${NAME}/execute`;
const DISMISS_PATH = `/api/proposals/${NAME}/dismiss`;

const executeBtn = () => screen.getByRole('button', { name: 'Execute' }) as HTMLButtonElement;
const maybeExecute = () => screen.queryByRole('button', { name: 'Execute' });
const sleep = (ms = 25) => new Promise((r) => setTimeout(r, ms));

const EXECUTED = { result: 'Executed', phase: 'Executed', results: [{ index: 0, outcome: 'Succeeded' }, { index: 1, outcome: 'Succeeded' }] };

function open(b: FakeBackend = reviewBackend()) {
  return { b, ...renderApp({ path: `/proposals/${NAME}`, backend: b }) };
}

async function ready() {
  await screen.findByText(/Preview returned for resource version/);
  await waitFor(() => expect(executeBtn().disabled).toBe(false));
}

describe('requests in full (UT9 UI part, T22)', () => {
  it('UT9 T22 renders every request and a 64 KiB body in full, never folded, in order', async () => {
    const big = `{"data":"${'x'.repeat(65536 - 11)}"}`;
    expect(big.length).toBe(65536);
    const p = proposal();
    (p.spec.api!.requests![0] as { body: string }).body = big;
    open(reviewBackend(p));
    const first = await screen.findByRole('region', { name: 'Body of request 1' });
    expect(first.textContent).toBe(big);
    expect(screen.getByRole('region', { name: 'Body of request 2' }).textContent).toBe(BODY_B);
    const requests = screen.getAllByRole('region', { name: /^Request \d of 2$/ });
    expect(requests.map((r) => r.getAttribute('aria-label'))).toEqual(['Request 1 of 2', 'Request 2 of 2']);
    for (const r of requests) expect(within(r).queryAllByRole('button', { expanded: false })).toHaveLength(0);
    expect(screen.queryByText(/truncat/i)).toBeNull();
  });

  it('UT9 each request shows verb, apiVersion, resource, namespace, name and patch type, and a copy control for the exact body', async () => {
    open();
    const r1 = await screen.findByRole('region', { name: 'Request 1 of 2' });
    for (const t of ['patch', 'apps/v1', 'deployments', 'prod', 'web', 'application/merge-patch+json']) expect(r1.textContent).toContain(t);
    fireEvent.click(within(r1).getByRole('button', { name: 'Copy body of request 1' }));
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith(BODY_A));
  });

  it('UT14 a hostile body, justification and risk explanation render as inert text under the model badge', async () => {
    const hostile = '<img src="https://evil.example/p.png"> <script>1</script> [x](https://evil.example)';
    const p = proposal({ spec: { justification: hostile, riskExplanation: hostile } });
    const { container } = open(reviewBackend(p, highRiskPreview()));
    await screen.findByText(/Preview returned/);
    expect(container.querySelector('img, script, a[href^="http"]')).toBeNull();
    expect(container.querySelectorAll('[data-model-generated="true"]').length).toBeGreaterThanOrEqual(2);
    expect(container.textContent).toContain(hostile);
  });
});

describe('preview and Execute (UT10, T6.7)', () => {
  it('UT10 opening the review starts the preview with no click, and there is no Preview button', async () => {
    const { b } = open();
    await screen.findByText(/Preview returned/);
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(1);
    expect(screen.queryByRole('button', { name: /preview/i })).toBeNull();
  });

  it('UT10 Execute stays off until the preview has returned and SREConfig has been read again', async () => {
    let release!: () => void;
    const b = reviewBackend();
    b.on('POST', PREVIEW_PATH, () => new Promise((res) => (release = () => res(preview()))));
    renderApp({ path: `/proposals/${NAME}`, backend: b });
    await screen.findByText('Running the preview as you…', { selector: 'p' });
    expect(executeBtn().disabled).toBe(true);
    await sleep();
    expect(executeBtn().disabled).toBe(true);
    const readsBefore = b.callsTo('GET', SRECONFIG_PATH).length;
    release();
    await ready();
    expect(b.callsTo('GET', SRECONFIG_PATH).length).toBeGreaterThan(readsBefore);
  });

  it('UT10 a mode that turned Halted on the re-read removes Execute instead of enabling it', async () => {
    let halted = false;
    const b = reviewBackend();
    b.on('GET', SRECONFIG_PATH, () => sreConfig(halted ? 'Halted' : 'Enabled', halted ? { reason: 'incident' } : {}));
    b.on('POST', PREVIEW_PATH, () => {
      halted = true;
      return preview();
    });
    renderApp({ path: `/proposals/${NAME}`, backend: b });
    await screen.findByText(/can’t be acted on while the system is Halted/);
    expect(maybeExecute()).toBeNull();
  });

  it('UT10 Execute sends the proposal UID, resourceVersion and previewHash and shows each request result', async () => {
    const b = reviewBackend();
    b.on('POST', EXECUTE_PATH, {
      result: 'Executed',
      phase: 'PartiallyExecuted',
      results: [{ index: 0, outcome: 'Succeeded' }, { index: 1, outcome: 'Failed', message: 'forbidden: cannot patch' }],
    });
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const result = await screen.findByRole('region', { name: 'Execution result' });
    expect(b.callsTo('POST', EXECUTE_PATH)[0]?.body).toEqual({ uid: UID, resourceVersion: '100', previewHash: 'hash-1', confirmHighRisk: false });
    expect(result.textContent).toContain('PartiallyExecuted');
    expect(result.textContent).toContain('Succeeded');
    expect(result.textContent).toContain('forbidden: cannot patch');
    await waitFor(() => expect(maybeExecute()).toBeNull());
  });

  it('UT10 a Changed verdict shows the new preview and keeps Execute off until the viewer looks again', async () => {
    const b = reviewBackend();
    let calls = 0;
    b.on('POST', EXECUTE_PATH, () => {
      calls++;
      return calls === 1 ? { result: 'Changed', preview: preview({ previewHash: 'hash-2', resourceVersion: '101' }) } : EXECUTED;
    });
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const alert = await screen.findByText(/The target changed since you previewed/);
    expect(alert.closest('[role="alert"]')).toBeTruthy();
    await waitFor(() => expect(document.body.textContent).toContain('resource version 101'));
    expect(executeBtn().disabled).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'I have looked at the new preview' }));
    await waitFor(() => expect(executeBtn().disabled).toBe(false));
    fireEvent.click(executeBtn());
    await screen.findByRole('region', { name: 'Execution result' });
    expect(b.callsTo('POST', EXECUTE_PATH)[1]?.body).toMatchObject({ resourceVersion: '101', previewHash: 'hash-2' });
  });

  it('UT10 a mode that became Halted after the preview stops the click and sends nothing', async () => {
    let halted = false;
    const b = reviewBackend();
    b.on('GET', SRECONFIG_PATH, () => sreConfig(halted ? 'Halted' : 'Enabled', halted ? { reason: 'incident' } : {}));
    open(b);
    await ready();
    halted = true;
    fireEvent.click(executeBtn());
    await screen.findByText(/Nothing was executed/);
    expect(b.callsTo('POST', EXECUTE_PATH)).toHaveLength(0);
  });

  it('a forced whole-preview failure shows the error and Retry, and Retry runs a fresh preview', async () => {
    const b = reviewBackend();
    let n = 0;
    b.on('POST', PREVIEW_PATH, () => (++n === 1 ? apiError(503, 'PreviewUnavailable', 'discovery failed') : preview()));
    open(b);
    const alert = await screen.findByText(/Could not preview this proposal/);
    const box = alert.closest('[role="alert"]') as HTMLElement;
    expect(box.textContent).toContain('PreviewUnavailable');
    expect(box.textContent).toContain('discovery failed');
    expect(maybeExecute() === null || executeBtn().disabled).toBe(true);
    fireEvent.click(within(box).getByRole('button', { name: 'Retry' }));
    await ready();
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(2);
  });

  it('shows dry-run failures, requests that will probably fail, and admission-made changes (UT11 UI part)', async () => {
    const pv = highRiskPreview({
      requests: [
        { index: 0, resolved: true, dryRun: { ok: false, status: 403, reason: 'Forbidden', message: 'cannot patch deployments', forbidden: true }, diff: [], findings: [], likelyToFail: true },
        {
          index: 1,
          resolved: true,
          dryRun: { ok: true },
          diff: [{ path: 'spec.template.spec.containers[name=web].image', before: 'web:1', after: 'web:2', admission: true }],
          findings: [{ reason: 'WorkloadField', request: 1, source: 'Admission', changed: 'spec.template.spec.containers[name=web].image', explanation: 'an admission webhook changed the image' }],
          likelyToFail: false,
        },
      ],
      reasons: [{ reason: 'WorkloadField', request: 1, source: 'Admission', field: 'spec.template.spec.containers[*].image', changed: 'spec.template.spec.containers[name=web].image', explanation: 'an admission webhook changed the image' }],
    });
    open(reviewBackend(proposal(), pv));
    await screen.findByText(/Preview returned/);
    expect(screen.getByText(/will probably fail: the dry run was denied/)).toBeTruthy();
    expect(screen.getByText(/cannot patch deployments/)).toBeTruthy();
    expect(screen.getByText('A mutating admission webhook')).toBeTruthy();
    expect(screen.getAllByText(/an admission webhook changed the image/).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/found after a mutating admission webhook changed the object/).length).toBeGreaterThan(0);
  });

  it('a request to a Secret says why the preview shows no values, names the fields it sets, and shows no value', async () => {
    const withheld = 'kaddie-ui never reads Secrets: it does not read the live object or keep the dry-run answer, so no value is shown.';
    const pv = highRiskPreview({
      requests: [
        { index: 0, resolved: true, dryRun: { ok: true }, diff: [{ path: 'data.password', admission: false }], findings: [], likelyToFail: false, valuesWithheld: withheld },
        { index: 1, resolved: true, dryRun: { ok: true }, diff: [], findings: [], likelyToFail: false, valuesWithheld: withheld },
      ],
    });
    open(reviewBackend(proposal(), pv));
    await screen.findByText(/Preview returned/);
    const [patch, del] = [0, 1].map((i) => within(screen.getByRole('region', { name: `Request ${i + 1} of 2` })));
    expect(patch!.getByRole('note').textContent).toBe(withheld);
    expect(patch!.getByText('data.password')).toBeTruthy();
    expect(patch!.getAllByText('(not shown)')).toHaveLength(2);
    expect(patch!.queryByText('(added)')).toBeNull();
    expect(del!.getByRole('note').textContent).toBe(withheld);
    expect(del!.queryByText(/changes no field/)).toBeNull();
  });

  it('a viewer without update on sreproposals/status sees Execute and Dismiss disabled with the permission named', async () => {
    const b = reviewBackend();
    b.on('POST', SSAR_PATH, (c) => ({ status: { allowed: (c.body as { spec: { resourceAttributes: { resource: string } } }).spec.resourceAttributes.resource !== 'sreproposals' } }));
    open(b);
    await screen.findByText(/Preview returned/);
    await waitFor(() => expect(screen.getAllByText(/Requires update on sreproposals\.kaddie\.org\/status in kaddie-system/).length).toBe(2));
    expect(executeBtn().disabled).toBe(true);
    expect((screen.getByRole('button', { name: 'Dismiss' }) as HTMLButtonElement).disabled).toBe(true);
  });
});

describe('high risk (T11 UI part, T19, UT8, UT20)', () => {
  it('T11 T19 a high-risk proposal keeps Execute and Dismiss, shows the banner with every reason to every viewer, and the agent’s explanation beside it', async () => {
    const p = proposal({ spec: { riskExplanation: 'The image has to change to fix the crash.' } });
    open(reviewBackend(p, highRiskPreview()));
    await ready();
    const banner = screen.getAllByRole('alert').find((a) => a.classList.contains('high-risk-banner')) as HTMLElement;
    expect(banner.textContent).toContain('High risk');
    for (const r of HIGH_RISK_REASONS) expect(banner.textContent).toContain(r.explanation);
    expect(banner.querySelector('.danger-icon')).toBeTruthy();
    expect(screen.getByText('The image has to change to fix the crash.').closest('[data-model-generated="true"]')).toBeTruthy();
    expect((screen.getByRole('button', { name: 'Dismiss' }) as HTMLButtonElement).disabled).toBe(false);
    expect(executeBtn().disabled).toBe(false);
    const r1 = screen.getByRole('region', { name: 'Request 1 of 2' });
    expect(r1.textContent).toContain('High risk');
    expect(r1.textContent).toContain(HIGH_RISK_REASONS[0]!.explanation);
  });

  it('T11 T19 UT20 Execute opens one dialog listing every reason, and only its confirmation sends confirmHighRisk', async () => {
    const b = reviewBackend(proposal(), highRiskPreview());
    b.on('POST', EXECUTE_PATH, EXECUTED);
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const dialog = await screen.findByRole('dialog', { name: 'Confirm a high-risk proposal' });
    expect(screen.getAllByRole('dialog')).toHaveLength(1);
    for (const r of HIGH_RISK_REASONS) expect(dialog.textContent).toContain(r.explanation);
    expect(dialog.textContent).toContain('High risk');
    expect(b.callsTo('POST', EXECUTE_PATH)).toHaveLength(0);
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(b.callsTo('POST', EXECUTE_PATH)).toHaveLength(0);
    fireEvent.click(executeBtn());
    fireEvent.click(await screen.findByRole('button', { name: 'Confirm and execute' }));
    await screen.findByRole('region', { name: 'Execution result' });
    expect(b.callsTo('POST', EXECUTE_PATH)).toHaveLength(1);
    expect(b.callsTo('POST', EXECUTE_PATH)[0]?.body).toMatchObject({ confirmHighRisk: true });
  });

  it('Escape closes the confirmation dialog and sends nothing', async () => {
    const b = reviewBackend(proposal(), highRiskPreview());
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const dialog = await screen.findByRole('dialog');
    fireEvent.keyDown(dialog, { key: 'Escape' });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(b.callsTo('POST', EXECUTE_PATH)).toHaveLength(0);
  });

  it('a Changed verdict that is high risk needs the viewer to confirm again in the dialog', async () => {
    const b = reviewBackend();
    let calls = 0;
    b.on('POST', EXECUTE_PATH, () => {
      calls++;
      return calls === 1 ? { result: 'Changed', preview: highRiskPreview({ previewHash: 'hash-2' }) } : EXECUTED;
    });
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    await screen.findByText(/you will confirm its high risk again/);
    fireEvent.click(screen.getByRole('button', { name: 'I have looked at the new preview' }));
    await waitFor(() => expect(executeBtn().disabled).toBe(false));
    fireEvent.click(executeBtn());
    await screen.findByRole('dialog', { name: 'Confirm a high-risk proposal' });
    expect(b.callsTo('POST', EXECUTE_PATH)).toHaveLength(1);
  });

  const evaluation = () => screen.getByRole('region', { name: 'Evaluation' });

  it('T11 UT20 a directly created proposal with no riskExplanation is flagged from kaddie-ui’s evaluation, before and without any preview, and the preview keeps running', async () => {
    const p = proposal();
    expect(p.spec.riskExplanation).toBeUndefined();
    const b = reviewBackend(p, highRiskPreview(), riskyView(p, HIGH_RISK_REASONS));
    open(b);
    const banner = (await screen.findAllByRole('alert')).find((a) => a.classList.contains('high-risk-banner')) as HTMLElement;
    for (const r of HIGH_RISK_REASONS) expect(banner.textContent).toContain(r.explanation);
    expect(evaluation().textContent).toContain(HIGH_RISK_REASONS[0]!.explanation);
    expect(b.callsTo('GET', proposalPath(NAME))).toHaveLength(1);
    await screen.findByText(/Preview returned/);
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(1);
  });

  it('the agent’s riskExplanation alone flags nothing, and is shown with the other fields under the model badge', async () => {
    const p = proposal({ spec: { riskExplanation: 'I think this is fine' } });
    open(reviewBackend(p));
    await screen.findByText(/Preview returned/);
    expect(document.querySelector('.high-risk-banner')).toBeNull();
    expect(evaluation().textContent).toContain('No protection matched');
    expect(screen.getByText('I think this is fine').closest('[data-model-generated="true"]')).toBeTruthy();
  });

  it.each([
    ['finished', proposal({ status: { execution: { phase: 'Executed', actedBy: 'bob' } } })],
    ['expired', proposal({ created: new Date(Date.now() - 3_600_000).toISOString() })],
  ])('T11 the evaluation section shows the static findings of a %s proposal, which starts no preview', async (_, p) => {
    const b = reviewBackend(p, preview(), riskyView(p, HIGH_RISK_REASONS));
    b.on('GET', '/api/config', configBody(60));
    open(b);
    const banner = await screen.findByRole('alert');
    expect(banner.textContent).toContain('High risk');
    for (const r of HIGH_RISK_REASONS) expect(evaluation().textContent).toContain(r.explanation);
    expect(evaluation().textContent).toContain('Only the static evaluation applies');
    await sleep();
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(0);
    expect(maybeExecute()).toBeNull();
  });

  it('T11 a Halted system starts no preview but the static findings are still shown', async () => {
    const p = proposal();
    const b = reviewBackend(p, preview(), riskyView(p));
    b.on('GET', SRECONFIG_PATH, sreConfig('Halted', { reason: 'incident' }));
    open(b);
    await screen.findByText(/can’t be acted on while the system is Halted/);
    expect(evaluation().textContent).toContain(HIGH_RISK_REASONS[0]!.explanation);
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(0);
  });

  it('a Git proposal whose render failed is high risk, with its reason in plain language', async () => {
    const p = proposal({ spec: { type: 'Git', git: { repository: 'infra', baseSHA: 'a'.repeat(40), edits: [] } }, status: { render: { phase: 'Failed', reason: 'TooLarge' } } });
    delete (p.spec as { api?: unknown }).api;
    open(reviewBackend(p, preview({ canAct: [{ reason: 'GitProposal', explanation: 'x' }], requests: [] }), view(p, { renderFailed: true, highRisk: true })));
    const banner = (await screen.findAllByRole('alert')).find((a) => a.classList.contains('high-risk-banner')) as HTMLElement;
    expect(banner.textContent).toContain('The render failed (TooLarge), and a failed render is high risk.');
    expect(evaluation().textContent).toContain('a failed render is high risk');
  });

  it('a proposal with no finding says nothing matched, and shows no flag', async () => {
    open();
    await screen.findByText(/Preview returned/);
    expect(document.querySelector('.high-risk-banner')).toBeNull();
    expect(evaluation().textContent).toContain('No protection matched, statically or on the dry run.');
  });
});

describe('refusals and states (T19, UT8, UT19, T6.7)', () => {
  const expectNoPreviewNoExecute = async (b: FakeBackend) => {
    await sleep(40);
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(0);
    expect(maybeExecute()).toBeNull();
  };

  it('T19 UT8 an expired proposal starts no preview and shows no Execute, only an explanation', async () => {
    const b = reviewBackend(proposal({ created: new Date(Date.now() - 3_600_000).toISOString() }));
    b.on('GET', '/api/config', configBody(60));
    open(b);
    await screen.findByText(/it expired/);
    await expectNoPreviewNoExecute(b);
  });

  it('T19 UT8 a proposal that already has an outcome starts no preview and shows no Execute', async () => {
    const b = reviewBackend(proposal({ status: { execution: { phase: 'Executed', actedBy: 'bob' } } }));
    open(b);
    await screen.findByText(/it already has an outcome/);
    await expectNoPreviewNoExecute(b);
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();
  });

  it('UT19 T19 Halted: no preview, no Execute and no Dismiss, with the reason', async () => {
    const b = reviewBackend();
    b.on('GET', SRECONFIG_PATH, sreConfig('Halted', { reason: 'incident 42' }));
    open(b);
    await screen.findByText(/can’t be acted on while the system is Halted/);
    expect(screen.getAllByText(/incident 42/).length).toBeGreaterThan(0);
    await expectNoPreviewNoExecute(b);
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();
  });

  it('T19 a missing SREConfig counts as Halted', async () => {
    const b = reviewBackend();
    b.on('GET', SRECONFIG_PATH, kubeNotFound('sreconfig'));
    open(b);
    await screen.findByText(/can’t be acted on while the system is Halted/);
    expect(screen.getAllByText(/SREConfig\/default is missing/).length).toBeGreaterThan(0);
    await expectNoPreviewNoExecute(b);
  });

  it('UT19 a viewer without get on sreconfigs gets no Execute, as in Halted, with the permission named', async () => {
    const b = reviewBackend();
    b.on('GET', SRECONFIG_PATH, kubeForbidden('get', 'sreconfigs', 'kaddie.org'));
    open(b);
    await screen.findByText(/can’t be acted on while the system is Halted/);
    expect(screen.getAllByText('You lack get on sreconfigs.kaddie.org at cluster scope').length).toBeGreaterThan(0);
    expect(screen.getAllByText('kubectl auth can-i get sreconfigs.kaddie.org').length).toBeGreaterThan(0);
    await expectNoPreviewNoExecute(b);
  });

  it('UT19 ExecutionPaused: the preview runs on opening, Execute is disabled with the reason, and Dismiss works', async () => {
    const b = reviewBackend(
      proposal(),
      preview({ canAct: [{ reason: 'ExecutionPaused', explanation: 'Execution is paused.' }] }),
    );
    b.on('GET', SRECONFIG_PATH, sreConfig('ExecutionPaused', { reason: 'maintenance window' }));
    b.on('POST', DISMISS_PATH, { result: 'Dismissed' });
    open(b);
    await screen.findByText(/Preview returned/);
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(1);
    expect(executeBtn().disabled).toBe(true);
    expect(screen.getAllByText(/Execution is paused: maintenance window/).length).toBeGreaterThan(0);
    const dismiss = screen.getByRole('button', { name: 'Dismiss' }) as HTMLButtonElement;
    await waitFor(() => expect(dismiss.disabled).toBe(false));
    fireEvent.click(dismiss);
    fireEvent.click(await screen.findByRole('button', { name: 'Dismiss proposal' }));
    await screen.findByText(/Dismissed\. Nothing was executed/);
    expect(b.callsTo('POST', DISMISS_PATH)[0]?.body).toEqual({ uid: UID });
  });

  it('Dismiss asks for confirmation first and a refusal is explained', async () => {
    const b = reviewBackend();
    b.on('POST', DISMISS_PATH, { result: 'Refused', refusals: [{ reason: 'Expired', explanation: 'The proposal has expired.' }] });
    open(b);
    await ready();
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(await screen.findByRole('dialog', { name: 'Dismiss this proposal' })).toBeTruthy();
    expect(b.callsTo('POST', DISMISS_PATH)).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss proposal' }));
    const alert = await screen.findByText(/Refused\. Nothing was changed/);
    expect(alert.closest('[role="alert"]')?.textContent).toContain('The proposal expired');
  });

  it('T19 a Git proposal has no Execute and no Dismiss control, shows every edit in full, and explains', async () => {
    const git = {
      type: 'Git' as const,
      git: { repository: 'infra', baseSHA: 'a'.repeat(40), edits: [{ path: 'apps/web/values.yaml', operation: 'Edit', oldText: 'replicas: 2', newText: 'replicas: 5' }] },
    };
    const p = proposal({ spec: git, status: { render: { phase: 'Rendered' } } });
    delete (p.spec as { api?: unknown }).api;
    const b = reviewBackend(p, preview({ canAct: [{ reason: 'GitProposal', explanation: 'Git proposals are not executed here.' }], requests: [] }));
    open(b);
    await screen.findByText(/Preview returned/);
    expect(maybeExecute()).toBeNull();
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();
    expect(screen.getAllByText(/A Git proposal is never executed here/).length).toBeGreaterThan(0);
    const edit = screen.getByRole('region', { name: 'Edit 1 of 1' });
    expect(edit.textContent).toContain('apps/web/values.yaml');
    expect(edit.textContent).toContain('replicas: 2');
    expect(edit.textContent).toContain('replicas: 5');
  });

  it.each([
    ['Halted', 'The system is halted'],
    ['ExecutionPaused', 'Execution is paused'],
    ['NotOpen', 'already executed, failed, or dismissed'],
    ['Expired', 'The proposal expired'],
    ['NeedsConfirmation', 'refuses to run it without your confirmation'],
    ['GitProposal', 'never executed here'],
    ['Unresolvable', 'can’t serve one of the requests as written'],
  ])('T19 UT8 the %s refusal is explained in plain language', async (reason, plain) => {
    const b = reviewBackend();
    b.on('POST', EXECUTE_PATH, { result: 'Refused', refusals: [{ reason, explanation: `server says ${reason}` }] });
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const alert = (await screen.findByText(/Refused\. Nothing was changed/)).closest('[role="alert"]') as HTMLElement;
    expect(alert.textContent).toContain(plain);
    expect(alert.textContent).toContain(`server says ${reason}`);
  });

  it('says plainly when the requests ran but the record did not save, and shows the error', async () => {
    const b = reviewBackend();
    b.on('POST', EXECUTE_PATH, { ...EXECUTED, statusRecorded: false, statusError: 'status 409 Conflict: the object has been modified' });
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const alert = (await screen.findByText(/The requests were sent, but the outcome was not saved/)).closest('[role="alert"]') as HTMLElement;
    expect(alert.textContent).toContain('The actions ran');
    expect(alert.textContent).toContain('status 409 Conflict: the object has been modified');
    expect(maybeExecute()).toBeNull();
  });

  it('a BadRequest from execute renders through ErrorNotice with its code and message', async () => {
    const b = reviewBackend();
    b.on('POST', EXECUTE_PATH, apiError(400, 'BadRequest', 'previewHash is required'));
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const alert = (await screen.findByText(/Could not complete the action/)).closest('[role="alert"]') as HTMLElement;
    expect(alert.textContent).toContain('BadRequest');
    expect(alert.textContent).toContain('previewHash is required');
  });

  it('a 403 from the preview (local code Forbidden) renders through ErrorNotice without a Retry', async () => {
    const b = reviewBackend(proposal(), apiError(403, 'Forbidden', 'you may not read this proposal'));
    open(b);
    const alert = (await screen.findByText(/You don't have access to preview this proposal/)).closest('[role="alert"]') as HTMLElement;
    expect(alert.textContent).toContain('Forbidden');
    expect(within(alert).queryByRole('button', { name: 'Retry' })).toBeNull();
  });

  it('a viewer who may not read the proposal gets the missing permission, not a blank page', async () => {
    const b = reviewBackend();
    b.on('GET', proposalPath(NAME), apiError(403, 'Forbidden', 'you are not allowed to read this proposal'));
    open(b);
    expect((await screen.findByText('You lack get on sreproposals.kaddie.org in kaddie-system')).closest('[role="alert"]')).toBeTruthy();
  });

  it('a proposal that does not exist says so', async () => {
    const b = reviewBackend();
    b.on('GET', proposalPath(NAME), apiError(404, 'NotFound', 'no such proposal'));
    open(b);
    expect((await screen.findByText(/Could not read this proposal/)).closest('[role="alert"]')?.textContent).toContain('NotFound');
  });
});

describe('a proposal that stops where a request can’t be checked', () => {
  const STOPPED = {
    result: 'Paused',
    results: [{ index: 0, outcome: 'Succeeded' }],
    stoppedBefore: 1,
    stopReason: 'The dry run of request 2 failed.',
    statusRecorded: true,
  };
  const button = (name: string) => screen.getByRole('button', { name }) as HTMLButtonElement;
  const request = (n: number) => screen.getByRole('region', { name: `Request ${n} of 2` });
  const stopLine = () => screen.queryByText(/Execution will stop before request/);

  async function continueReady() {
    await screen.findByText(/Preview returned for resource version/);
    await waitFor(() => expect(button('Continue').disabled).toBe(false));
  }

  /** A backend whose proposal gains its recorded progress when Execute answers Paused. */
  function stopping(second = {}) {
    let started = false;
    const b = reviewBackend();
    b.on('GET', proposalPath(NAME), () => view(started ? startedProposal() : proposal()));
    b.on('POST', PREVIEW_PATH, () => (started ? startedPreview(second) : secondRequestPreview(second)));
    b.on('POST', EXECUTE_PATH, () => {
      started = true;
      return STOPPED;
    });
    return b;
  }

  it('a stop reloads, previews again, moves focus to an alert with the request and reason, and offers Continue and Stop here', async () => {
    const b = stopping();
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const alert = (await screen.findByText('Stopped before request 2.')).closest('[role="alert"]') as HTMLElement;
    expect(alert.textContent).toContain('The dry run of request 2 failed. It needs your approval before it runs.');
    await waitFor(() => expect(document.activeElement).toBe(alert));
    await continueReady();
    expect(b.callsTo('GET', proposalPath(NAME))).toHaveLength(2);
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(2);
    expect(button('Stop here').disabled).toBe(false);
    expect(maybeExecute()).toBeNull();
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();
    expect(screen.queryByRole('region', { name: 'Execution result' })).toBeNull();
  });

  it('opening a started proposal marks the applied request with no preview of it, and Continue sends the new hash', async () => {
    const b = reviewBackend(startedProposal(), startedPreview());
    b.on('POST', EXECUTE_PATH, EXECUTED);
    open(b);
    await continueReady();
    const status = screen.getByRole('region', { name: 'Status' });
    expect(status.textContent).toContain('Waiting for you: 1 of 2 applied');
    expect(status.textContent).toContain('Request 1 of 2 was applied. Nothing else runs until you continue.');
    expect(within(request(1)).getByText('Applied.')).toBeTruthy();
    expect(request(1).textContent).not.toMatch(/Dry run|checked|changes no field/);
    expect(within(request(1)).queryByRole('table')).toBeNull();
    expect(within(request(2)).getByText('Dry run succeeded.')).toBeTruthy();
    expect(stopLine()).toBeNull();
    fireEvent.click(button('Continue'));
    await screen.findByRole('region', { name: 'Execution result' });
    expect(b.callsTo('POST', EXECUTE_PATH)[0]?.body).toEqual({ uid: UID, resourceVersion: '101', previewHash: 'hash-2', confirmHighRisk: false });
  });

  it('keeps Continue off while the next request can’t be checked, and Check again turns it on once it can', async () => {
    let fixed = false;
    const b = reviewBackend(startedProposal());
    b.on('POST', PREVIEW_PATH, () => startedPreview(fixed ? {} : NOT_CHECKED));
    open(b);
    await screen.findByText(/Preview returned/);
    expect(request(2).textContent).toContain('Couldn’t be checked yet. Server says (404 NotFound): namespaces "new" not found');
    expect(within(request(2)).getByText('Execution stops before this request so you can check it.')).toBeTruthy();
    expect(request(2).textContent).not.toContain('changes no field');
    expect(screen.getByText(/Request 2 couldn’t be checked yet\. Continue turns on when it can be\./)).toBeTruthy();
    await waitFor(() => expect(button('Stop here').disabled).toBe(false));
    await sleep();
    expect(button('Continue').disabled).toBe(true);
    button('Check again').focus();
    fireEvent.click(button('Check again'));
    expect(document.activeElement).toBe(button('Check again'));
    await waitFor(() => expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(2));
    await screen.findByText(/Request 2 couldn’t be checked yet\. Continue/);
    expect(document.activeElement).toBe(button('Check again'));
    fixed = true;
    fireEvent.click(button('Check again'));
    await continueReady();
    expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('region', { name: 'Actions' }));
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(3);
  });

  it('says before executing that it will stop before a request that can’t be checked', async () => {
    const b = reviewBackend(proposal(), secondRequestPreview(NOT_CHECKED, { highRisk: true, reasons: HIGH_RISK_REASONS }));
    open(b);
    await ready();
    expect(stopLine()?.textContent).toBe('Execution will stop before request 2 so you can check it.');
    fireEvent.click(executeBtn());
    const dialog = await screen.findByRole('dialog');
    expect(dialog.textContent).toContain('stops before request 2');
    expect(dialog.textContent).not.toContain('executes every request');
  });

  it('says nothing about stopping when every later request is checked, even if the first is not', async () => {
    const [first, second] = preview().requests;
    open(reviewBackend(proposal(), preview({ requests: [{ ...first!, ...NOT_CHECKED }, second!] })));
    await ready();
    expect(stopLine()).toBeNull();
    expect(request(1).textContent).toContain('Dry run failed (404 NotFound)');
  });

  it('Stop here says what stays applied, and a Stopped answer says so', async () => {
    let stopped = false;
    const b = reviewBackend(startedProposal(), startedPreview());
    b.on('GET', proposalPath(NAME), () =>
      view(startedProposal(stopped ? { status: { execution: { phase: 'PartiallyExecuted', results: [{ index: 0, outcome: 'Succeeded' }] } } } : {})),
    );
    b.on('POST', DISMISS_PATH, () => {
      stopped = true;
      return { result: 'Stopped' };
    });
    open(b);
    await continueReady();
    fireEvent.click(button('Stop here'));
    const dialog = await screen.findByRole('dialog', { name: 'Stop here' });
    expect(dialog.textContent).toContain('Request 1 of 2 stays applied. Nothing is rolled back, and the rest will never run.');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop here' }));
    await screen.findByText('Stopped. Requests already applied stay applied.');
    expect(b.callsTo('POST', DISMISS_PATH)[0]?.body).toEqual({ uid: UID });
    await screen.findByText(/already has an outcome/);
    expect(screen.queryByRole('button', { name: 'Continue' })).toBeNull();
  });

  it('a stop whose progress was not saved shows that error and offers no action', async () => {
    const b = reviewBackend();
    b.on('POST', EXECUTE_PATH, { ...STOPPED, statusRecorded: false, statusError: 'status 409 Conflict' });
    open(b);
    await ready();
    fireEvent.click(executeBtn());
    const alert = (await screen.findByText(/The requests were sent, but the outcome was not saved/)).closest('[role="alert"]') as HTMLElement;
    expect(alert.textContent).toContain('status 409 Conflict');
    const result = screen.getByRole('region', { name: 'Execution result' }).textContent;
    expect(result).toContain('stopped before request 2');
    expect(result).toContain('Why it stopped: The dry run of request 2 failed.');
    expect(screen.queryByRole('region', { name: 'Actions' })).toBeNull();
    await sleep();
    expect(b.callsTo('POST', PREVIEW_PATH)).toHaveLength(1);
  });

  it('a started proposal past its expiry can still be continued or stopped', async () => {
    const b = reviewBackend(startedProposal({ created: new Date(Date.now() - 3_600_000).toISOString() }), startedPreview());
    b.on('GET', '/api/config', configBody(60));
    open(b);
    await continueReady();
    expect(button('Stop here').disabled).toBe(false);
    expect(screen.queryByText(/it expired/)).toBeNull();
    expect(screen.getByRole('region', { name: 'Status' }).textContent).not.toContain('expire after');
  });
});

describe('accessibility (WCAG 2.1 AA, ui §11)', () => {
  async function violations(container: HTMLElement) {
    const results = await axe.run(container, {
      runOnly: { type: 'tag', values: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'] },
      // jsdom has no layout or paint, so contrast can't be computed here; the Playwright check covers it.
      rules: { 'color-contrast': { enabled: false } },
    });
    return results.violations.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(' ')).join('; ')})`);
  }

  it('WCAG 2.1 AA: the review view of a high-risk proposal with its preview has no automated violations', async () => {
    const p = proposal({ spec: { riskExplanation: 'needed' } });
    const { container } = open(reviewBackend(p, highRiskPreview()));
    await ready();
    expect(await violations(container)).toEqual([]);
  });

  it('WCAG 2.1 AA: the review view of a started proposal waiting on a request has no automated violations', async () => {
    const { container } = open(reviewBackend(startedProposal(), startedPreview(NOT_CHECKED)));
    await screen.findByRole('button', { name: 'Check again' });
    await waitFor(() => expect((screen.getByRole('button', { name: 'Stop here' }) as HTMLButtonElement).disabled).toBe(false));
    expect(await violations(container)).toEqual([]);
  });

  it('WCAG 2.1 AA: the review view with the confirmation dialog open has no automated violations', async () => {
    const { container } = open(reviewBackend(proposal(), highRiskPreview()));
    await ready();
    fireEvent.click(executeBtn());
    await screen.findByRole('dialog');
    expect(await violations(container)).toEqual([]);
  });

  it('WCAG 2.1 AA: the review view of a refused proposal has no automated violations', async () => {
    const b = reviewBackend();
    b.on('GET', SRECONFIG_PATH, kubeForbidden('get', 'sreconfigs', 'kaddie.org'));
    const { container } = open(b);
    await screen.findByText(/can’t be acted on while the system is Halted/);
    expect(await violations(container)).toEqual([]);
  });

  it('the confirmation dialog moves focus in, keeps Tab inside, and returns focus to Execute', async () => {
    open(reviewBackend(proposal(), highRiskPreview()));
    await ready();
    executeBtn().focus();
    fireEvent.click(executeBtn());
    const dialog = await screen.findByRole('dialog');
    expect(document.activeElement).toBe(dialog);
    const confirm = within(dialog).getByRole('button', { name: 'Confirm and execute' });
    confirm.focus();
    fireEvent.keyDown(confirm, { key: 'Tab' });
    expect(dialog.contains(document.activeElement)).toBe(true);
    expect(document.activeElement).toBe(within(dialog).getByRole('button', { name: 'Cancel' }));
    fireEvent.keyDown(dialog, { key: 'Escape' });
    await waitFor(() => expect(document.activeElement).toBe(executeBtn()));
  });
});

describe('dependents of many targets (M4)', () => {
  it('reads the dependents graphs a few at a time, however many objects the proposal changes', async () => {
    const requests = Array.from({ length: 40 }, (_, i) => ({ verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: `web-${i}`, patchType: 'application/merge-patch+json', body: BODY_A }));
    const p = proposal({ spec: { api: { requests } } });
    const b = reviewBackend(p);
    let inFlight = 0;
    let peak = 0;
    const done: string[] = [];
    b.on('GET', /^\/api\/resources\/apps\/v1\/deployments\/prod\/([^/]+)\/graph$/, async (c) => {
      peak = Math.max(peak, ++inFlight);
      await new Promise((r) => setTimeout(r, 2));
      inFlight--;
      done.push(c.params[0]!);
      const node = { group: 'apps', version: 'v1', resource: 'deployments', kind: 'Deployment', namespace: 'prod', name: c.params[0]!, state: 'ok' };
      return { root: node, owners: [], controlled: [], services: [], podDisruptionBudgets: [], horizontalPodAutoscalers: [], gaps: [] };
    });
    open(b);
    await waitFor(() => expect(done).toHaveLength(40), { timeout: 5000 });
    expect(peak).toBeLessThanOrEqual(6);
    expect(peak).toBeGreaterThan(1);
  });
});
