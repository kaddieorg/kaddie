/* The words the Feed makes from fields. Changes are named by sessions/changeWords.ts, which the change block uses
   too. */
import type { RepositoryRequest } from '../api/exec';
import { markWords, type Mark } from '../data/ownership';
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

/** Beside an open repository request, when a reconciler deploys Kaddie's settings from git. */
export function syncNote(mark: Mark, action: RepositoryRequest['action']): string {
  const [undone, kept] =
    action === 'Add'
      ? ['remove this entry', 'adds it to the manifest, or tells you that it has to be added there by hand']
      : ['undo this change', 'makes it in the manifest, or tells you that it has to be made there by hand'];
  return `${markWords(mark)} deploys Kaddie’s settings from git, so a sync may ${undone}. Once this is applied, Kaddie drafts a pull request that ${kept}.`;
}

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
