/* Settings, Limits: which limits there are, where each lives, how its value reads and what its Change button
   writes. The keys are those the chart renders into config.yaml of kaddie-sessions and kaddie-agent, and the quota
   it creates. */
import { obj, type Obj } from '../api/decode';

export type LimitSource = 'kaddie-sessions' | 'kaddie-agent' | 'quota';

export interface Limit {
  key: string;
  label: string;
  sub: string;
  source: LimitSource;
  /** The key of config.yaml, or the field of the ResourceQuota. */
  path: string;
  /** The other ConfigMaps the chart renders the same value into. */
  also?: readonly string[];
  /** How 0 reads. */
  zero?: string;
  unit?: string;
  /** How an absent or null value reads. */
  unset?: string;
}

export interface LimitGroup {
  name: string;
  sub: string;
  limits: readonly Limit[];
}

export const LIMIT_GROUPS: readonly LimitGroup[] = [
  {
    name: 'Sessions',
    sub: 'A session that would pass a limit waits, or is refused with the reason.',
    limits: [
      { key: 'concurrent', source: 'kaddie-sessions', path: 'budgets.global.maxConcurrentRuns', label: 'Runs at the same time', sub: 'Further runs wait in a queue.' },
      { key: 'starts', source: 'kaddie-sessions', path: 'quotas.human.startsPerHour', label: 'Sessions one person can start in an hour', sub: 'Past this, a new session is refused until the hour is over.' },
      { key: 'triggered', source: 'kaddie-sessions', path: 'budgets.global.triggered.maxRunsPerDay', label: 'Runs started by triggers in a day', sub: 'Past this, triggers are held back until the next day (UTC).' },
      { key: 'retention', source: 'kaddie-sessions', path: 'retentionDays', label: 'Days a session is kept after its last activity', sub: 'Unset keeps every session.', unit: 'days', unset: 'Forever' },
      { key: 'waits', source: 'kaddie-agent', path: 'budgets.maxWaits', label: 'Waits in a row', sub: 'Kaddie can end a run and look again later. Past this, it reports and stops until a new message or trigger.', zero: 'Off' },
      { key: 'wait', source: 'kaddie-agent', path: 'budgets.maxWait', label: 'Longest wait', sub: '' },
    ],
  },
  {
    name: 'Each run',
    sub: 'A run that reaches one of these stops and says which.',
    limits: [
      { key: 'turns', source: 'kaddie-agent', path: 'budgets.maxTurns', label: 'Turns', sub: '' },
      { key: 'calls', source: 'kaddie-agent', path: 'budgets.maxToolCalls', label: 'Tool calls', sub: '' },
      { key: 'clock', source: 'kaddie-agent', path: 'budgets.wallClock', label: 'Time', sub: '' },
      { key: 'proposals', source: 'kaddie-agent', path: 'budgets.maxProposals', label: 'Changes drafted', sub: '' },
      { key: 'reads', source: 'kaddie-agent', path: 'budgets.maxReadProposals', label: 'Access requests drafted', sub: '' },
    ],
  },
  {
    name: 'Proposal retention',
    sub: 'Changes that Kaddie proposes are kept in your K8s store. These settings help you control how long and how many are kept at once.',
    limits: [
      {
        key: 'expiry',
        source: 'kaddie-sessions',
        path: 'proposals.expirySeconds',
        label: 'Open changes expire after',
        sub: 'An expired change can’t be applied, and counts as closed from then on.',
        unit: 'seconds',
        zero: 'Never',
        also: ['kaddie-tools', 'kaddie-ui'],
      },
      { key: 'keep', source: 'kaddie-sessions', path: 'proposalRetention.retention', label: 'Closed changes are deleted after', sub: 'Counted from when a change is applied, dismissed, fails or expires.' },
      { key: 'stored', source: 'quota', path: 'spec.hard[count/sreproposals.kaddie.org]', label: 'Changes kept in the cluster', sub: 'Open and closed changes both count. At the limit Kaddie can’t draft another.' },
    ],
  },
];

/** A limit's value as it is written, or null where it is unset. */
export type LimitValue = number | string | null;

export function valueAt(config: Obj, path: string): LimitValue {
  let at: unknown = config;
  for (const key of path.split('.')) at = obj(at)[key];
  return typeof at === 'number' || typeof at === 'string' ? at : null;
}

/** A Go duration in hours reads as days when it is a whole number of at least two of them. */
export function limitText(limit: Limit, value: LimitValue): string {
  if (value === null) return limit.unset ?? 'Not set';
  if (value === 0 && limit.zero) return limit.zero;
  if (typeof value === 'number') return `${value.toLocaleString('en-US')}${limit.unit ? ` ${limit.unit}` : ''}`;
  const hours = /^(\d+)h(0m0s)?$/.exec(value)?.[1];
  return hours && Number(hours) >= 48 && Number(hours) % 24 === 0 ? `${Number(hours) / 24} days` : value;
}

/** Follows the new value in the request when the object the limit lives in is deployed from git. */
export const LIMIT_IN_GIT = '. It is deployed from git, so propose the change to the chart’s values.';

/** What Change writes into the message box: the limit's name, its path, where it lives and its value now. */
export function limitAsk(limit: Limit, value: LimitValue): string {
  const where = limit.also
    ? `ConfigMaps ${[limit.source, ...limit.also].map((name) => `kaddie-system/${name}`).join(', ')}`
    : limit.source === 'quota'
      ? 'ResourceQuota kaddie-system/kaddie-proposals'
      : `ConfigMap kaddie-system/${limit.source}`;
  return `Change the limit “${limit.label}” (${limit.path} in the ${where}), now ${value === null ? 'unset' : value}, to `;
}
