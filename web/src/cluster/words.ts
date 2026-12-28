/* Every sentence the Cluster page's model writes, in one place. */
import { MAX_TAIL_LINES } from '../api/resources';
import { dayOf } from '../sessions/time';
import { plural } from '../ui/words';

/** "Deployments", "3 Ingresses", "Policies". */
export function kindsWord(kind: string, n?: number): string {
  const many = /s$/.test(kind) ? `${kind}es` : /y$/.test(kind) ? `${kind.slice(0, -1)}ies` : `${kind}s`;
  return n === undefined ? many : `${n} ${n === 1 ? kind : many}`;
}

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** "Just now", "5 min ago", "2 hours ago", "Yesterday", "9 days ago". */
export function ago(at: number, now: number): string {
  const past = Math.max(0, now - at);
  if (past < MINUTE) return 'Just now';
  if (past < HOUR) return `${Math.floor(past / MINUTE)} min ago`;
  if (past < DAY) return `${plural(Math.floor(past / HOUR), 'hour')} ago`;
  if (past < 2 * DAY && dayOf(at, now) === 'Yesterday') return 'Yesterday';
  return `${plural(Math.floor(past / DAY), 'day')} ago`;
}

/** "In 12 days", for a time that has not come. */
export function inTime(at: number, now: number): string {
  const ahead = Math.max(0, at - now);
  if (ahead < HOUR) return `In ${plural(Math.ceil(ahead / MINUTE), 'minute')}`;
  if (ahead < DAY) return `In ${plural(Math.floor(ahead / HOUR), 'hour')}`;
  return `In ${plural(Math.floor(ahead / DAY), 'day')}`;
}

/** "14:00" for a time of the last day, else how long ago. */
export function clock(at: number, now: number): string {
  if (now - at >= DAY) return ago(at, now);
  return new Date(at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false });
}

export const days = (from: number, to: number) => Math.max(0, Math.floor((to - from) / DAY));

const ACCESS: Record<string, string> = {
  ReadWriteOnce: 'One node, read and write',
  ReadOnlyMany: 'Many nodes, read only',
  ReadWriteMany: 'Many nodes, read and write',
  ReadWriteOncePod: 'One pod, read and write',
};
export const accessMode = (mode: string) => ACCESS[mode] ?? mode;

const UPDATES: Record<string, string> = {
  RollingUpdate: 'Rolling',
  Recreate: 'All at once',
  OnDelete: 'When a pod is deleted',
  OrderedReady: 'One pod at a time, in order',
  Parallel: 'All at once',
};

export function updates(kind: 'Deployment' | 'StatefulSet' | 'DaemonSet', strategy: string, maxUnavailable: string): string {
  if (strategy && strategy !== 'RollingUpdate') return UPDATES[strategy] ?? strategy;
  if (kind === 'DaemonSet') return 'One pod on every node';
  if (kind === 'StatefulSet') return 'One pod at a time, in order';
  if (!maxUnavailable || maxUnavailable === '25%') return 'Rolling, a quarter at a time';
  return `Rolling, ${maxUnavailable} unavailable at a time`;
}

/** A five-field cron line, in words where the words are short, then the line itself. */
export function schedule(cron: string): string {
  const [min, hour, dom, month, dow] = cron.trim().split(/\s+/);
  const daily = dom === '*' && month === '*' && dow === '*';
  if (daily && hour === '*' && /^\d+$/.test(min ?? '')) return `Every hour (${cron})`;
  if (daily && /^\d+$/.test(min ?? '') && /^\d+$/.test(hour ?? '')) return `Every day at ${hour!.padStart(2, '0')}:${min!.padStart(2, '0')} (${cron})`;
  return cron;
}

const POD_STATUS: Record<string, string> = {
  CrashLoopBackOff: 'Crashes at start',
  OOMKilled: 'Out of memory',
  Pending: 'Starting',
  ContainerCreating: 'Starting',
  PodInitializing: 'Starting',
};
export const podStatus = (status: string) => POD_STATUS[status] ?? status;

export const WORDS = {
  notInCluster: 'Not in the cluster',
  proposed: 'Proposed, not applied',
  starting: 'Starting',
  changing: 'Change in progress',
  replacingPods: 'Replacing its pods',
  ready: 'Ready',
  readyNew: 'Ready, new version',
  beingReplaced: 'Being replaced',
  waitingToBeReplaced: 'Waiting to be replaced',
  waitingForVolume: 'Waiting for its volume',
  notReady: 'Not ready',
  neverRun: 'Has not run yet',
  noReadyPods: 'No ready pods behind it',
  nothingRunsAs: 'Nothing runs as it',
  knownByName: 'Known by name only',
  notRead: 'Not read',
  neverRead: 'Never read',
  builtIn: 'Built in to Kubernetes',
  readOnlyEverywhere: 'Read only, in every namespace',
  changesEverywhere: 'Can change things in every namespace',
  readOnlyHere: 'Read only, here',
  shadow: 'Shadow mode: records matches, starts nothing',
  triggerInvalid: 'Not valid: its rule has an error',
  everyPod: 'Every pod in the namespace',
  nothing: 'Nothing',
  none: 'None',
  noneYet: 'None yet',
  wholeCluster: 'The whole cluster',
  aNamespace: 'A namespace',
  clusterWide: 'Cluster-wide',
  yes: 'Yes',
  no: 'No',
} as const;

export const KADDIE_MODE: Record<string, string> = {
  Enabled: 'Enabled: Kaddie investigates and proposes',
  ExecutionPaused: 'Changes paused: Kaddie investigates and drafts, nothing can be applied',
  Halted: 'Halted: everything stops except reading what already happened',
};

/* ---------- Reading ---------- */

/** "Reading pods, 1,500 so far". */
export const readingLine = (plural: string, soFar: number) =>
  soFar > 0 ? `Reading ${plural}, ${soFar.toLocaleString('en-US')} so far` : `Reading ${plural}…`;
export const stillReadingLine = (plural: string) => `Still reading ${plural}…`;
export const forbiddenLine = (verb: string, resource: string, namespace: string) =>
  `You can’t ${verb} ${resource} ${namespace ? `in ${namespace}` : 'in this cluster'}.`;
export const failedLine = (plural: string) => `Couldn’t read ${plural}.`;

/** "pods", "roles or rolebindings", "a, b and c". */
export const listed = (words: readonly string[], last: 'and' | 'or') =>
  words.length < 2 ? words.join('') : `${words.slice(0, -1).join(', ')} ${last} ${words[words.length - 1]}`;

/** A page with nothing on it, and the first read before it names a kind. */
export const NOTHING_HERE = {
  noNamespaces: 'No namespaces you can list.',
  in: (namespaces: string) => `No objects in ${namespaces}.`,
  inThose: 'No objects in the namespaces you picked.',
  cluster: 'No objects in this cluster.',
  unreadable: 'Nothing here could be read.',
  showAll: 'Show all namespaces',
  reading: 'Reading…',
  stillReading: 'Still reading…',
} as const;

/* ---------- The Logs and YAML reader ---------- */

export const READER = {
  label: 'Logs and YAML',
  what: 'What to read',
  logs: 'Logs',
  yaml: 'YAML',
  close: 'Close',
  pod: 'Pod',
  container: 'Container',
  filter: 'Filter',
  filterHint: 'Show lines containing',
  ask: 'Ask about this line',
  secretNote: 'Secrets appear by name only. Their values are never shown.',
  liveNote: 'The live version, read from the cluster.',
  reading: 'Reading…',
  noMatch: 'No lines contain that text. Clear the filter to see them all.',
  waitingForVolume: 'No logs yet. The container hasn’t started, because it is waiting for its volume.',
  notStarted: 'No logs yet. The container hasn’t started.',
  noLines: 'No logs yet.',
  noPods: 'No pods, so there are no logs.',
  capped: `Showing the last ${MAX_TAIL_LINES.toLocaleString('en-US')} lines.`,
} as const;

export const askLogLine = (name: string, line: string) => `Explain this log line from ${name}: ${line}`;
