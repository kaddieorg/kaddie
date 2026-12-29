/* The words the Feed makes from fields. Changes are named by sessions/changeWords.ts, which the change block uses
   too. */
import type { RepositoryRequest } from '../api/exec';
import type { FeedItem, LastLook, Signal } from './feed';
import { plural } from '../ui/words';
import { when } from '../sessions/time';

const REASONS: Record<string, string> = {
  Unhealthy: 'Health check failing on',
  BackOff: 'A container keeps failing in',
  FailedScheduling: 'No node has room for',
  FailedMount: 'A volume can’t be mounted for',
  ProvisioningFailed: 'No volume can be made for',
  FailedGetResourceMetric: 'The autoscaler can’t read the usage of',
  Evicted: 'A pod was evicted from',
  FailedCreate: 'Pods can’t be created for',
};

export function warningHead(w: Signal): string {
  if (w.source === 'shadow') return `${w.owner.name} matched ${w.trigger}`;
  return `${REASONS[w.reason] ?? `${w.reason} on`} ${w.owner.name}`;
}

export function lookedLine(look: LastLook | null, now: number): string {
  if (!look) return 'Kaddie hasn’t looked at this since it began.';
  const ago = when(look.endedAt, now).toLowerCase();
  return look.completed ? `Kaddie last looked at this ${ago}.` : `Kaddie started looking at this ${ago} but didn’t finish.`;
}

const BROKEN: Record<string, string> = {
  InvalidExpression: 'Its condition has a mistake in it.',
  Unreadable: 'Kaddie isn’t allowed to read what it watches.',
};

export const brokenLine = (reason: string): string => `${BROKEN[reason] ?? 'Its settings aren’t valid.'} It won’t match anything until someone fixes it.`;

export const repositoryHead = (r: RepositoryRequest): string => `${r.action === 'Add' ? 'Register the repository' : 'Set the deploy paths of'} ${r.name}`;

/** By status.pushFailure.reason (pkg/gitpush). */
const PUSH_FAILED: Record<string, string> = {
  BaseTooOld: 'The branch moved on.',
  EditsDontApply: 'The edits no longer fit the files.',
  TreeMismatch: 'What would be pushed is not what was reviewed.',
  TooLarge: 'It is too large for one pull request.',
};

export const pushFailedLine = (reason: string): string => PUSH_FAILED[reason] ?? (reason ? `${reason}.` : 'No reason was given.');

/** What "Ask Kaddie for a new change" sends when no pull request was opened. */
export const REDO_PULL_REQUEST = 'The pull request wasn’t opened. Draft a new change.';

export const times = (count: number): string => plural(count, 'time');

/**
 * What "Investigate", "Investigate again" and the chat button write in the message box. These messages are a
 * contract with the agent.
 */
export function askText(item: Extract<FeedItem, { kind: 'warning' | 'broken' }>): string {
  if (item.kind === 'broken') return `Fix the trigger ${item.trigger}: `;
  const { kind, namespace, name } = item.signal.owner;
  return `Investigate ${kind} ${namespace ? `${namespace}/` : ''}${name}${item.looked?.completed ? ' again' : ''}: `;
}
