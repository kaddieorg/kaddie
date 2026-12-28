/* The keyboard on the Cluster page. Pure. */
import { clampCamera, onScreen, pan, visibleTiles, type AnyLayout, type Camera } from './camera';
import type { Viewport } from './grid';
import type { TileKey } from './stacks';

const ARROWS: Record<string, readonly [number, number]> = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] };

/** The tiles the keyboard can reach: those drawn and on screen. */
const onScreenTiles = (layout: AnyLayout, viewport: Viewport, c: Camera): TileKey[] =>
  visibleTiles(layout, viewport, c).filter((key) => {
    const s = onScreen(layout.rects.get(key)!, c);
    return s.x <= viewport.width && s.y <= viewport.height && s.x + s.w >= 0 && s.y + s.h >= 0;
  });

/**
 * The tile an arrow key moves to from `current`: the nearest one that way, counting distance across the
 * direction three times. With no current tile, the first on screen. Null when there is none that way.
 */
export function neighbourTile(layout: AnyLayout, viewport: Viewport, c: Camera, current: TileKey | null, key: string): TileKey | null {
  const d = ARROWS[key];
  if (!d) return null;
  const at = current ? layout.rects.get(current) : undefined;
  if (!at) return onScreenTiles(layout, viewport, c)[0] ?? null;
  const a = onScreen(at, c);
  const ax = a.x + a.w / 2;
  const ay = a.y + a.h / 2;
  let best: TileKey | null = null;
  let score = Infinity;
  /* Every tile of the layout, not only the drawn ones: the next row may still be off screen. */
  for (const [id, rect] of layout.rects) {
    if (id === current) continue;
    const s = onScreen(rect, c);
    const dx = s.x + s.w / 2 - ax;
    const dy = s.y + s.h / 2 - ay;
    const along = dx * d[0] + dy * d[1];
    if (along <= 1) continue;
    const across = Math.abs(dx * d[1]) + Math.abs(dy * d[0]);
    if (along + across * 3 < score) {
      score = along + across * 3;
      best = id;
    }
  }
  return best;
}

/** The camera that keeps a tile 90 px inside the screen after the keyboard moves to it. */
export function followTile(layout: AnyLayout, viewport: Viewport, c: Camera, key: TileKey): Camera {
  const rect = layout.rects.get(key);
  if (!rect) return c;
  const s = onScreen(rect, c);
  const pad = 90;
  return clampCamera(layout, viewport, {
    k: c.k,
    x: c.x + Math.max(0, pad - s.x) - Math.max(0, s.x + s.w - (viewport.width - pad)),
    y: c.y + Math.max(0, pad - s.y) - Math.max(0, s.y + s.h - (viewport.height - pad)),
  });
}

/**
 * Page Up, Page Down, Home and End on a grid that scrolls; null for any other key, on any other view. Page is
 * 85% of the space between the insets.
 */
export function pageCamera(layout: AnyLayout, viewport: Viewport, c: Camera, key: string): Camera | null {
  if (layout.mode !== 'grid' || !layout.deep) return null;
  const page = (viewport.height - layout.inset.t - layout.inset.b) * 0.85;
  const dy = key === 'PageDown' ? -page : key === 'PageUp' ? page : key === 'Home' ? 1e7 : key === 'End' ? -1e7 : 0;
  return dy ? pan(layout, viewport, c, 0, dy) : null;
}

/** The + and - keys and buttons. */
export const ZOOM_STEP = 1.5;
