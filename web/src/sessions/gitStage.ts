/* The stage of a change that goes through a pull request, from the live SREProposal alone. */
import type { LiveProposal, RenderStatus } from '../api/k8s';
import type { IconName } from '../ui/icons';

export type GitStage = 'rendering' | 'review' | 'opening' | 'notopened' | 'open' | 'merged' | 'closed' | 'dismissed' | 'expired';

/** Whether a render has an outcome. One that waits has none until a person fixes what its reason names. */
export const isRendered = (render: RenderStatus | undefined): boolean => !!render?.phase && render.phase !== 'Waiting';

/** The stage of `p`, a proposal of type Git. */
export function gitStage(p: LiveProposal, expirySeconds: number, now: number): GitStage {
  const { render, approval, pr, pushFailure } = p.status ?? {};
  if (pr?.state === 'Merged') return 'merged';
  if (pr?.state === 'Closed') return 'closed';
  if (pr?.state === 'Open') return 'open';
  if (pushFailure) return 'notopened';
  if (approval?.phase === 'Dismissed') return 'dismissed';
  // A pull request in no known state may not be acted on or linked to.
  if (approval?.phase || pr) return 'opening';
  if (expirySeconds > 0 && now >= Date.parse(p.metadata.creationTimestamp ?? '') + expirySeconds * 1000) return 'expired';
  return isRendered(render) ? 'review' : 'rendering';
}

const PULL_REQUEST_STAGES = ['opening', 'notopened', 'open', 'merged', 'closed'] as const;
export type PullRequestStage = (typeof PULL_REQUEST_STAGES)[number];

/** Whether someone approved the change, so that it has a pull request or waits for one. */
export const isApproved = (stage: GitStage): stage is PullRequestStage => PULL_REQUEST_STAGES.some((s) => s === stage);

interface StageLook {
  strip: string;
  icon: IconName;
  tone: 'ask' | 'ok' | 'calm' | 'bad';
  /** The stage in Details. */
  details: string;
  /** The merge and the sync are still to come. */
  ahead: boolean;
  /** The session that drafted the change may not be deleted yet. */
  held: boolean;
}

export const GIT_STAGES: Record<GitStage, StageLook> = {
  rendering: { strip: 'Change to review', icon: 'edit', tone: 'ask', details: 'Waiting for review', ahead: true, held: true },
  review: { strip: 'Change to review', icon: 'edit', tone: 'ask', details: 'Waiting for review', ahead: true, held: true },
  opening: { strip: 'Opening pull request', icon: 'spin', tone: 'calm', details: 'Opening pull request', ahead: true, held: true },
  notopened: { strip: 'Pull request not opened', icon: 'bad', tone: 'bad', details: 'Pull request not opened', ahead: false, held: false },
  open: { strip: 'Pull request open', icon: 'clock', tone: 'ask', details: 'Pull request open', ahead: true, held: true },
  merged: { strip: 'Pull request merged', icon: 'check', tone: 'calm', details: 'Merged', ahead: false, held: false },
  closed: { strip: 'Pull request closed', icon: 'close', tone: 'calm', details: 'Pull request closed', ahead: false, held: false },
  dismissed: { strip: 'Change dismissed', icon: 'close', tone: 'calm', details: 'Dismissed', ahead: false, held: false },
  expired: { strip: 'Change expired', icon: 'clock', tone: 'calm', details: 'Expired', ahead: false, held: false },
};
