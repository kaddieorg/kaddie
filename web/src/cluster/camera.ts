/* Where a layout sits on screen: fitting, clamping, zooming, panning, the sticky heads, which rows are in view and
   the scrollbar. Pure. The engine holds the camera and animates it. */
import type { GraphLayout } from './graph';
import { graphScale } from './graph';
import {
  COLGAP,
  TILE_W,
  type GridColumn,
  type GridLayout,
  type GridRow,
  type Rect,
  type Viewport,
  titleRoom,
} from './grid';
import type { TileKey } from './stacks';

export interface Camera {
  k: number;
  x: number;
  y: number;
}

export type AnyLayout = GridLayout | GraphLayout;

/** A layout-unit rectangle on screen. */
export const onScreen = (r: Rect, c: Camera): Rect => ({ x: r.x * c.k + c.x, y: r.y * c.k + c.y, w: r.w * c.k, h: r.h * c.k });

/**
 * The starting camera. The grid sits at the top left at the scale its layout chose: all of it, or the full
 * width when it scrolls. A tall graph fits the width and scrolls down. Any other graph fits whole, in the middle.
 */
export function fitCamera(layout: AnyLayout, viewport: Viewport): Camera {
  const { box, inset } = layout;
  if (layout.mode === 'grid') return { k: layout.scale, x: inset.l - box.x * layout.scale, y: inset.t - box.y * layout.scale };
  const k = graphScale(layout, viewport);
  const room = viewport.height - inset.t - inset.b - box.h * k;
  return { k, x: inset.l + (viewport.width - inset.l - inset.r - box.w * k) / 2 - box.x * k, y: inset.t + Math.max(0, room) / 2 - box.y * k };
}

/** A graph taller than the screen opens with the clicked card at the top, when it would be below the fold. */
export function openingCamera(layout: AnyLayout, viewport: Viewport): Camera {
  const f = fitCamera(layout, viewport);
  if (layout.mode !== 'graph' || !layout.tall) return clampCamera(layout, viewport, f);
  const here = layout.rects.get(layout.picked)!;
  const top = here.y * f.k + f.y;
  const y = top + Math.min(here.h * f.k, 260) > viewport.height - layout.inset.b ? f.y - (top - layout.inset.t - 6) : f.y;
  return clampCamera(layout, viewport, { ...f, y });
}

export function clampCamera(layout: AnyLayout, viewport: Viewport, q: Camera): Camera {
  const { box, inset } = layout;
  const fit = fitCamera(layout, viewport).k;
  const k = Math.min(Math.max(layout.maxZoom, fit), Math.max(fit, q.k));
  /* A grid smaller than the screen sits at the top left, next to its labels. A graph sits in the middle. */
  const hold = (lo: number, hi: number, v: number) => (lo <= hi ? Math.min(hi, Math.max(lo, v)) : layout.mode === 'graph' ? (lo + hi) / 2 : hi);
  return {
    k,
    x: hold(viewport.width - inset.r - (box.x + box.w) * k, inset.l - box.x * k, q.x),
    y: hold(viewport.height - inset.b - (box.y + box.h) * k, inset.t - box.y * k, q.y),
  };
}

/** Zooms by `factor` keeping the point (x, y) still; the middle of the screen by default. */
export function zoomAt(layout: AnyLayout, viewport: Viewport, c: Camera, factor: number, x = viewport.width / 2, y = viewport.height / 2): Camera {
  const fit = fitCamera(layout, viewport).k;
  const k = Math.min(Math.max(layout.maxZoom, fit), Math.max(fit, c.k * factor));
  const r = k / c.k;
  return clampCamera(layout, viewport, { k, x: x - (x - c.x) * r, y: y - (y - c.y) * r });
}

export const pan = (layout: AnyLayout, viewport: Viewport, c: Camera, dx: number, dy: number): Camera =>
  clampCamera(layout, viewport, { k: c.k, x: c.x + dx, y: c.y + dy });

/** Back to the starting scale. A grid that scrolls keeps its place and only zooms back out. */
export function resetCamera(layout: AnyLayout, viewport: Viewport, c: Camera): Camera {
  if (layout.mode === 'grid' && layout.deep) return zoomAt(layout, viewport, c, fitCamera(layout, viewport).k / c.k);
  return fitCamera(layout, viewport);
}

/** Zoomed in enough that Escape and "fit" mean zoom out. */
export const isZoomed = (layout: AnyLayout, viewport: Viewport, c: Camera): boolean => c.k > fitCamera(layout, viewport).k * 1.04;

/** The camera that shows one namespace's row (the row label's click). */
export function rowCamera(layout: GridLayout, viewport: Viewport, namespace: string): Camera | null {
  const row = layout.rows.find((r) => r.namespace === namespace);
  if (!row) return null;
  const { inset, box } = layout;
  const room = viewport.height - inset.t - inset.b;
  const k = Math.max(fitCamera(layout, viewport).k, Math.min(170 / TILE_W, room / (row.h + 24)));
  return clampCamera(layout, viewport, { k, x: inset.l - box.x * k, y: inset.t + (room - row.h * k) / 2 - row.y * k });
}

/**
 * Brings one of the tiles into view at the current scale. The same camera when one is already on screen, or
 * when none of them is in the layout.
 */
export function revealCamera(layout: AnyLayout, viewport: Viewport, c: Camera, keys: readonly TileKey[]): Camera {
  const { inset } = layout;
  const mids = keys.flatMap((key) => {
    const r = layout.rects.get(key);
    return r ? [[(r.x + r.w / 2) * c.k + c.x, (r.y + r.h / 2) * c.k + c.y] as const] : [];
  });
  const seen = ([x, y]: readonly [number, number]) => x > inset.l + 8 && x < viewport.width - 12 && y > inset.t + 8 && y < viewport.height - inset.b - 8;
  const first = mids[0];
  if (!first || mids.some(seen)) return c;
  return clampCamera(layout, viewport, {
    k: c.k,
    x: c.x + (inset.l + viewport.width) / 2 - first[0],
    y: c.y + (inset.t + viewport.height - inset.b) / 2 - first[1],
  });
}

/** Where on screen one tile was, to keep it there when the grid is laid out again. */
export interface Anchor {
  key: TileKey;
  /** As shares of the screen. */
  fx: number;
  fy: number;
  k: number;
  zoomed: boolean;
}

/**
 * The grid keeps its place when the window (`resized`) or the cluster changes under it: the card nearest the middle
 * stays where it was. Null when the view was not one to keep: not zoomed, and either all of it in view or, for a
 * change in the cluster, still where it opened, at the top.
 *
 * A cluster changes on its own, and the page must not move away from where the person put it, or from the top
 * before they put it anywhere.
 */
export function anchorOf(layout: GridLayout, viewport: Viewport, c: Camera, resized: boolean): Anchor | null {
  const zoomed = isZoomed(layout, viewport, c);
  const fit = fitCamera(layout, viewport);
  const atTop = Math.abs(c.x - fit.x) < 1 && Math.abs(c.y - fit.y) < 1;
  if (!zoomed && (!layout.deep || (!resized && atTop))) return null;
  let best: { key: TileKey; x: number; y: number; d: number } | null = null;
  for (const [key, r] of layout.rects) {
    const s = onScreen(r, c);
    if (s.x > viewport.width || s.y > viewport.height || s.x + s.w < 0 || s.y + s.h < 0) continue;
    const x = s.x + s.w / 2;
    const y = s.y + s.h / 2;
    const d = Math.hypot(x - viewport.width / 2, y - viewport.height / 2);
    if (!best || d < best.d) best = { key, x, y, d };
  }
  return best ? { key: best.key, fx: best.x / viewport.width, fy: best.y / viewport.height, k: c.k, zoomed } : null;
}

export function keepAnchor(layout: GridLayout, viewport: Viewport, anchor: Anchor): Camera | null {
  const r = layout.rects.get(anchor.key);
  if (!r) return null;
  const k = anchor.zoomed ? anchor.k : fitCamera(layout, viewport).k;
  return clampCamera(layout, viewport, { k, x: anchor.fx * viewport.width - (r.x + r.w / 2) * k, y: anchor.fy * viewport.height - (r.y + r.h / 2) * k });
}

/**
 * Whether two layouts put the same tiles in the same places. What a tile holds may differ: that is drawn again,
 * and nothing moves.
 */
export function sameGeometry(a: AnyLayout, b: AnyLayout): boolean {
  const same = (p: Rect, q: Rect) => p.x === q.x && p.y === q.y && p.w === q.w && p.h === q.h;
  if (a.mode !== b.mode || a.rects.size !== b.rects.size || a.scale !== b.scale || !same(a.box, b.box)) return false;
  if (a.mode === 'grid' && b.mode === 'grid' && (a.deep !== b.deep || a.columns.length !== b.columns.length || a.rows.length !== b.rows.length)) return false;
  const others = b.rects.entries();
  for (const [key, rect] of a.rects) {
    const [otherKey, other] = others.next().value!;
    if (key !== otherKey || !same(rect, other)) return false;
  }
  return true;
}

/* ---------- Wheel ---------- */

/** A pinch sends small steps and a wheel notch a big one, so small steps count for more. */
export function wheelZoomFactor(deltaY: number, deltaMode: number): number {
  const d = deltaY * (deltaMode === 1 ? 30 : 1);
  const scaled = d * (Math.abs(d) < 40 ? 4 : 1);
  return Math.exp(-Math.max(-240, Math.min(240, scaled)) * 0.0022);
}

/* ---------- Heads and rows ---------- */

export interface ColumnHead {
  column: GridColumn;
  x: number;
  maxWidth: number;
  hidden: boolean;
  /** No room for the count as well. */
  short: boolean;
  /** No room for the whole label. */
  cut: boolean;
}

/** Column titles stay at the top, and slide along the left edge while their column is in view. Wide screens only. */
export function columnHeads(layout: GridLayout, viewport: Viewport, c: Camera): ColumnHead[] {
  if (!layout.wide) return [];
  return layout.columns.map((column) => {
    const x0 = column.x * c.k + c.x;
    const x1 = x0 + column.w * c.k;
    const x = Math.max(x0, 8);
    const room = Math.max(30, x1 - x + COLGAP * c.k - 4);
    return {
      column,
      x,
      maxWidth: room,
      hidden: x1 < x + 30 || x0 > viewport.width,
      short: room < 34 + column.label.length * 7.7 + String(column.count).length * 8,
      cut: room < titleRoom(column.label),
    };
  });
}

/** How far around the screen a row is still drawn. */
const ROW_MARGIN = 160;

/** The rows on or near the screen. A row off it is not drawn at all. */
export function visibleRows(layout: GridLayout, viewport: Viewport, c: Camera): GridRow[] {
  const pad = 9 * c.k;
  const { rows, band } = layout;
  /* Rows are in order, so the first one in view is found by halving: a long grid costs no more per frame. */
  let lo = 0;
  let hi = rows.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    const r = rows[mid]!;
    if ((r.y + r.h) * c.k + c.y + pad < band - ROW_MARGIN) lo = mid + 1;
    else hi = mid;
  }
  const out: GridRow[] = [];
  for (let i = lo; i < rows.length; i++) {
    const r = rows[i]!;
    if (r.y * c.k + c.y - pad - ROW_MARGIN > viewport.height) break;
    out.push(r);
  }
  return out;
}

/** The tiles to draw: those of the visible rows of a grid, every tile of a graph. */
export function visibleTiles(layout: AnyLayout, viewport: Viewport, c: Camera): TileKey[] {
  if (layout.mode === 'graph') return [...layout.rects.keys()];
  return visibleRows(layout, viewport, c).flatMap((r) => r.tiles);
}

export interface RowHead {
  row: GridRow;
  /** The band behind the row. */
  lane: Rect;
  /** Where the namespace label goes. */
  x: number;
  y: number;
  /** The label has left its row's side and sticks to the screen's edge. */
  stuck: boolean;
  hidden: boolean;
}

/**
 * `labelHeight` is the drawn height of a namespace label (without the 4 px the layout adds). It is told whether
 * the label is stuck, because a stuck label is one line and must be measured as such.
 */
export function rowHeads(layout: GridLayout, viewport: Viewport, c: Camera, labelHeight: (namespace: string, stuck: boolean) => number): RowHead[] {
  const { box, inset, band, wide } = layout;
  const pad = 9 * c.k;
  return visibleRows(layout, viewport, c).map((row) => {
    const y0 = row.y * c.k + c.y;
    const y1 = y0 + row.h * c.k;
    const hx = wide ? c.x - inset.l + 8 : c.x;
    const x = Math.max(8, hx);
    const stuck = x > hx + 1 || !wide;
    const lh = labelHeight(row.namespace, stuck);
    const lo = band;
    const hi = Math.max(band, y1 - lh);
    const want = stuck ? y0 - lh - 5 : y0 - 9 * c.k;
    const y = lo <= hi ? Math.min(hi, Math.max(lo, want)) : (lo + hi) / 2;
    return {
      row,
      lane: { x: box.x * c.k + c.x - pad, y: y0 - pad, w: box.w * c.k + 2 * pad, h: row.h * c.k + 2 * pad },
      x,
      y,
      stuck,
      hidden: y1 - lh < band - 1 || y0 - lh > viewport.height,
    };
  });
}

/* ---------- The scrollbar ---------- */

export interface Scrollbar {
  top: number;
  height: number;
  thumb: number;
  offset: number;
  /** aria-valuenow. */
  percent: number;
  /** The namespace of the first row in view, for the label while dragging. */
  first: string;
  /** How far the grid can scroll, in pixels. */
  max: number;
}

/** Null unless the grid is taller than the screen. */
export function scrollbarOf(layout: AnyLayout, viewport: Viewport, c: Camera): Scrollbar | null {
  if (layout.mode !== 'grid' || !layout.deep) return null;
  const { box, inset, rows } = layout;
  const total = box.h * c.k;
  const view = viewport.height - inset.t - inset.b;
  if (total <= view + 1) return null;
  const height = view + 8;
  const max = total - view;
  const at = Math.min(max, Math.max(0, inset.t - box.y * c.k - c.y));
  const thumb = Math.max(28, (height * view) / total);
  const first = visibleRows(layout, viewport, c).find((r) => (r.y + r.h) * c.k + c.y > inset.t + 2) ?? rows[0];
  return { top: inset.t - 4, height, thumb, offset: ((height - thumb) * at) / max, percent: Math.round((100 * at) / max), first: first?.namespace ?? '', max };
}

/** The camera for a thumb dragged so that its top is `thumbTop` pixels down the track. */
export function scrollTo(layout: GridLayout, viewport: Viewport, c: Camera, thumbTop: number): Camera {
  const bar = scrollbarOf(layout, viewport, c);
  if (!bar) return c;
  const at = bar.max * Math.min(1, Math.max(0, thumbTop / Math.max(1, bar.height - bar.thumb)));
  return clampCamera(layout, viewport, { k: c.k, x: c.x, y: layout.inset.t - layout.box.y * c.k - at });
}
