/* Stacks: many alike folded into one card. Pure.

   Objects are alike when they have the same kind, namespace and controller owner. A view draws at most `cap`
   of them one by one; more fold into one stack. A second rule folds single cards of one kind that do not share
   an owner. Nothing is left out: the stack counts them, adds up their status and lists them. */
import type { ObjectKey } from '../routes';
import { plural } from '../ui/words';
import { podReady, statusOf, type Bar, type CardContext, type Fact, type Status } from './cards';
import { metaOf, podRow, type ClusterModel } from './model';
import type { ClusterObject, ColumnId, KindId } from './types';
import { kindsWord } from './words';

export const FOLD = {
  /** Alike objects in the grid. */
  matrix: 20,
  /** Single cards of one kind left in one namespace of the grid. */
  cell: 40,
  /** Alike objects in a dependency graph. */
  graph: 8,
  /** Single cards of one kind left in a dependency graph. */
  kind: 12,
} as const;
export type FoldLimits = Record<keyof typeof FOLD, number>;

export type StackKey = `pile:${string}`;
export type TileKey = ObjectKey | StackKey;

export interface Stack {
  key: StackKey;
  members: readonly ClusterObject[];
  kindId: KindId;
  kind: string;
  short: string;
  column: ColumnId;
  order: number;
  /** Empty when its members are cluster-wide, or are of several namespaces. */
  namespace: string;
  /** The owner's name, or "in edge", "in 3 namespaces", "in the cluster". */
  name: string;
  /** The owner they share, when it is on the page. */
  owner: ObjectKey | null;
  /** The owner they share, by name; empty for a mixed stack. */
  ownerName: string;
  /** Folded by kind alone: they have different owners. */
  mixed: boolean;
}

export type Tile = ClusterObject | Stack;
export const isStack = (t: Tile): t is Stack => 'members' in t;

const ownerId = (o: ClusterObject) => {
  const owner = metaOf(o)?.owner;
  return owner ? `${owner.group}/${owner.kind}/${owner.name}` : '';
};

/** Alike: the same kind, namespace and controller owner. */
export const groupKey = (o: ClusterObject): string => `${o.kindId}:${o.namespace}/${ownerId(o)}`;
export const stackKeyOf = (o: ClusterObject): StackKey => `pile:${groupKey(o)}`;

function makeStack(key: StackKey, members: readonly ClusterObject[], mixed: boolean): Stack {
  const first = members[0]!;
  const spaces = new Set(members.map((x) => x.namespace));
  const namespace = spaces.size === 1 ? first.namespace : '';
  const ownerName = mixed ? '' : (metaOf(first)?.owner?.name ?? '');
  return {
    key,
    members,
    kindId: first.kindId,
    kind: first.kind,
    short: first.short,
    column: first.column,
    order: first.order,
    namespace,
    name: ownerName || (spaces.size > 1 ? `in ${spaces.size} namespaces` : namespace ? `in ${namespace}` : 'in the cluster'),
    owner: mixed ? null : first.owner,
    ownerName,
    mixed,
  };
}

export interface FoldRule {
  cap: number;
  kindCap: number;
  /** What "one kind" means for the second rule: per namespace in the grid, per kind in a graph. */
  kindKey: (o: ClusterObject) => string;
  /** Never folded: the clicked object. */
  pin?: ObjectKey;
  /** The clicked stack stays one stack. */
  forced?: { key: StackKey; members: ReadonlySet<ObjectKey>; mixed: boolean };
}

export interface Folded {
  tiles: Tile[];
  /** The stack that stands for each folded object. */
  into: Map<ObjectKey, StackKey>;
}

export function fold(objects: readonly ClusterObject[], rule: FoldRule): Folded {
  const into = new Map<ObjectKey, StackKey>();
  const stacks: Stack[] = [];
  const free = (o: ClusterObject) => o.detail.level !== 'missing' && o.detail.level !== 'proposed' && o.key !== rule.pin && !into.has(o.key);
  const pile = (key: StackKey, members: readonly ClusterObject[], mixed: boolean) => {
    if (!members.length) return;
    stacks.push(makeStack(key, members, mixed));
    for (const x of members) into.set(x.key, key);
  };
  const forced = rule.forced;
  if (forced) pile(forced.key, objects.filter((o) => forced.members.has(o.key)), forced.mixed);
  const groups = (keyOf: (o: ClusterObject) => string) => {
    const out = new Map<string, ClusterObject[]>();
    for (const o of objects) {
      if (!free(o)) continue;
      const k = keyOf(o);
      let list = out.get(k);
      if (!list) out.set(k, (list = []));
      list.push(o);
    }
    return out;
  };
  for (const [k, list] of groups(groupKey)) if (list.length > rule.cap) pile(`pile:${k}`, list, false);
  for (const [k, list] of groups(rule.kindKey)) if (list.length > rule.kindCap) pile(`pile:${k}`, list, true);
  return { tiles: [...objects.filter((o) => !into.has(o.key)), ...stacks], into };
}

/** Kind order, then name. */
export const byKind = (a: Tile, b: Tile): number => a.order - b.order || a.name.localeCompare(b.name);

/* ---------- What a stack's card says ---------- */

/**
 * "Pods owned by ReplicaSet edge/gateway-7f", "Pods in 3 namespaces".
 */
export function tileTitle(t: Tile): string {
  if (!isStack(t)) return `${t.kind} ${t.namespace ? `${t.namespace}/` : ''}${t.name}`;
  const owner = !t.mixed && t.ownerName ? metaOf(t.members[0]!)?.owner : null;
  return `${kindsWord(t.kind, t.members.length)} ${owner ? `owned by ${owner.kind} ${t.namespace ? `${t.namespace}/` : ''}${t.name}` : t.name}`;
}

export interface StackMember {
  key: ObjectKey;
  name: string;
  /** The same status line its own card shows. */
  status: string;
  /** Feed items that name it. */
  fed: number;
}

export interface StackCard {
  status: Status;
  bars: readonly Bar[];
  facts: readonly Fact[];
  /** Status lines and how many members show each, the most common first. */
  groups: readonly (readonly [status: string, count: number])[];
  members: readonly StackMember[];
  /** The Feed items that name anything in the stack, each once. */
  fed: readonly FedMark[];
}

/** What the page needs of a Feed item on an object (feed/cluster.ts `FeedMark`): which item it is. */
export interface FedMark {
  item: string;
}

/** The Feed's items by the object they name (feed/cluster.ts `byObject`). */
export type Fed<M extends FedMark = FedMark> = ReadonlyMap<ObjectKey, readonly M[]>;

/** The Feed items on a card. An item that names several members of a stack counts once. */
export function fedOf<M extends FedMark>(t: Tile, fed: Fed<M>): readonly M[] {
  if (!isStack(t)) return fed.get(t.key) ?? [];
  return [...new Map(t.members.flatMap((x) => fed.get(x.key) ?? []).map((mark) => [mark.item, mark])).values()];
}

/**
 * What a stack's card says, all from its members as already read; no extra call.
 */
export function stackCard(m: ClusterModel, stack: Stack, ctx: CardContext, fed: Fed): StackCard {
  const n = stack.members.length;
  const pods = stack.kind === 'Pod' && stack.members[0]!.group === '';
  const members = stack.members.map((x) => ({ key: x.key, name: x.name, status: statusOf(m, x, ctx).text, fed: fed.get(x.key)?.length ?? 0 }));
  const counts = new Map<string, number>();
  for (const x of members) counts.set(x.status, (counts.get(x.status) ?? 0) + 1);
  const groups = [...counts].sort((a, b) => b[1] - a[1]);
  const ready = pods ? stack.members.filter((x) => podRow(x) && podReady(podRow(x)!)).length : 0;
  const nodes = pods ? new Set(stack.members.map((x) => podRow(x)?.node).filter(Boolean)).size : 0;
  const owner = stack.mixed ? null : metaOf(stack.members[0]!)?.owner;
  const owners = new Set(stack.members.map((x) => (ownerId(x) ? `${x.namespace}/${ownerId(x)}` : x.key))).size;
  const facts: Fact[] = [
    ...(owner ? [{ label: 'Owned by', value: `${owner.kind} ${owner.name}` }] : ownerId(stack.members[0]!) ? [{ label: 'Owners', value: String(owners) }] : []),
    ...(groups.length > 1 && groups.length < 6 ? groups.map(([label, count]) => ({ label, value: String(count) })) : []),
    ...(nodes ? [{ label: 'Spread over', value: plural(nodes, 'node') }] : []),
  ];
  return {
    status: { tone: 'ok', text: pods ? `${ready} of ${n} ready` : kindsWord(stack.kind, n) },
    bars: pods ? [{ bar: 'share', ready, total: n }] : [],
    facts,
    groups,
    members,
    fed: fedOf(stack, fed),
  };
}

export const ROWS_SHOWN = 40;

/**
 * The rows of a stack's list: the ones the Feed names first, then the least common status first, then by name.
 * At most 40, and typing narrows them.
 */
export function stackRows(card: Pick<StackCard, 'members' | 'groups'>, query: string): { rows: StackMember[]; more: number; note: string } {
  const q = query.trim().toLowerCase();
  const counts = new Map(card.groups);
  const got = q ? card.members.filter((x) => x.name.toLowerCase().includes(q) || x.status.toLowerCase().includes(q)) : [...card.members];
  const rows = got.sort((a, b) => b.fed - a.fed || (counts.get(a.status) ?? 0) - (counts.get(b.status) ?? 0) || a.name.localeCompare(b.name)).slice(0, ROWS_SHOWN);
  const more = got.length - rows.length;
  return { rows, more, note: more ? `and ${more} more. Type part of a name or a status to narrow it down.` : rows.length ? '' : 'Nothing matches.' };
}
