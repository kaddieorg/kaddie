/* What one SRETrigger says on Settings, Triggers. Pure. */
import type { TriggerItem } from '../api/k8s';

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

export function triggerOf({ metadata, spec = {}, status = {} }: TriggerItem) {
  const { watch, schedule, webhook } = spec;
  return {
    name: metadata.name,
    mode: spec.mode === 'Active' ? ('Active' as const) : ('Shadow' as const),
    invalid: status.conditions?.find((c) => c.type === 'Valid' && c.status === 'False') ?? null,
    goal: spec.session?.goal ?? '',
    resumes: spec.session?.resume === 'ProposalSession',
    own: metadata.name === OWN,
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

/** Oldest first, so a new trigger joins at the end. */
export function inOrder(triggers: readonly TriggerItem[]): TriggerItem[] {
  const made = (t: TriggerItem) => String(t.metadata.creationTimestamp ?? '');
  return [...triggers].sort((a, b) => made(a).localeCompare(made(b)) || a.metadata.name.localeCompare(b.metadata.name));
}
