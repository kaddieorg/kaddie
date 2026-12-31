/* What one SRETrigger says on Settings, Triggers, and what the page's buttons ask Kaddie for. Pure. */
import type { TriggerItem } from '../api/k8s';
import type { RunState } from '../data';
import { markOf, type Mark } from '../data/ownership';

/** The trigger the chart installs and removes itself (charts/kaddie, rules.trigger-seed). */
const OWN = 'proposal-outcome';

/* status.suppressedToday counts matches that started nothing, by the reason kaddie-sessions gives. The words are fixed. */
const HELD: Readonly<Record<string, string>> = {
  Cooldown: 'still in its quiet time',
  Budget: 'the daily limit for triggers was reached',
  Halted: 'Kaddie was halted',
  SessionGone: 'the session to resume was deleted',
  InstanceLimit: 'too many objects matched at once',
  MissingName: 'the match had no name',
};

export function triggerOf(item: TriggerItem) {
  const { metadata, spec = {}, status = {} } = item;
  const { watch, schedule, webhook } = spec;
  return {
    name: metadata.name,
    mode: spec.mode === 'Active' ? ('Active' as const) : ('Shadow' as const),
    invalid: status.conditions?.find((c) => c.type === 'Valid' && c.status === 'False') ?? null,
    goal: spec.session?.goal ?? '',
    resumes: spec.session?.resume === 'ProposalSession',
    own: metadata.name === OWN,
    mark: markOf(item, { group: 'kaddie.org', kind: 'SRETrigger' }),
    cron: schedule?.cron ?? '',
    zone: schedule?.timezone || 'UTC',
    path: webhook?.path ?? '',
    watches: watch?.resource ?? '',
    when: watch?.when ?? webhook?.when ?? '',
    hold: watch?.for ?? '',
    cooldown: spec.controls?.cooldown ?? '',
    today: status.firedToday ?? 0,
    firing: status.firingInstances ?? 0,
    held: Object.entries(status.suppressedToday ?? {})
      .filter(([, n]) => n > 0)
      .map(([reason, n]) => ({ reason: HELD[reason] ?? reason, times: n })),
  };
}

export type Trigger = ReturnType<typeof triggerOf>;

/** Follows a request about an object that is deployed from git, or '' when it is not. */
export const inGit = (what: string, mark: Mark | null) => (mark ? ` ${what} is deployed from git, so propose the change to its manifest.` : '');

/** Left open, for the person to say what should change. */
export const editAsk = (t: Trigger) => `${t.invalid ? 'Fix' : 'Change'} the trigger ${t.name}: `;

/** Asks for the mode the trigger is not in. */
export const modeAsk = (t: Trigger) => `${t.mode === 'Shadow' ? `Activate the trigger ${t.name}` : `Move the trigger ${t.name} to shadow mode`}.${inGit('It', t.mark)}`;

export const deleteAsk = (t: Trigger) => `Delete the trigger ${t.name}.${inGit('It', t.mark)}`;

/** Asks for the other side of Automatic sessions. */
export const automaticAsk = ({ triggersPaused, mark }: RunState) =>
  `${triggersPaused ? 'Turn automatic sessions on' : 'Pause automatic sessions'}.${inGit('SREConfig default', mark)}`;

/** Oldest first, so a new trigger joins at the end. */
export function inOrder(triggers: readonly TriggerItem[]): TriggerItem[] {
  const made = (t: TriggerItem) => String(t.metadata.creationTimestamp ?? '');
  return [...triggers].sort((a, b) => made(a).localeCompare(made(b)) || a.metadata.name.localeCompare(b.metadata.name));
}
