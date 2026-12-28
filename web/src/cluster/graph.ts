/* The dependency graph of one object: what uses it, what owns it, the object, what it owns, what those use. Left to
   right on a wide screen, top to bottom on a narrow one. Pure. */
import type { ObjectKey } from '../routes';
import { isStack, byKind, fold, FOLD, stackKeyOf, type FoldLimits, type Stack, type Tile, type TileKey } from './stacks';
import { linksAmong, related, type Link } from './links';
import { metaOf, type ClusterModel } from './model';
import type { Layout, Rect, Viewport } from './grid';
import { kindsWord } from './words';

export const CARD_W = 210;
export const CARD_H = 124;
/** The clicked card's width. */
export const PICKED_W = 452;
/** Between two columns of the graph. */
export const COLUMN_GAP = 60;
/** The graph runs top to bottom below this width. */
export const TALL_BELOW = 900;
const MAX_ZOOM = 2.4;
const BIG_LIMIT = 3.4;

export interface GraphLink {
  a: TileKey;
  b: TileKey;
  kind: Link['kind'];
  verb: Link['verb'];
  /** A stack is at one end: the line stands for the lines of everything in it. */
  many: boolean;
}

export interface GraphLayout extends Layout {
  mode: 'graph';
  /** The clicked object or stack. */
  picked: TileKey;
  /** The layout runs top to bottom. */
  tall: boolean;
  links: readonly GraphLink[];
  /** Objects on screen, the ones inside stacks included, of all the objects in the cluster. */
  shown: number;
  total: number;
}

/** What a graph is asked for: one object, or a stack clicked in the grid or in a graph. */
export type Picked = ObjectKey | Stack;

export interface GraphInput {
  picked: Picked;
  viewport: Viewport;
  limits?: FoldLimits;
}

/** The members a stack has now, worked out again so it stays right after the cluster changes. */
export function stackMembers(m: ClusterModel, stack: Stack): ObjectKey[] {
  if (stack.mixed) return stack.members.flatMap((x) => (m.objects.has(x.key) ? [x.key] : []));
  return [...m.objects.values()]
    .filter((o) => o.detail.level !== 'missing' && o.detail.level !== 'proposed' && stackKeyOf(o) === stack.key)
    .map((o) => o.key);
}

const WORKLOADS = new Set(['Deployment', 'StatefulSet', 'DaemonSet', 'CronJob']);

const pickedHeight = (t: Tile): number =>
  isStack(t) || (WORKLOADS.has(t.kind) && t.detail.level !== 'proposed') ? 520 : t.kind === 'Pod' ? 400 : 344;

function lay(m: ClusterModel, input: GraphInput, big: number): GraphLayout | null {
  const { picked, viewport } = input;
  const limits = input.limits ?? FOLD;
  const stack = typeof picked === 'string' ? null : picked;
  const id: TileKey = typeof picked === 'string' ? picked : picked.key;
  const seeds = stack ? stackMembers(m, stack) : [picked as ObjectKey];
  if (!seeds.length || (!stack && !m.objects.has(picked as ObjectKey))) return null;

  const keep = related(m, seeds);
  const folded = fold(
    [...keep].flatMap((k) => m.objects.get(k) ?? []),
    {
      cap: limits.graph,
      kindCap: limits.kind,
      kindKey: (o) => `${o.kindId}:*`,
      ...(stack
        ? { forced: { key: stack.key, members: new Set(seeds), mixed: stack.mixed } }
        : { pin: picked as ObjectKey }),
    },
  );
  const tiles = new Map<TileKey, Tile>(folded.tiles.map((t) => [t.key, t]));
  const at = (k: ObjectKey): TileKey => folded.into.get(k) ?? k;
  const links: GraphLink[] = [];
  const seen = new Set<string>();
  for (const e of linksAmong(m, keep)) {
    const a = at(e.a);
    const b = at(e.b);
    const key = `${a}>${b}`;
    if (a === b || seen.has(key)) continue;
    seen.add(key);
    links.push({ a, b, kind: e.kind, verb: e.verb, many: a !== e.a || b !== e.b });
  }

  /* Ranks: the longest path to each card, then each card is pulled as close to what it points at as it can go. */
  const ids = folded.tiles.map((t) => t.key);
  const out = new Map<TileKey, TileKey[]>(ids.map((i) => [i, []]));
  const into = new Map<TileKey, TileKey[]>(ids.map((i) => [i, []]));
  for (const e of links) {
    out.get(e.a)!.push(e.b);
    into.get(e.b)!.push(e.a);
  }
  const rank = new Map<TileKey, number>(ids.map((i) => [i, 0]));
  for (let n = 0; n < ids.length; n++) {
    let moved = false;
    for (const e of links) {
      if (rank.get(e.b)! < rank.get(e.a)! + 1) {
        rank.set(e.b, rank.get(e.a)! + 1);
        moved = true;
      }
    }
    if (!moved) break;
  }
  for (const i of [...ids].sort((a, b) => rank.get(b)! - rank.get(a)!)) {
    const to = out.get(i)!;
    if (to.length) rank.set(i, Math.min(...to.map((j) => rank.get(j)!)) - 1);
  }
  const byRank: TileKey[][] = [];
  for (const i of ids) (byRank[rank.get(i)!] ||= []).push(i);
  const layers = byRank.filter(Boolean);
  const pos = new Map<TileKey, number>();
  const place = () => layers.forEach((c) => c.forEach((i, j) => pos.set(i, (j + 0.5) / c.length)));
  for (const c of layers) c.sort((a, b) => byKind(tiles.get(a)!, tiles.get(b)!));
  place();
  /* Six barycentre sweeps, alternating, to shorten crossing lines. */
  for (let s = 0; s < 6; s++) {
    const forward = s % 2 === 0;
    for (const c of forward ? layers : [...layers].reverse()) {
      const mean = new Map<TileKey, number>();
      for (const i of c) {
        const near = (forward ? into : out).get(i)!.map((j) => pos.get(j)!);
        mean.set(i, near.length ? near.reduce((p, q) => p + q, 0) / near.length : pos.get(i)!);
      }
      c.sort((p, q) => mean.get(p)! - mean.get(q)!);
    }
    place();
  }

  const pickedW = PICKED_W * big;
  const pickedH = pickedHeight(tiles.get(id)!) * big;
  const rects = new Map<TileKey, Rect>();
  const objectsIn = (k: TileKey) => {
    const t = tiles.get(k)!;
    if (isStack(t)) return t.members.length;
    return t.detail.level === 'missing' ? 0 : 1;
  };
  const common = {
    mode: 'graph' as const,
    picked: id,
    tiles,
    rects,
    into: folded.into,
    links,
    maxZoom: MAX_ZOOM,
    scale: 1,
    shown: ids.reduce((n, i) => n + objectsIn(i), 0),
    total: [...m.objects.values()].filter((o) => o.detail.level !== 'missing').length,
  };

  /* On a narrow screen: top to bottom, three cards to a line, and the clicked card on a line of its own. */
  if (viewport.width < TALL_BELOW) {
    let y = 0;
    let widest = 0;
    const gap = 14;
    for (const c of layers) {
      const lines: TileKey[][] = [];
      let line: TileKey[] = [];
      for (const i of c) {
        if (i === id) {
          if (line.length) lines.push(line);
          lines.push([i]);
          line = [];
        } else if (line.push(i) === 3) {
          lines.push(line);
          line = [];
        }
      }
      if (line.length) lines.push(line);
      for (const part of lines) {
        const widths = part.map((i) => (i === id ? pickedW : CARD_W));
        const w = widths.reduce((a, b) => a + b + gap, -gap);
        const h = Math.max(...part.map((i) => (i === id ? pickedH : CARD_H)));
        let x = -w / 2;
        part.forEach((i, j) => {
          const height = i === id ? pickedH : CARD_H;
          rects.set(i, { x, y: y + (h - height) / 2, w: widths[j]!, h: height });
          x += widths[j]! + gap;
        });
        widest = Math.max(widest, w);
        y += h + gap;
      }
      y += 40 - gap;
    }
    return {
      ...common,
      tall: true,
      box: { x: -widest / 2, y: 0, w: widest, h: y - 40 },
      inset: { l: 12, t: viewport.width < 640 ? 104 : 66, r: 12, b: 64 },
    };
  }

  let x = 0;
  let top = 0;
  let bottom = 0;
  for (const c of layers) {
    /* At most 8 cards to a column: a longer layer takes several. */
    const per = Math.ceil(c.length / Math.ceil(c.length / 8));
    let across = 0;
    for (let s = 0; s * per < c.length; s++) {
      const part = c.slice(s * per, s * per + per);
      const w = part.includes(id) ? pickedW : CARD_W;
      const h = part.reduce((a, i) => a + (i === id ? pickedH : CARD_H) + 16, -16);
      let y = -h / 2;
      for (const i of part) {
        const own = i === id ? pickedW : CARD_W;
        const height = i === id ? pickedH : CARD_H;
        rects.set(i, { x: x + across + (w - own) / 2, y, w: own, h: height });
        y += height + 16;
      }
      top = Math.min(top, -h / 2);
      bottom = Math.max(bottom, h / 2);
      across += w + 16;
    }
    x += across - 16 + COLUMN_GAP;
  }
  return { ...common, tall: false, box: { x: 0, y: top, w: x - COLUMN_GAP, h: bottom - top }, inset: { l: 24, t: 66, r: 24, b: 60 } };
}

/** The scale a graph is fitted at (camera.ts fitCamera). */
export function graphScale(layout: Pick<GraphLayout, 'box' | 'inset' | 'tall'>, viewport: Viewport): number {
  const { box, inset, tall } = layout;
  return Math.min((viewport.width - inset.l - inset.r) / box.w, tall ? 9 : (viewport.height - inset.t - inset.b) / box.h, tall ? 1 : 1.2);
}

/**
 * The graph of one object or stack; null when it is gone from the cluster. The clicked card is drawn big enough
 * to show everything, however many cards share the screen with it.
 */
export function graphLayout(m: ClusterModel, input: GraphInput): GraphLayout | null {
  let out = lay(m, input, 1);
  for (let i = 0, big = 1; out && i < 3; i++) {
    const k = graphScale(out, input.viewport);
    const least = Math.min(390, input.viewport.width - 30);
    if (PICKED_W * big * k >= least) break;
    big = Math.min(BIG_LIMIT, (big * (least + 8)) / (PICKED_W * big * k));
    out = lay(m, input, big);
  }
  return out ? { ...out, scale: graphScale(out, input.viewport) } : null;
}

/** "Secret payments/x" for the line over a graph, or the stack's words. */
export function focusLine(layout: GraphLayout): { lead: string; middle: string; name: string; tail: string; count: string } {
  const t = layout.tiles.get(layout.picked)!;
  const path = t.namespace ? `${t.namespace}/${t.name}` : t.name;
  const count = `${layout.shown} of ${layout.total} ${layout.total === 1 ? 'object' : 'objects'}`;
  if (!isStack(t)) return { lead: t.kind, middle: '', name: path, tail: 'with everything it owns, uses or is used by', count };
  const owned = !t.mixed && metaOf(t.members[0]!)?.owner;
  return {
    lead: kindsWord(t.kind, t.members.length),
    middle: owned ? 'owned by' : '',
    name: owned ? path : t.name,
    tail: 'with everything they use or are used by',
    count,
  };
}
