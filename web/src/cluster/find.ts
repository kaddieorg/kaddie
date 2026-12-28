/* The find box in the top bar, from the names the Cluster page holds. It reads nothing itself: the reads register
   what they hold, and are asked to read once if they hold nothing. */
import type { ObjectKey } from '../routes';
import type { ClusterModel } from './model';

export interface FindMatch {
  id: ObjectKey | string;
  /** "payments/refunds". */
  label: string;
  kind: string;
  /** Feed items that name it. */
  fed: number;
}

export const FOUND_SHOWN = 8;

export interface Findable {
  namespaces: readonly string[];
  model: ClusterModel;
}

/**
 * Namespaces and objects whose name holds what was typed: names that start with it first, then namespaces, then by
 * kind and name. At most 8.
 */
export function matchNames(held: Findable, query: string, fed: ReadonlyMap<ObjectKey, readonly unknown[]>): FindMatch[] {
  const q = query.trim().toLowerCase();
  if (!q) return [];
  const found: { match: FindMatch; starts: boolean; order: number; name: string }[] = [];
  const take = (name: string, order: number, match: () => FindMatch) => {
    if (name.includes(q)) found.push({ match: match(), starts: name.startsWith(q), order, name });
  };
  const namespaces = new Set(held.namespaces);
  for (const o of held.model.objects.values()) if (o.namespace) namespaces.add(o.namespace);
  for (const ns of namespaces) take(ns, -1, () => ({ id: ns, label: ns, kind: 'Namespace', fed: 0 }));
  for (const o of held.model.objects.values()) {
    if (o.detail.level === 'missing' || o.detail.level === 'proposed') continue;
    take(o.name, o.order, () => ({ id: o.key, label: o.namespace ? `${o.namespace}/${o.name}` : o.name, kind: o.kind, fed: fed.get(o.key)?.length ?? 0 }));
  }
  found.sort((a, b) => Number(b.starts) - Number(a.starts) || a.order - b.order || a.name.localeCompare(b.name) || a.match.label.localeCompare(b.match.label));
  return found.slice(0, FOUND_SHOWN).map((f) => f.match);
}

let source: (() => Findable | null) | null = null;
let fedByObject: ReadonlyMap<ObjectKey, readonly unknown[]> = new Map();

/** The reads say where their names are. `held` returns null while nothing has been read. */
export function holdNames(held: () => Findable | null): void {
  source = held;
}

/** The Feed's items by object, for the number beside a match. */
export function holdFed(fed: ReadonlyMap<ObjectKey, readonly unknown[]>): void {
  fedByObject = fed;
}

export function findMatches(query: string): FindMatch[] {
  const held = source?.();
  return held ? matchNames(held, query, fedByObject) : [];
}
