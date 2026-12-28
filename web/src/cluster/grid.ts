/* The grid: a row for each namespace, the cluster-wide row first, and a column for each group of kinds. Pure:
   objects, namespaces picked and viewport size give positions. Positions are in layout units; a Camera (camera.ts)
   puts them on screen. Zooming does not lay out again. */
import type { ObjectKey } from '../routes';
import { COLUMNS } from './kinds';
import { usesOf, type ClusterModel } from './model';
import { byKind, fedOf, fold, FOLD, isStack, type Fed, type FoldLimits, type StackKey, type Tile, type TileKey } from './stacks';
import type { ClusterObject, ColumnId } from './types';

export const TILE_W = 100;
export const TILE_H = 56;
export const GAP = 7;
export const COLGAP = 28;
export const ROWGAP = 34;
/** Below this share of a tile's full width the grid stops shrinking and scrolls. [wide screen, narrow screen]. */
export const SHRINK = [0.24, 0.2] as const;
/** The smallest share tiles are drawn at once the grid scrolls. [wide, narrow]. */
export const READ = [0.44, 0.3] as const;
/** The screen is wide from this width. */
export const WIDE_AT = 720;
/** The height of the strip column titles sit in. [wide, narrow]. */
export const BAND = [40, 58] as const;
/** The height each line under the column titles adds to it: what could not be read (states.ts). */
export const NOTE_H = 18;
/** The screen pixels a column title needs to be read whole. */
export const titleRoom = (label: string) => 22 + label.length * 7.7;
const GRID_MAX_ZOOM = 4.7;

export interface Viewport {
  width: number;
  height: number;
}

export interface Rect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** Screen pixels kept clear at each edge. */
export interface Inset {
  l: number;
  t: number;
  r: number;
  b: number;
}

export interface Layout {
  tiles: ReadonlyMap<TileKey, Tile>;
  /** Where each tile is, in layout units, in the order they are drawn. */
  rects: ReadonlyMap<TileKey, Rect>;
  /** The stack that stands for each folded object. */
  into: ReadonlyMap<ObjectKey, StackKey>;
  box: Rect;
  inset: Inset;
  maxZoom: number;
  /** The scale the layout chose: the camera's scale when fitted. */
  scale: number;
}

export interface GridColumn {
  id: ColumnId;
  label: string;
  x: number;
  w: number;
  /** Objects in the column, the ones inside stacks included. */
  count: number;
}

export interface GridRow {
  /** Empty for the cluster-wide row. */
  namespace: string;
  y: number;
  h: number;
  tiles: readonly TileKey[];
  /** Objects in the row, the ones inside stacks included. */
  count: number;
}

export interface GridLayout extends Layout {
  mode: 'grid';
  columns: readonly GridColumn[];
  rows: readonly GridRow[];
  wide: boolean;
  band: number;
  /** Too many to show at once: the grid scrolls, its heads stick, and only rows in view are drawn. */
  deep: boolean;
}

/**
 * The objects the grid shows. With namespaces picked: their objects, plus the cluster-wide objects those use.
 * A missing object is a reference, shown only in a dependency graph.
 */
export function scope(m: ClusterModel, picked: readonly string[]): ClusterObject[] {
  const all = [...m.objects.values()].filter((o) => o.detail.level !== 'missing');
  if (!picked.length) return all;
  const keep = new Set(all.filter((o) => picked.includes(o.namespace)).map((o) => o.key));
  const queue = [...keep];
  for (let key = queue.pop(); key !== undefined; key = queue.pop()) {
    for (const u of usesOf(m, key)) {
      const to = m.objects.get(u.key);
      if (to && !to.namespace && to.detail.level !== 'missing' && !keep.has(u.key)) {
        keep.add(u.key);
        queue.push(u.key);
      }
    }
  }
  return all.filter((o) => keep.has(o.key));
}

/** The number beside a namespace's label: the Feed items that name an object in its row, each counted once. */
export function rowFed(layout: Pick<GridLayout, 'tiles'>, row: GridRow, fed: Fed): number {
  return new Set(row.tiles.flatMap((key) => fedOf(layout.tiles.get(key)!, fed).map((mark) => mark.item))).size;
}

export interface GridInput {
  picked: readonly string[];
  viewport: Viewport;
  limits?: FoldLimits;
  /**
   * The height in pixels of a namespace's label on a wide screen, plus 4, as measured in the page.
   * Without it, 40. A narrow screen has one-line labels above the rows.
   */
  labelHeight?: (namespace: string) => number;
  /** The column of each line to be written under the column titles. */
  notes?: readonly ColumnId[];
}

/** A tile's place in its cell: [column, line, tiles wide]. A stack is two tiles wide. */
function pack(list: readonly Tile[], columns: number): { at: [number, number, number][]; lines: number } {
  let x = 0;
  let y = 0;
  const at = list.map((t): [number, number, number] => {
    const span = Math.min(isStack(t) ? 2 : 1, columns);
    if (x + span > columns) {
      x = 0;
      y++;
    }
    x += span;
    return [x - span, y, span];
  });
  return { at, lines: list.length ? y + 1 : 0 };
}

interface Size {
  columns: number[];
  /** Each row's height in units. */
  heights: number[];
  width: number;
  /** The scale that fits the width. */
  fitWidth: number;
  k: number;
  score: number;
}

export function gridLayout(m: ClusterModel, input: GridInput): GridLayout {
  const { picked, viewport } = input;
  const limits = input.limits ?? FOLD;
  const wide = viewport.width >= WIDE_AT;
  const noted = input.notes ?? [];
  const band = (wide ? BAND[0] : BAND[1]) + noted.length * NOTE_H * (wide ? 1 : 2);
  const gl = wide ? 170 : 10;
  const lab = wide ? 0 : 34;
  const least = wide ? 2 : 1;
  const side = wide ? 0 : 1;
  const inset: Inset = { l: gl, t: band + lab + 10, r: 18, b: 58 };

  const real = scope(m, picked);
  const folded = fold(real, { cap: limits.matrix, kindCap: limits.cell, kindKey: (o) => `${o.kindId}:${o.namespace}/*` });
  const list = folded.tiles.sort(byKind);
  const names = [...new Set(list.map((t) => t.namespace))].sort();
  const tiles = new Map<TileKey, Tile>(list.map((t) => [t.key, t]));
  const rects = new Map<TileKey, Rect>();
  /* A column with something to say has its title even with nothing in it. */
  const used = COLUMNS.filter((c) => noted.includes(c.id) || list.some((t) => t.column === c.id));
  const base = { mode: 'grid' as const, tiles, rects, into: folded.into, inset, maxZoom: GRID_MAX_ZOOM, wide, band };
  if (!list.length) return { ...base, columns: [], rows: [], box: { x: 0, y: 0, w: 1, h: 1 }, scale: 1, deep: false };

  const cells = new Map<string, Map<ColumnId, Tile[]>>(names.map((ns) => [ns, new Map()]));
  for (const t of list) {
    const row = cells.get(t.namespace)!;
    let cell = row.get(t.column);
    if (!cell) row.set(t.column, (cell = []));
    cell.push(t);
  }
  const stacked = new Set<Tile[]>();
  for (const row of cells.values()) for (const cell of row.values()) if (cell.some(isStack)) stacked.add(cell);
  const linesOf = (cell: Tile[], columns: number) => (stacked.has(cell) ? pack(cell, columns).lines : Math.ceil(cell.length / columns));
  /* Tiles a cell takes: a stack counts 2. */
  const slots = (ns: string, id: ColumnId) => (cells.get(ns)!.get(id) ?? []).reduce((n, t) => n + (isStack(t) ? 2 : 1), 0);
  const widest = used.map((c) => names.reduce((n, ns) => Math.max(n, slots(ns, c.id)), 0));

  const labelHeights = names.map((ns) => (wide ? (input.labelHeight?.(ns) ?? 40) : 0));
  const availW = viewport.width - gl - 18;
  const availH = viewport.height - band - 68;

  const size = (columns: number[]): Size => {
    const heights = names.map((ns) => {
      let lines = 1;
      used.forEach((c, i) => {
        const cell = cells.get(ns)!.get(c.id);
        if (cell) lines = Math.max(lines, linesOf(cell, columns[i]!));
      });
      return lines * TILE_H + (lines - 1) * GAP;
    });
    const width = columns.reduce((a, x) => a + x * TILE_W + (x - 1) * GAP, 0) + COLGAP * (columns.length - 1);
    return { columns, heights, width, fitWidth: availW / width, k: 0, score: 0 };
  };
  /* A row is as tall as its tiles or its namespace label, whichever is more, so one label never runs into the next. */
  const high = (s: Size, k: number) => s.heights.reduce((y, h, i) => y + Math.max((h + ROWGAP) * k, labelHeights[i]!) + lab, -ROWGAP * k);
  const whole = (s: Size) => {
    if (high(s, s.fitWidth) <= availH) return s.fitWidth;
    let lo = 0;
    let hi = s.fitWidth;
    for (let i = 0; i < 16; i++) {
      const mid = (lo + hi) / 2;
      if (high(s, mid) <= availH) lo = mid;
      else hi = mid;
    }
    return lo;
  };
  /* Start from an even guess, then nudge one column at a time while the score gets better. */
  const search = (score: (s: Size) => number): Size => {
    let best: Size | null = null;
    const tryOut = (columns: number[], tolerance: number): boolean => {
      const s = size(columns);
      s.score = score(s);
      if (best && !(s.score > best.score * tolerance)) return false;
      best = s;
      return true;
    };
    for (let t = 1; t <= 18; t++) tryOut(widest.map((n) => Math.max(least, Math.ceil(n / t))), 1);
    for (let pass = 0, better = true; better && pass < 20; pass++) {
      better = false;
      for (let i = 0; i < used.length; i++) {
        for (const d of [-1, 1]) {
          const columns = [...best!.columns];
          columns[i] = columns[i]! + d;
          if (columns[i]! >= least && tryOut(columns, 1.002)) better = true;
        }
      }
    }
    return best!;
  };

  /* First try to show everything. If that makes the tiles too small, stop shrinking and let the grid scroll:
     pick the columns that keep the grid shortest while a tile stays READ wide, leaning slightly to bigger tiles. */
  let best = search((s) => (s.k = whole(s)));
  let deep = best.k < SHRINK[side];
  if (deep) {
    best = search((s) => {
      s.k = s.fitWidth;
      return s.k >= READ[side] ? ((s.k / READ[side]) ** 0.25 * 1e5) / high(s, s.k) : s.k * 1e-3;
    });
    deep = high(best, best.k) > availH + 1;
  }
  /* Two things take height from the tiles: the lines under the heads, and a row that holds only what an open change
     would create. The tiles and their columns shrink for it, and a title would be cut short. A column is then as
     wide as its title needs, which the width to spare allows: the grid was held by its height. Should that pass the
     width, the tiles shrink until it fits, by a quarter at the most. A grid too narrow for every title is left as
     it is. So is one that scrolls with no lines: its tiles are already as small as is readable. */
  const added = names.some((ns) => real.every((o) => o.namespace !== ns || o.detail.level === 'proposed'));
  const own = best.columns.map((n) => n * TILE_W + (n - 1) * GAP);
  let titles = wide && (noted.length || (added && !deep)) ? used.map((c) => titleRoom(c.label) + 5) : null;
  const widthsAt = (k: number) => (titles ? own.map((w, i) => Math.max(w, titles![i]! / k - COLGAP)) : own);
  const fits = (k: number) => widthsAt(k).reduce((a, w) => a + w + COLGAP, -COLGAP) * k <= availW;
  let scale = best.k;
  if (titles && !fits(scale)) {
    /* Below the scale where every column is as wide as its title, shrinking further gains no width. */
    let lo = Math.max(Math.min(...titles.map((t, i) => t / (own[i]! + COLGAP))), scale * 0.75);
    if (lo < scale && fits(lo)) {
      let hi = scale;
      for (let i = 0; i < 16; i++) {
        const mid = (lo + hi) / 2;
        if (fits(mid)) lo = mid;
        else hi = mid;
      }
      scale = lo;
    } else titles = null;
  }
  const widths = widthsAt(scale);
  const rowGap = ROWGAP + lab / scale;

  let x = 0;
  const columns = used.map((c, i): GridColumn => {
    const w = widths[i]!;
    const at = x;
    x += w + COLGAP;
    return { id: c.id, label: c.label, x: at, w, count: real.filter((o) => o.column === c.id).length };
  });
  const counts = new Map<string, number>();
  for (const o of real) counts.set(o.namespace, (counts.get(o.namespace) ?? 0) + 1);

  let y = 0;
  const rows = names.map((namespace, ri): GridRow => {
    const h = Math.max(best.heights[ri]!, labelHeights[ri]! / scale - ROWGAP);
    const inRow: TileKey[] = [];
    used.forEach((c, i) => {
      const cell = cells.get(namespace)!.get(c.id) ?? [];
      const places = pack(cell, best.columns[i]!).at;
      cell.forEach((t, j) => {
        const [px, py, span] = places[j]!;
        rects.set(t.key, { x: columns[i]!.x + px * (TILE_W + GAP), y: y + py * (TILE_H + GAP), w: span * TILE_W + (span - 1) * GAP, h: TILE_H });
        inRow.push(t.key);
      });
    });
    const row = { namespace, y, h, tiles: inRow, count: counts.get(namespace) ?? 0 };
    y += h + rowGap;
    return row;
  });

  return { ...base, columns, rows, box: { x: 0, y: 0, w: x - COLGAP, h: y - rowGap }, scale, deep };
}
