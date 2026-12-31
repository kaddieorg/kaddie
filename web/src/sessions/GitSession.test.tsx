import { fireEvent, waitFor } from '@testing-library/react';
import { expect, it } from 'vitest';

import type { LiveProposal } from '../api/k8s';
import { basicRecords, defaultBackend, renderApp, serveSession, SESSION_ID, sseStream, summary } from '../test/harness';

const NAME = 'api-memory';
const render = {
  phase: 'Rendered',
  requests: [{ verb: 'patch', apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: 'api', patchType: 'application/merge-patch+json', body: '{"spec":{"replicas":3}}' }],
};
const approval = { phase: 'ReadyForPR', actedBy: 'sam', actedAt: new Date().toISOString() };
const pr = (state: string) => ({ render, approval, pr: { state, number: 41 } });

const DISMISS = 'Dismiss its open change first.';
const STILL_OPEN = 'Its pull request is still open.';
const REVIEW = '1 change to review';
const HOUR = 3600;
const CONFIG = {
  issuer: 'https://issuer.test',
  clientID: 'kaddie-ui',
  scopes: ['openid'],
  authorizationEndpoint: 'https://issuer.test/authorize',
  endSession: true,
  inboxRefreshSeconds: 30,
  maxConcurrentPreviews: 8,
  clientErrorReporting: false,
  proposalExpirySeconds: HOUR,
  version: 'test',
};

/* `why` is what holds Delete back, and `row` what the session's row in the list says. */
it.each<[stage: string, status: LiveProposal['status'], details: string, why: string | null, row: string | null, age?: number]>([
  ['rendering', {}, 'Waiting for review', DISMISS, REVIEW],
  ['in review', { render }, '2 to 3 · Waiting for review', DISMISS, REVIEW],
  ['opening', { render, approval }, '2 to 3 · Opening pull request', STILL_OPEN, null],
  ['open', pr('Open'), '2 to 3 · Pull request open', STILL_OPEN, 'Pull request open'],
  ['not opened', { render, approval, pushFailure: { reason: 'BaseTooOld' } }, 'Pull request not opened', null, null],
  ['merged', pr('Merged'), 'Merged', null, null],
  ['closed', pr('Closed'), 'Pull request closed', null, null],
  ['dismissed', { render, approval: { ...approval, phase: 'Dismissed' } }, 'Dismissed', null, null],
  ['expired', { render }, 'Expired', null, null, HOUR],
])('says in Details and in the list where a Git change is: %s', async (_, status, details, why, row, age = 0) => {
  const view = {
    proposal: {
      metadata: { name: NAME, uid: 'uid-g', resourceVersion: '1', creationTimestamp: new Date(Date.now() - age * 1000).toISOString() },
      spec: { type: 'Git', sessionId: SESSION_ID, git: { repository: 'config', edits: [{ operation: 'Edit', path: 'values.yaml', oldText: '2', newText: '3' }] } },
      status,
    },
    static: [],
    renderFailed: false,
    highRisk: false,
  };
  const s = summary({ proposals: [NAME] });
  const b = defaultBackend().on('GET', '/api/config', CONFIG).on('GET', '/api/sessions', { sessions: [s] });
  serveSession(b, { summary: s, records: basicRecords() });
  b.on('GET', `/api/sessions/${SESSION_ID}/follow`, (c) => sseStream(c.signal).response)
    .on('GET', '/api/proposals', { items: [view] })
    .on('GET', `/api/proposals/${NAME}`, view)
    .on('POST', `/api/proposals/${NAME}/preview`, {
      name: NAME,
      uid: 'uid-g',
      resourceVersion: '1',
      canAct: [],
      static: [],
      requests: [],
      highRisk: false,
      reasons: [],
      previewHash: 'h',
      git: {
        render,
        requests: [{ index: 0, diff: [{ path: 'spec.replicas', before: 2, after: 3, admission: false }], findings: [], live: { state: 'AsExpected', noEffect: false, liveOnly: [] } }],
        liveDiffers: 0,
        canDismiss: [],
      },
    })
    .on('GET', '/api/k8s/api/v1', { resources: [] })
    .on('GET', '/api/k8s/apis', { groups: [] });
  renderApp({ path: `/sessions/${SESSION_ID}`, backend: b });

  const find = (selector: string) => document.querySelector<HTMLElement>(selector);
  await waitFor(() => expect(find('[data-do="det"]')).toBeTruthy());
  fireEvent.click(find('[data-do="det"]')!);
  await waitFor(() => expect(find(`[data-do="prop:${NAME}"] small`)?.textContent).toBe(details));

  const remove = find(`[data-do="del:${SESSION_ID}"]`) as HTMLButtonElement;
  await waitFor(() => expect(remove.disabled).toBe(why !== null));
  expect(remove.parentElement!.querySelector('.soft')?.textContent ?? null).toBe(why);
  expect(find(`[data-do="sess:${SESSION_ID}"] .ss`)?.textContent ?? null).toBe(row);
});
