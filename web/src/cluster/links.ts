/* The links between objects: who owns what and who uses what. Pure. */
import type { ObjectKey } from '../routes';
import { childrenOf, usersOf, usesOf, type ClusterModel, type Verb } from './model';

export interface Link {
  /** The owner, or the user. */
  a: ObjectKey;
  b: ObjectKey;
  /** Solid for owns, dashed for uses, dotted when what is used is not in the cluster. */
  kind: 'own' | 'use' | 'lost';
  verb: Verb | 'owns';
}

const ownerOf = (m: ClusterModel, key: ObjectKey): ObjectKey | null => m.objects.get(key)?.owner ?? null;

function ancestors(m: ClusterModel, key: ObjectKey): ObjectKey[] {
  const up: ObjectKey[] = [];
  for (let o = ownerOf(m, key); o && !up.includes(o); o = ownerOf(m, o)) up.push(o);
  return up;
}

function descendants(m: ClusterModel, key: ObjectKey, into: Set<ObjectKey>): void {
  for (const child of childrenOf(m, key)) {
    if (into.has(child)) continue;
    into.add(child);
    descendants(m, child, into);
  }
}

/**
 * What a picked object keeps on the page: itself, everything that owns it, everything it owns, and whatever
 * those use or are used by, following uses outward one direction at a time.
 */
export function related(m: ClusterModel, start: readonly ObjectKey[]): Set<ObjectKey> {
  const family = new Set(start);
  for (const key of start) for (const up of ancestors(m, key)) family.add(up);
  for (const key of start) descendants(m, key, family);
  const keep = new Set(family);
  const walk = (next: typeof usesOf) => {
    const queue = [...family];
    for (let key = queue.pop(); key !== undefined; key = queue.pop()) {
      for (const u of next(m, key)) {
        if (keep.has(u.key)) continue;
        keep.add(u.key);
        queue.push(u.key);
      }
    }
  };
  walk(usesOf);
  walk(usersOf);
  return keep;
}

export function linksAmong(m: ClusterModel, keep: ReadonlySet<ObjectKey>): Link[] {
  const links: Link[] = [];
  for (const key of keep) {
    const owner = ownerOf(m, key);
    if (owner && keep.has(owner)) links.push({ a: owner, b: key, kind: 'own', verb: 'owns' });
    for (const u of usesOf(m, key)) {
      if (keep.has(u.key)) links.push({ a: key, b: u.key, kind: m.objects.get(u.key)?.detail.level === 'missing' ? 'lost' : 'use', verb: u.verb });
    }
  }
  return links;
}

/** Everything that owns an object or is owned by it, at any depth. */
export function familyOf(m: ClusterModel, key: ObjectKey): ObjectKey[] {
  const down = new Set<ObjectKey>();
  descendants(m, key, down);
  return [...ancestors(m, key), ...down];
}

/** One step away: the owner, the owned, the used and the users. */
export function neighboursOf(m: ClusterModel, key: ObjectKey): ObjectKey[] {
  const owner = ownerOf(m, key);
  return [...(owner ? [owner] : []), ...childrenOf(m, key), ...usesOf(m, key).map((u) => u.key), ...usersOf(m, key).map((u) => u.key)];
}
