/* What the page says about its reading, worked out from a snapshot: a line in a column's head for what could not
   be read or may not be listed, the one sentence of a page with nothing on it, and the progress of the first
   read. These are about reading, never about the cluster's health. Pure. */
import { PermissionError, type ApiError } from '../api/errors';
import { scope } from './grid';
import type { ClusterSnapshot } from './store';
import type { ColumnId, KindId } from './types';
import { failedLine, forbiddenLine, listed, NOTHING_HERE, readingLine, stillReadingLine } from './words';

export interface Note {
  column: ColumnId;
  text: string;
  /** What Retry reads again: kind ids, or everything. Null where reading again cannot help. */
  retry: readonly KindId[] | 'all' | null;
}

/** The column an API group's kinds would sit in, to place the line for a group discovery could not read. */
const GROUP_COLUMN: Record<string, ColumnId> = {
  apps: 'run',
  batch: 'run',
  'networking.k8s.io': 'net',
  'discovery.k8s.io': 'net',
  'storage.k8s.io': 'sto',
  'rbac.authorization.k8s.io': 'acc',
  autoscaling: 'pol',
  policy: 'pol',
  'scheduling.k8s.io': 'pol',
};

/** "in payments", "in orders and payments", "in 12 namespaces". */
const where = (namespaces: readonly string[]) => (namespaces.length > 3 ? `${namespaces.length} namespaces` : listed(namespaces, 'and'));

export function notesOf(snapshot: ClusterSnapshot): Note[] {
  /* One line for the kinds of a column that share what there is to say. */
  const refused = new Map<string, { column: ColumnId; verb: string; where: string; ids: KindId[]; resources: string[] }>();
  const failed = new Map<ColumnId, { ids: KindId[]; resources: string[] }>();
  const refuse = (column: ColumnId, verb: string, place: string, id: KindId, resource: string) => {
    const key = `${column}|${verb}|${place}`;
    const line = refused.get(key) ?? { column, verb, where: place, ids: [], resources: [] };
    line.ids.push(id);
    line.resources.push(resource);
    refused.set(key, line);
  };
  for (const { info, state, count, forbiddenIn } of snapshot.kinds) {
    if (info.read === 'support') continue;
    if (state.state === 'forbidden') refuse(info.column, state.verb, state.namespace, info.id, info.resource);
    else if (state.state === 'ready' && forbiddenIn.length) refuse(info.column, 'list', where(forbiddenIn), info.id, info.resource);
    else if (state.state === 'failed' && (count === 0 || snapshot.staleAt === null)) {
      const line = failed.get(info.column) ?? { ids: [], resources: [] };
      line.ids.push(info.id);
      line.resources.push(info.resource);
      failed.set(info.column, line);
    }
  }
  return [
    ...[...refused.values()].map((l): Note => ({ column: l.column, text: forbiddenLine(l.verb, listed(l.resources, 'or'), l.where), retry: null })),
    ...[...failed].map(([column, l]): Note => ({ column, text: failedLine(listed(l.resources, 'or')), retry: l.ids })),
    ...snapshot.unreadGroups.map((group): Note => ({ column: GROUP_COLUMN[group] ?? 'ext', text: failedLine(`the ${group} API group`), retry: 'all' })),
  ];
}

export interface Empty {
  text: string;
  /** Lines saying what could not be read, when that is why nothing is here. */
  notes: readonly Note[];
  /** The next action, where there is one: show every namespace again. */
  showAll: boolean;
}

export function emptyOf(snapshot: ClusterSnapshot, picked: readonly string[]): Empty | null {
  if (snapshot.phase === 'skeleton' || scope(snapshot.model, picked).length) return null;
  /* With no namespace to look in, one sentence says it: a line for every kind would say it again. */
  if (!snapshot.namespaces.length) return { text: NOTHING_HERE.noNamespaces, notes: [], showAll: false };
  const notes = notesOf(snapshot);
  if (picked.length) {
    const text = picked.length > 3 ? NOTHING_HERE.inThose : NOTHING_HERE.in(listed(picked, 'or'));
    return { text, notes, showAll: true };
  }
  /* A page still filling has not said its last word. */
  if (snapshot.phase !== 'ready') return null;
  return { text: notes.length ? NOTHING_HERE.unreadable : NOTHING_HERE.cluster, notes, showAll: false };
}

/** The lines under the column titles: none on a page with nothing on it, which lists them in its middle. */
export function headNotes(snapshot: ClusterSnapshot, picked: readonly string[]): Note[] {
  return emptyOf(snapshot, picked) ? [] : notesOf(snapshot);
}

export function progressLine(snapshot: ClusterSnapshot | undefined, slow: boolean): string {
  const reading = snapshot?.reading ?? null;
  if (!slow) return reading ? readingLine(reading.plural, reading.count) : NOTHING_HERE.reading;
  const waiting = (snapshot?.kinds ?? []).filter((k) => k.state.state === 'reading' && k.info.read !== 'support').map((k) => k.info.resource);
  const what = waiting.includes('pods') ? 'pods' : (waiting[0] ?? reading?.plural);
  return what ? stillReadingLine(what) : NOTHING_HERE.stillReading;
}

/** Why nothing at all could be read. */
export const unread = (error: ApiError): string =>
  error instanceof PermissionError ? forbiddenLine(error.verb, error.resource, error.namespace) : failedLine('the cluster');
