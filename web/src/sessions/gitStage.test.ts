import { expect, it } from 'vitest';

import type { LiveProposal } from '../api/k8s';
import { gitStage, type GitStage } from './gitStage';

const CREATED = Date.parse('2026-12-01T10:00:00Z');
const HOUR = 3600;
const acted = (phase: string) => ({ phase, actedBy: 'sam@example.com' });
const pushFailure = { reason: 'BaseTooOld' };

/* The proposal expires at age HOUR. */
const cases: [what: string, status: LiveProposal['status'], stage: GitStage, age?: number, expirySeconds?: number][] = [
  ['merged, past its expiry', { approval: acted('ReadyForPR'), pr: { state: 'Merged' } }, 'merged', HOUR],
  ['closed', { approval: acted('ReadyForPR'), pr: { state: 'Closed' } }, 'closed'],
  ['open, with an older push failure', { approval: acted('ReadyForPR'), pr: { state: 'Open' }, pushFailure }, 'open'],
  ['push failed', { approval: acted('ReadyForPR'), pushFailure }, 'notopened'],
  ['dismissed, past its expiry', { render: { phase: 'Rendered' }, approval: acted('Dismissed') }, 'dismissed', HOUR],
  ['approved', { render: { phase: 'Rendered' }, approval: acted('ReadyForPR') }, 'opening'],
  ['approved, past its expiry', { render: { phase: 'Rendered' }, approval: acted('ReadyForPR') }, 'opening', HOUR],
  ['unknown approval phase', { render: { phase: 'Rendered' }, approval: acted('Later') }, 'opening'],
  ['pull request without a state', { pr: { number: 7 } }, 'opening'],
  ['pull request in an unknown state', { pr: { state: 'Draft' } }, 'opening'],
  ['rendered, at its expiry', { render: { phase: 'Rendered' } }, 'expired', HOUR],
  ['rendered, just before its expiry', { render: { phase: 'Rendered' } }, 'review', HOUR - 1],
  ['old, with no expiry configured', { render: { phase: 'Rendered' } }, 'review', 1000 * HOUR, 0],
  ['unrenderable', { render: { phase: 'Unrenderable' } }, 'review'],
  ['render failed', { render: { phase: 'Failed' } }, 'review'],
  ['waiting for a person', { render: { phase: 'Waiting', reason: 'NoGitCredential' } }, 'rendering'],
  ['waiting, at its expiry', { render: { phase: 'Waiting', reason: 'NoGitCredential' } }, 'expired', HOUR],
  ['unknown render phase', { render: { phase: 'Partial' } }, 'review'],
  ['render without a phase', { render: {} }, 'rendering'],
  ['no status', undefined, 'rendering'],
];

it.each(cases)('%s', (_, status, stage, age = 0, expirySeconds = HOUR) => {
  const p: LiveProposal = {
    metadata: { name: 'p', uid: 'u', creationTimestamp: new Date(CREATED).toISOString() },
    spec: { type: 'Git' },
    ...(status ? { status } : {}),
  };
  expect(gitStage(p, expirySeconds, CREATED + age * 1000)).toBe(stage);
});
