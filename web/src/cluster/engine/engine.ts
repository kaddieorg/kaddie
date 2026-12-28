/* The Cluster page's engine: one object that owns the DOM inside #mapview, holds the camera and draws frames. React
   hands it the state to draw and the things a press may do, and never renders a card. Positions come from grid.ts
   and graph.ts, camera moves from camera.ts, what a card holds from face.ts.

   It is kept while the person is on another page, so they come back to what they left: the clicked object, the zoom
   and the place. The entrance animation therefore runs once. */
import type { FeedMark } from '../../feed/cluster';
import type { ObjectKey } from '../../routes';
import { anchorOf, fitCamera, isZoomed, keepAnchor, onScreen, openingCamera, clampCamera, pan, resetCamera, revealCamera, rowCamera, sameGeometry, visibleTiles, zoomAt, type AnyLayout, type Camera } from '../camera';
import { graphLayout, type Picked } from '../graph';
import { gridLayout, scope, TILE_W, WIDE_AT, type Rect, type Viewport } from '../grid';
import { headNotes } from '../states';
import { followTile, neighbourTile, pageCamera } from '../keys';
import { cardLevel, isActive, typeScale, type Level } from '../levels';
import { familyOf, neighboursOf } from '../links';
import type { Rollout } from '../rollouts';
import { fedOf, isStack, tileTitle, type Tile, type TileKey } from '../stacks';
import type { ClusterSnapshot } from '../store';
import type { ClusterObject } from '../types';
import { plural } from '../../ui/words';
import { Bar, buildStage, Heads, hintText, paintFocus, Wires, type Stage, type Wire } from './chrome';
import { place, setHidden, setText } from './dom';
import { cardFace, manyDetail, memberRows, oneDetail, oneStatus, stackFace, type ManyDetail, type OneDetail, type Reads } from './face';
import { input, type Input } from './input';
import type { Status } from '../cards';

/** The state the page is drawn from. */
export interface Scene {
  snapshot: ClusterSnapshot | null;
  /** The namespaces picked; empty for all. */
  namespaces: readonly string[];
  /** The Feed's items by the object they name. */
  fed: ReadonlyMap<ObjectKey, readonly FeedMark[]>;
  /** The objects the picked Feed card names. */
  aimed: ReadonlySet<ObjectKey>;
  /** Which Feed card is picked. */
  pick: string | null;
  rollouts: ReadonlyMap<ObjectKey, Rollout>;
}

/** What a press on the page may do to the rest of the app. */
export interface Host {
  /** A card is drawn at full size: its events, and a pod in full, are wanted. */
  openCard: (key: ObjectKey) => void;
  follow: (mark: FeedMark) => void;
  openChange: (session: string, change: string) => void;
  ask: (about: ClusterObject) => void;
  /** The object in view changed: the address follows it. */
  focused: (object: ObjectKey | null) => void;
  showAllNamespaces: () => void;
  clearPick: () => void;
  read: (what: 'logs' | 'yaml', object: ObjectKey) => void;
  /** Reads again what a column's line says could not be read: kind ids apart by spaces, or 'all'. */
  retry: (kinds: string) => void;
  /** The drawer lies over the page, so Escape closes it and leaves the page as it is. */
  drawerOver: () => boolean;
}

/** Somewhere to go: from the find box, a list row, a link or the address. */
export type Target = { object: ObjectKey; ring?: boolean } | { stack: TileKey } | { namespace: string; ring?: boolean } | { everything: true };

const ANIM_MS = 560;
/** Each frame the camera closes this share of the distance to where it is going. */
const CAMERA_STEP = 0.26;
const HOVER_DELAY_MS = 320;
const INTRO_MS = 800;
const RING_MS = 1800;

/** One card on the page: its elements, where it is, and what it last drew. */
interface Drawn {
  el: HTMLDivElement;
  badge: HTMLElement | null;
  tile: Tile;
  on: boolean;
  off: boolean;
  opacity: number;
  /** Where it goes, in layout units. */
  rect: Rect | null;
  /** Where its tile is on screen now; `drawnAt` differs while it is lifted beside its tile. */
  s0: Rect | null;
  drawnAt: Rect | null;
  lift: { m: number; to: number; full: number; progress: number; side: 1 | -1; gap: number; up: boolean };
  level: Level | -1;
  before: number;
  /** What the drawn content depends on, to draw it only when that changes. */
  key: string;
  stamp: string;
  classes: string;
  z: number | '';
  status: Status;
  fed: readonly FeedMark[];
  aim: boolean;
  one: OneDetail | null;
  many: ManyDetail | null;
  detail: string;
  revision: number;
  /** What is typed in a stack's find box. */
  query: string;
}

interface Anim {
  start: number;
  from: ReadonlyMap<TileKey, Rect>;
  /** Between the grid and a graph: the column titles and labels are hidden while it runs. */
  swap: boolean;
}

const slug = (key: string) => key.replace(/[^A-Za-z0-9_-]+/g, '-');

const mix = (a: Rect, b: Rect, e: number): Rect => ({ x: a.x + (b.x - a.x) * e, y: a.y + (b.y - a.y) * e, w: a.w + (b.w - a.w) * e, h: a.h + (b.h - a.h) * e });

export class ClusterEngine {
  private readonly dom: Stage = buildStage();
  private readonly heads = new Heads(this.dom);
  private readonly bar = new Bar(this.dom);
  private readonly wires = new Wires(this.dom);
  private readonly calm = typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-reduced-motion: reduce)') : null;

  /** The person asked for less motion: nothing moves on its own. */
  get reduced(): boolean {
    return !!this.calm?.matches;
  }
  private readonly touch = typeof window.matchMedia === 'function' ? window.matchMedia('(hover: none)') : null;

  host: Host | null = null;
  private scene: Scene | null = null;
  private layout: AnyLayout | null = null;
  private viewport: Viewport = { width: 0, height: 0 };
  /** What the current layout was made for, to tell a press from a change in the cluster. */
  private madeFor = { sel: null as TileKey | null, namespaces: '', phase: '' };
  private cards = new Map<TileKey, Drawn>();
  /** Where the camera is, and where it is going. */
  private v: Camera = { k: 1, x: 0, y: 0 };
  private g: Camera = { k: 1, x: 0, y: 0 };
  /** The clicked object or stack. */
  private sel: Picked | null = null;
  private home: Camera | null = null;
  private dest: Camera | null = null;
  private graphed = false;
  private anim: Anim | null = null;
  private frame = 0;
  private hovered: TileKey | null = null;
  private hot: TileKey[] = [];
  /** The card the keyboard is on, and where the pointer is. */
  kb: TileKey | null = null;
  pointer: { x: number; y: number } | null = null;
  dragging = false;
  rolling = false;
  private slots = new Map<TileKey, HTMLDivElement>();
  private dim = 0;
  private intro = 0;
  private pending: Target | null = null;
  private ring: TileKey | null = null;
  private readonly input: Input;
  private data: Reads | null = null;
  /** What the last scene said, apart from the snapshot, so the same words are not painted twice. */
  private said = '';
  /** While the scrollbar's thumb is held: how far from its top the pointer took it. */
  private grab: number | null = null;

  constructor() {
    this.input = input(this, this.dom);
    void document.fonts?.ready.then(() => {
      if (this.layout && this.heads.remeasure()) this.sync();
    });
  }

  /* ---------- On and off the page ---------- */

  /** Puts the page into `parent`. Returns how to take it out again. */
  attach(parent: HTMLElement, host: Host): () => void {
    this.host = host;
    parent.appendChild(this.dom.stage);
    const stops = [this.input.listen()];
    if (typeof ResizeObserver === 'function') {
      const watch = new ResizeObserver(() => this.sync());
      watch.observe(this.dom.stage);
      stops.push(() => watch.disconnect());
    }
    this.sync();
    this.go();
    return () => {
      for (const stop of stops) stop();
      cancelAnimationFrame(this.frame);
      this.frame = 0;
      this.pointer = this.kb = null;
      this.dragging = false;
      this.setHover(null);
      this.dom.stage.remove();
    };
  }

  destroy(): void {
    this.input.stop();
    cancelAnimationFrame(this.frame);
    clearTimeout(this.dim);
    clearTimeout(this.intro);
    this.dom.stage.remove();
  }

  /** New state. The same state again changes nothing. */
  update(scene: Scene): void {
    const previous = this.scene;
    const said = JSON.stringify([
      scene.namespaces,
      [...scene.fed].map(([key, marks]) => [key, marks.map((m) => m.item + m.head + m.button.words)]),
      [...scene.aimed],
      scene.pick,
      [...scene.rollouts],
    ]);
    if (previous?.snapshot === scene.snapshot && said === this.said) return;
    this.said = said;
    this.scene = scene;
    this.sync();
    if (scene.pick && scene.pick !== previous?.pick) this.show();
  }

  /* ---------- Layout ---------- */

  private reads(snapshot: ClusterSnapshot): Reads {
    return {
      model: snapshot.model,
      context: { now: Date.now(), usage: snapshot.usage, pods: snapshot.pods },
      events: snapshot.events,
      rollouts: this.scene!.rollouts,
    };
  }

  private lay(snapshot: ClusterSnapshot, viewport: Viewport): AnyLayout {
    if (this.sel) {
      const graph = graphLayout(snapshot.model, { picked: this.sel, viewport });
      if (graph) return graph;
      /* What was clicked is gone from the cluster. */
      this.sel = null;
      this.host?.focused(null);
    }
    const namespaces = this.scene!.namespaces;
    if (viewport.width >= WIDE_AT) this.heads.measure(new Set(scope(snapshot.model, namespaces).map((o) => o.namespace)));
    return gridLayout(snapshot.model, { picked: namespaces, viewport, labelHeight: this.heads.labelHeight, notes: headNotes(snapshot, namespaces).map((n) => n.column) });
  }

  private selKey(): TileKey | null {
    return this.sel === null ? null : typeof this.sel === 'string' ? this.sel : this.sel.key;
  }

  /** Draws the current state: lays out again, moving only what moved. The first read is drawn by ClusterStates.tsx. */
  private sync(): void {
    const snapshot = this.scene?.snapshot;
    const box = this.dom.stage.getBoundingClientRect();
    if (!snapshot || snapshot.phase === 'skeleton' || !box.width) return;
    this.data = this.reads(snapshot);
    const viewport = { width: box.width, height: box.height };
    const first = !this.layout;
    const sized = !first && (viewport.width !== this.viewport.width || viewport.height !== this.viewport.height);
    const next = this.lay(snapshot, viewport);
    const made = { sel: this.selKey(), namespaces: this.scene!.namespaces.join(), phase: snapshot.phase };
    const pressed = made.sel !== this.madeFor.sel || made.namespaces !== this.madeFor.namespaces;

    if (this.layout && !sized && made.sel === this.madeFor.sel && sameGeometry(this.layout, next)) {
      this.layout = next;
      for (const [key, card] of this.cards) card.tile = next.tiles.get(key) ?? card.tile;
    } else {
      /* A grid keeps its place when the window or the cluster changes under it. */
      const keep =
        this.layout?.mode === 'grid' && !this.sel && !this.graphed && !this.dest && (made.namespaces === this.madeFor.namespaces || this.layout.deep)
          ? anchorOf(this.layout, this.viewport, this.v, sized)
          : null;
      this.viewport = viewport;
      /* A press moves the cards, and so does a change in a cluster already read. While the first read is still
         filling the page in, they are put in place without a move. */
      const animate = !first && !sized && (pressed || (snapshot.phase === 'ready' && this.madeFor.phase === 'ready'));
      this.relayout(next, animate);
      if (first) this.enter();
      if (keep && next.mode === 'grid') {
        const kept = keepAnchor(next, viewport, keep);
        if (kept) this.v = this.g = kept;
      }
    }
    this.madeFor = made;
    this.paint();
    this.flush();
    this.go();
  }

  private relayout(next: AnyLayout, animate: boolean): void {
    const from = new Map<TileKey, Rect>();
    for (const [key, card] of this.cards) if (card.on && !card.off && card.s0) from.set(key, card.s0);
    for (const [key, card] of this.cards) {
      const rect = next.rects.get(key);
      if (!rect && !from.has(key)) {
        this.drop(key, card);
        continue;
      }
      card.on = !!rect;
      if (!rect) continue;
      card.rect = rect;
      card.tile = next.tiles.get(key)!;
    }
    const { stage } = this.dom;
    this.layout = next;
    stage.classList.toggle('deep', next.mode === 'grid' && next.deep);
    stage.classList.toggle('narrow', this.viewport.width < WIDE_AT);
    this.v = this.dest ? clampCamera(next, this.viewport, this.dest) : openingCamera(next, this.viewport);
    this.g = { ...this.v };
    this.dest = null;
    const swap = this.graphed !== !!this.sel;
    this.graphed = !!this.sel;
    this.anim = animate && !this.calm?.matches && from.size ? { start: performance.now(), from, swap } : null;
    /* Cards that are not in the new layout stay only while they fade out. */
    if (!this.anim) for (const [key, card] of this.cards) if (!card.on) this.drop(key, card);
    if (this.sel) this.heads.clearLanes();
    else this.heads.forget();
    stage.classList.toggle('graph', !!this.sel);
    this.setHover(null);
    this.kb = null;
  }

  /* ---------- The entrance, once ---------- */

  private enter(): void {
    const layout = this.layout!;
    if (this.calm?.matches) return;
    this.dom.stage.classList.add('enter');
    this.ensure();
    const { box } = layout;
    for (const [key, card] of this.cards) {
      const r = layout.rects.get(key);
      if (r) card.el.style.animationDelay = `${Math.round((200 * (r.y - box.y)) / (box.h || 1) + (60 * (r.x - box.x)) / (box.w || 1))}ms`;
    }
    this.intro = window.setTimeout(() => {
      this.dom.stage.classList.remove('enter');
      for (const card of this.cards.values()) card.el.style.animationDelay = '';
    }, INTRO_MS);
  }

  /* ---------- Cards ---------- */

  private make(key: TileKey, tile: Tile, rect: Rect): Drawn {
    const el = document.createElement('div');
    el.id = `c-${slug(key)}`;
    el.setAttribute('role', 'button');
    el.dataset.card = key;
    el.style.display = 'none';
    this.dom.stage.insertBefore(el, this.dom.nub);
    const card: Drawn = {
      el,
      badge: null,
      tile,
      on: true,
      off: true,
      opacity: 0,
      rect,
      s0: null,
      drawnAt: null,
      lift: { m: 1, to: 1, full: 1, progress: 0, side: -1, gap: 10, up: false },
      level: -1,
      before: -1,
      key: '',
      stamp: '',
      classes: '',
      z: '',
      status: { tone: 'ok', text: '' },
      fed: [],
      aim: false,
      one: null,
      many: null,
      detail: '',
      revision: 0,
      query: '',
    };
    this.cards.set(key, card);
    return card;
  }

  private drop(key: TileKey, card: Drawn): void {
    card.el.remove();
    card.badge?.remove();
    this.cards.delete(key);
  }

  /** Makes the cards on or near the screen that are not made yet. A row off it has none until it comes near. */
  private ensure(): void {
    const layout = this.layout!;
    for (const key of visibleTiles(layout, this.viewport, this.v)) {
      if (this.cards.has(key)) continue;
      const card = this.make(key, layout.tiles.get(key)!, layout.rects.get(key)!);
      this.paintCard(key, card);
    }
  }

  private isAimed(tile: Tile): boolean {
    const aimed = this.scene!.aimed;
    if (!aimed.size) return false;
    return isStack(tile) ? tile.members.some((x) => aimed.has(x.key)) : aimed.has(tile.key);
  }

  /** What a card says, apart from its size: nothing here moves it. */
  private paintCard(key: TileKey, card: Drawn): void {
    const reads = this.data!;
    const tile = card.tile;
    card.fed = fedOf(tile, this.scene!.fed);
    card.many = isStack(tile) ? manyDetail(reads, tile, this.scene!.fed) : null;
    card.status = card.many ? card.many.stack.status : oneStatus(reads, tile as ClusterObject);
    card.aim = this.isAimed(tile);
    /* What a large card holds is read again, and drawn again only if it reads differently. */
    card.one = null;
    if (card.many || card.level >= 3) {
      if (!card.many) card.one = oneDetail(reads, tile as ClusterObject);
      const detail = JSON.stringify(card.many ?? card.one);
      if (detail !== card.detail) {
        card.detail = detail;
        card.revision++;
      }
    } else card.detail = '';

    const n = card.fed.length;
    const selected = key === this.selKey();
    card.stamp = `${card.status.tone}|${card.status.text}|${selected}|${card.fed.map((m) => m.item + m.head).join()}|${card.revision}`;
    if (n && !card.badge) {
      card.badge = document.createElement('b');
      card.badge.className = 'fm';
      card.badge.hidden = true;
      card.badge.setAttribute('aria-hidden', 'true');
      card.badge.style.zIndex = String((card.z || 2) as number + 1);
      this.dom.stage.insertBefore(card.badge, this.dom.nub);
    }
    if (card.badge) {
      setText(card.badge, n ? String(n) : '');
      if (!n) card.badge.hidden = true;
      card.badge.classList.toggle('aim', card.aim);
    }
    const missing = !isStack(tile) && tile.detail.level === 'missing';
    const classes = `g-${tile.column}${isStack(tile) ? ' pile' : ''}${card.status.tone === 'new' ? ' new' : ''}${n ? ' fed' : ''}${card.aim ? ' aim' : ''}${selected ? ' sel' : ''}${missing ? ' lost' : ''}`;
    if (classes !== card.classes) {
      card.classes = classes;
      const kept = ['hot', 'me', 'up', 'flash'].filter((c) => card.el.classList.contains(c));
      card.el.className = [classes, ...kept].join(' ');
    }
    card.el.setAttribute('aria-label', `${tileTitle(tile)}: ${card.status.text}${n ? `. ${plural(n, 'item')} in the Feed` : ''}`);
  }

  /** Everything that changes without moving anything. */
  private paint(): void {
    const layout = this.layout!;
    const snapshot = this.scene!.snapshot!;
    for (const [key, card] of this.cards) if (card.on) this.paintCard(key, card);
    this.ensure();

    const aimed = this.aimedTiles();
    this.dom.stage.classList.toggle('aimed', aimed.length > 0);
    if (layout.mode === 'grid') this.heads.paint(layout, this.scene!.fed, (key) => this.isAimed(layout.tiles.get(key)!), headNotes(snapshot, this.scene!.namespaces));
    const deep = layout.mode === 'grid' && layout.deep;
    setText(this.dom.fit, deep ? 'Fit to width' : 'Fit to screen');
    paintFocus(this.dom, layout.mode === 'graph' ? layout : null);
    /* With nothing on the page there is nothing to zoom, and no object to move to or click. */
    const bare = layout.rects.size === 0;
    setHidden(this.dom.zoom, bare);
    setText(
      this.dom.hint,
      bare
        ? ''
        : hintText({
            graph: !!this.sel,
            deep,
            width: this.viewport.width,
            stacks: [...layout.tiles.values()].some(isStack),
            aimed: aimed.length,
            touch: !!this.touch?.matches,
            mac: /Mac|iP/.test(navigator.platform),
          }),
    );
  }

  /** The tiles the picked Feed card names, in the order they are drawn. */
  private aimedTiles(): TileKey[] {
    const layout = this.layout!;
    if (!this.scene!.aimed.size) return [];
    return [...layout.rects.keys()].filter((key) => this.isAimed(layout.tiles.get(key)!));
  }

  /* ---------- Hover and keyboard focus ---------- */

  /** What a card touches, as the cards on screen: a folded neighbour counts as its stack. */
  private reach(key: TileKey): TileKey[] {
    const layout = this.layout!;
    const model = this.scene!.snapshot!.model;
    const tile = layout.tiles.get(key);
    if (!tile) return [];
    const out = new Set<TileKey>();
    for (const one of isStack(tile) ? tile.members.map((x) => x.key) : [tile.key]) {
      for (const near of [...neighboursOf(model, one), ...familyOf(model, one)]) out.add(layout.into.get(near) ?? near);
    }
    out.delete(key);
    return [...out];
  }

  private setHover(key: TileKey | null): void {
    if (key === this.hovered) return;
    for (const k of this.hot) this.cards.get(k)?.el.classList.remove('hot', 'me');
    this.hovered = key;
    this.hot = key ? [key, ...this.reach(key)].filter((k) => this.cards.get(k)?.on) : [];
    for (const k of this.hot) this.cards.get(k)!.el.classList.add('hot');
    const card = key ? this.cards.get(key) : undefined;
    card?.el.classList.add('me');
    const { stage } = this.dom;
    /* The rest of the page fades only once the pointer rests on a card, so the colours stay full while you move across it. */
    clearTimeout(this.dim);
    stage.classList.remove('peek');
    if (!this.sel && key) this.dim = window.setTimeout(() => stage.classList.add('peek'), this.calm?.matches ? 0 : HOVER_DELAY_MS);
    stage.classList.toggle('over', !!key);
    if (card && this.kb) stage.setAttribute('aria-activedescendant', card.el.id);
    else stage.removeAttribute('aria-activedescendant');
  }

  /** The tile under a point. The open card is drawn only: the pointer is tested against the tiles. */
  private hit(p: { x: number; y: number }): TileKey | null {
    for (const key of this.layout?.rects.keys() ?? []) {
      const s = this.cards.get(key)?.s0;
      if (s && p.x >= s.x - 1 && p.x <= s.x + s.w + 1 && p.y >= s.y - 1 && p.y <= s.y + s.h + 1) return key;
    }
    return null;
  }

  /* ---------- One frame ---------- */

  go(): void {
    if (!this.frame && this.layout && this.dom.stage.isConnected) this.frame = requestAnimationFrame((now) => this.draw(now));
  }

  private draw(now: number): void {
    this.frame = 0;
    let e = 1;
    let more = false;
    const anim = this.anim;
    if (anim) {
      const p = Math.min(1, (now - anim.start) / ANIM_MS);
      e = p < 0.5 ? 4 * p ** 3 : 1 - (-2 * p + 2) ** 3 / 2;
      if (p >= 1) this.anim = null;
      else more = true;
    } else {
      const { v, g } = this;
      const step = this.calm?.matches ? 1 : CAMERA_STEP;
      const to = { k: v.k + (g.k - v.k) * step, x: v.x + (g.x - v.x) * step, y: v.y + (g.y - v.y) * step };
      if (Math.abs(g.k / to.k - 1) < 0.0006 && Math.abs(g.x - to.x) < 0.3 && Math.abs(g.y - to.y) < 0.3) this.v = { ...g };
      else {
        this.v = to;
        more = true;
      }
    }
    this.ensure();

    for (const [key, card] of this.cards) {
      if (!card.on) {
        const from = anim?.from.get(key);
        if (from) {
          card.s0 = from;
          card.opacity = Math.max(0, 1 - e * 2.6);
        } else card.opacity = 0;
        continue;
      }
      let s = onScreen(card.rect!, this.v);
      card.opacity = 1;
      if (anim) {
        const from = anim.from.get(key);
        if (from) s = mix(from, s, e);
        else card.opacity = Math.max(0, e * 2 - 1);
      }
      card.s0 = s;
    }

    const still = !anim && !this.dragging && !this.rolling;
    const onKb = this.kb ? this.cards.get(this.kb) : undefined;
    const at = onKb?.on && onKb.s0 ? { x: onKb.s0.x + onKb.s0.w / 2, y: onKb.s0.y + onKb.s0.h / 2 } : this.pointer;
    this.setHover(still && at ? (onKb?.on ? this.kb : this.hit(at)) : null);

    const lifted = this.place();
    this.standIns(lifted);
    this.labels();
    this.lines();
    if (more) this.go();
  }

  /** A card's width in tiles: a stack is two in the grid. */
  private tilesWide(card: Drawn): number {
    return this.sel || !card.rect ? 1 : card.rect.w / TILE_W;
  }

  /** Puts every card where it is now and draws what changed in it. Returns the cards lifted beside their tiles. */
  private place(): TileKey[] {
    const lifted: TileKey[] = [];
    const { viewport } = this;
    const layout = this.layout!;
    const band = layout.mode === 'grid' ? layout.band : 40;
    const roof = this.sel ? 6 : band + 5;
    const hovered = this.hovered ? this.cards.get(this.hovered) : undefined;
    const hoveredWidth = hovered?.s0 ? hovered.s0.w / this.tilesWide(hovered) : 0;
    /* A tile too small to read opens beside itself under the pointer. */
    const grow = hovered && hoveredWidth < 250 ? Math.min(6, 300 / hoveredWidth) : 1;
    let more = false;

    for (const [key, card] of this.cards) {
      const { el, lift, badge } = card;
      if (card.opacity <= 0 || !card.s0) {
        if (!card.off) {
          card.off = true;
          el.style.display = 'none';
        }
        if (badge) badge.hidden = true;
        lift.m = lift.to = 1;
        lift.up = false;
        continue;
      }
      const s = card.s0;
      let to = 1;
      if (grow > 1 && card.on && key === this.hovered) {
        to = grow;
        lift.full = grow;
        const fullHeight = s.h * (1 + (grow - 1) * 1.22);
        const gapAbove = card.fed.length ? 18 : 10;
        const above = s.y - gapAbove - fullHeight >= roof;
        const below = s.y + s.h + 10 + fullHeight <= viewport.height - 6;
        lift.side = above || (!below && s.y - roof > viewport.height - s.y - s.h) ? -1 : 1;
        lift.gap = lift.side < 0 ? gapAbove : 10;
      }
      lift.to = to;
      lift.m += (to - lift.m) * (this.calm?.matches ? 1 : 0.3);
      if (Math.abs(to - lift.m) < 0.004) lift.m = to;
      else more = true;

      const m = lift.m;
      const q = this.tilesWide(card);
      const w = s.w * (1 + (m - 1) / q);
      const h = s.h * (1 + (m - 1) * 1.22);
      const typeWidth = w / (1 + (q - 1) / m);
      let x = s.x + s.w / 2 - w / 2;
      let y = s.y + s.h / 2 - h / 2;
      /* `progress` runs from 0 (the card is its tile) to 1 (open, clear of the tile), so it slides out and back. */
      lift.up = m > 1.01;
      if (lift.up) {
        lifted.push(key);
        const p = (lift.progress = Math.min(1, (m - 1) / ((lift.full || m) - 1)));
        x = Math.max(6, Math.min(viewport.width - w - 6, x));
        y = lift.side < 0 ? s.y + s.h - (s.h + lift.gap) * p - h : s.y + (s.h + lift.gap) * p;
        y = Math.max(roof, Math.min(viewport.height - h - 6, y));
      }
      const out = x > viewport.width || y > viewport.height || x + w < 0 || y + h < 0;
      if (out !== card.off) {
        card.off = out;
        el.style.display = out ? 'none' : '';
      }
      if (badge) badge.hidden = out || !card.fed.length;
      if (out) continue;
      card.drawnAt = { x, y, w, h };
      place(el, card.drawnAt);
      el.style.opacity = card.opacity < 1 ? card.opacity.toFixed(2) : '';
      /* The Feed's number rides on the top right corner and keeps its own size whatever the card's. */
      if (badge && card.fed.length) {
        const bx = lift.up ? s.x + s.w : x + w;
        const by = lift.up ? s.y : y;
        badge.style.transform = `translate(${(bx - (card.aim ? 16 : 13)).toFixed(1)}px,${(by - (card.aim ? 13 : 10)).toFixed(1)}px)`;
        badge.style.opacity = el.style.opacity;
      }
      const z = m > 1.01 ? 20 + Math.round(m * 10) + (key === this.hovered ? 60 : 0) : key === this.selKey() ? 4 : '';
      if (z !== card.z) {
        card.z = z;
        el.style.zIndex = String(z);
        el.classList.toggle('up', m > 1.01);
        if (badge) badge.style.zIndex = String((z || 2) as number + 1);
      }
      this.fill(key, card, w, typeWidth, q, m);
    }
    if (more) this.go();
    return lifted;
  }

  /** Draws a card's content for its size, only when the size's level or what it says has changed. */
  private fill(key: TileKey, card: Drawn, width: number, typeWidth: number, tiles: number, m: number): void {
    const selected = key === this.selKey();
    const stack = isStack(card.tile);
    /* The level goes by the width of the type: a stack is read as if it were one tile wide. */
    const l = cardLevel({ width, tiles: width / typeWidth, otherSelected: !!this.sel && !selected, stack });
    const active = isActive({ width: card.s0!.w, tiles, selected, lift: m });
    const drawKey = `${l}${active ? 'a' : ''}${card.stamp}`;
    if (drawKey !== card.key) {
      card.before = card.level;
      card.key = drawKey;
      card.level = l;
      card.el.dataset.l = String(l);
      this.render(card, l, active, selected);
      const tile = card.tile;
      if (active && l >= 3 && !isStack(tile)) this.host?.openCard(tile.key);
    }
    card.el.style.setProperty('--z', String(typeScale(l, typeWidth)));
  }

  private face(card: Drawn, level: Level, active: boolean, selected: boolean): Node[] {
    const tile = card.tile;
    const look = { level, active, selected, before: card.before };
    if (isStack(tile)) return stackFace(tile, card.many!, card.fed, look, card.query);
    const detail = () => {
      if (!card.one) {
        card.one = oneDetail(this.data!, tile);
        card.detail = JSON.stringify(card.one);
      }
      return card.one;
    };
    return cardFace(tile, card.status, card.fed, detail, look);
  }

  /** Writes a card, keeping the keyboard where it was inside it. */
  private render(card: Drawn, level: Level, active: boolean, selected: boolean): void {
    const el = card.el;
    const focused = document.activeElement instanceof HTMLElement && el.contains(document.activeElement) ? document.activeElement : null;
    const act = focused?.dataset.do;
    const caret = focused instanceof HTMLInputElement ? [focused.selectionStart, focused.selectionEnd] : null;
    el.replaceChildren(...this.face(card, level, active, selected));
    /* A card is a button. One open wide enough to hold buttons and links of its own is a group around them:
       a button may not contain another. */
    el.setAttribute('role', el.querySelector('a[href], button, input') ? 'group' : 'button');
    if (!focused) return;
    const again = act ? [...el.querySelectorAll<HTMLElement>('[data-do]')].find((b) => b.dataset.do === act) : el.querySelector<HTMLInputElement>('.pfind');
    if (again) {
      again.focus({ preventScroll: true });
      if (caret && again instanceof HTMLInputElement) again.setSelectionRange(caret[0]!, caret[1]!);
    } else this.dom.stage.focus({ preventScroll: true });
  }

  /*
   * While a tile's card is open beside it, or sliding back into it, a stand-in draws the tile where it was, at the
   * size and level it had. The one under the pointer has a ring. A small pointer joins the open card to its tile.
   */
  private standIns(lifted: readonly TileKey[]): void {
    for (const [key, slot] of this.slots) {
      if (lifted.includes(key)) continue;
      slot.remove();
      this.slots.delete(key);
    }
    for (const key of lifted) {
      const card = this.cards.get(key)!;
      const s = card.s0!;
      const tiles = this.tilesWide(card);
      const typeWidth = s.w / tiles;
      const level = cardLevel({ width: s.w, tiles, otherSelected: !!this.sel && key !== this.selKey(), stack: isStack(card.tile) });
      const on = key === this.hovered;
      const drawn = `${level}|${card.classes}|${card.stamp}|${on}`;
      let slot = this.slots.get(key);
      if (!slot) {
        slot = document.createElement('div');
        slot.setAttribute('aria-hidden', 'true');
        this.dom.stage.appendChild(slot);
        this.slots.set(key, slot);
      }
      if (slot.dataset.drawn !== drawn) {
        slot.dataset.drawn = drawn;
        slot.className = `slot ${card.classes}${on ? ' on' : ''}`;
        slot.dataset.l = String(level);
        slot.style.setProperty('--z', String(typeScale(level, typeWidth)));
        slot.replaceChildren(...this.face(card, level, false, key === this.selKey()));
        /* A stand-in is a picture of a card: nothing in it can be pressed. */
        for (const el of slot.querySelectorAll<HTMLElement>('button, input')) el.setAttribute('tabindex', '-1');
      }
      place(slot, s);
    }

    const { nub } = this.dom;
    const card = this.hovered ? this.cards.get(this.hovered) : undefined;
    const s = card?.s0;
    const t = card?.drawnAt;
    const shown =
      !!card && !!s && !!t && card.lift.up && !card.off && card.lift.progress > 0.5 && (card.lift.side < 0 ? t.y + t.h <= s.y - 6 : t.y >= s.y + s.h + 6);
    setHidden(nub, !shown);
    if (!shown) return;
    const cls = `nub ${card.classes}${card.lift.side < 0 ? '' : ' dn'}`;
    if (nub.className !== cls) nub.className = cls;
    const height = card.lift.gap - 3;
    const x = Math.max(t.x + 8, Math.min(t.x + t.w - 22, s.x + s.w / 2 - 7));
    nub.style.height = `${height}px`;
    nub.style.opacity = ((card.lift.progress - 0.5) * 2).toFixed(2);
    nub.style.transform = `translate(${x.toFixed(1)}px,${(card.lift.side < 0 ? t.y + t.h - 1 : t.y - height + 1).toFixed(1)}px)`;
  }

  private labels(): void {
    const layout = this.layout!;
    const { hint, heads, lanes } = this.dom;
    const swap = !!this.anim?.swap;
    hint.style.opacity = !this.sel && this.g.k > fitCamera(layout, this.viewport).k * 1.25 ? '0' : '1';
    heads.style.opacity = lanes.style.opacity = swap || this.sel ? '0' : '1';
    this.bar.paint(layout, this.viewport, this.v, !this.sel && !swap, this.grabbed);
    if (!this.sel && layout.mode === 'grid') this.heads.place(layout, this.viewport, this.v);
  }

  /** The lines: every link of a graph, or what the card under the pointer touches in the grid. */
  private lines(): void {
    const layout = this.layout!;
    const out: Wire[] = [];
    const n = (value: number) => value.toFixed(1);
    if (layout.mode === 'graph') {
      for (const link of layout.links) {
        const a = this.cards.get(link.a);
        const b = this.cards.get(link.b);
        if (!a?.drawnAt || !b?.drawnAt || a.off || b.off) continue;
        const from = a.drawnAt;
        const to = b.drawnAt;
        const lit = !!this.hovered && (link.a === this.hovered || link.b === this.hovered);
        const opacity = Math.min(a.opacity, b.opacity);
        const tall = layout.tall;
        const x1 = tall ? from.x + from.w / 2 : from.x + from.w;
        const y1 = tall ? from.y + from.h : from.y + from.h / 2;
        const x2 = tall ? to.x + to.w / 2 : to.x;
        const y2 = tall ? to.y : to.y + to.h / 2;
        const dx = tall ? 0 : Math.max(28, (x2 - x1) / 2);
        const dy = tall ? Math.max(14, (y2 - y1) / 2) : 0;
        out.push({
          tag: 'path',
          cls: `${link.kind}${link.many ? ' many' : ''}${lit ? ' lit' : ''}`,
          d: `M${n(x1)} ${n(y1)}C${n(x1 + dx)} ${n(y1 + dy)} ${n(x2 - dx)} ${n(y2 - dy)} ${n(x2)} ${n(y2)}`,
          ...(opacity < 1 ? { opacity: opacity * 0.5 } : {}),
        });
        if (!tall && (lit || layout.links.length < 14) && x2 - x1 > 78 && opacity === 1) {
          out.push({ tag: 'text', cls: link.kind, x: n((x1 + x2) / 2), y: n((y1 + y2) / 2 - 5), text: link.verb });
        }
      }
    } else {
      const card = this.hovered ? this.cards.get(this.hovered) : undefined;
      if (card?.drawnAt) {
        const mid = (r: Rect) => [r.x + r.w / 2, r.y + r.h / 2] as const;
        const a = mid(card.lift.up ? card.s0! : card.drawnAt);
        const model = this.scene!.snapshot!.model;
        for (const key of this.hot.slice(1)) {
          const other = this.cards.get(key);
          if (!other?.drawnAt || other.off) continue;
          const b = mid(other.drawnAt);
          const owns = model.objects.get(this.hovered as ObjectKey)?.owner === key || model.objects.get(key as ObjectKey)?.owner === this.hovered;
          const nx = (b[1] - a[1]) * 0.12;
          const ny = (a[0] - b[0]) * 0.12;
          out.push({
            tag: 'path',
            cls: `${owns ? 'own' : 'use'} lit`,
            d: `M${n(a[0])} ${n(a[1])}Q${n((a[0] + b[0]) / 2 + nx)} ${n((a[1] + b[1]) / 2 + ny)} ${n(b[0])} ${n(b[1])}`,
          });
        }
      }
    }
    this.wires.paint(out);
  }

  /* ---------- What a person does ---------- */

  /** Shows only what one object or stack is tied to. */
  pick(key: TileKey): void {
    const layout = this.layout;
    if (!layout || key === this.selKey()) return;
    const tile: Tile | undefined = layout.tiles.get(key) ?? this.scene!.snapshot!.model.objects.get(key as ObjectKey);
    if (!tile) return;
    if (!this.sel) this.home = { ...this.v };
    this.sel = isStack(tile) ? tile : tile.key;
    this.sync();
    this.host?.focused(this.where());
  }

  back(): void {
    if (!this.sel) return;
    this.sel = null;
    this.dest = this.home;
    this.home = null;
    this.sync();
    this.host?.focused(null);
  }

  /** The object in view: the clicked one, or the owner of the clicked stack. */
  where(): ObjectKey | null {
    if (this.sel === null) return null;
    return typeof this.sel === 'string' ? this.sel : this.sel.owner;
  }

  zoomBy(factor: number, x?: number, y?: number): void {
    if (this.anim || !this.layout) return;
    this.g = zoomAt(this.layout, this.viewport, this.g, factor, x, y);
    this.go();
  }

  panBy(dx: number, dy: number): void {
    if (!this.layout) return;
    this.g = pan(this.layout, this.viewport, this.g, dx, dy);
    this.go();
  }

  /** The camera jumps to where it is going: under a finger or a dragged thumb there is no glide. */
  snap(): void {
    this.v = { ...this.g };
  }

  get moving(): boolean {
    return this.anim !== null;
  }

  get grabbed(): boolean {
    return this.grab !== null;
  }

  hold(offset: number | null): void {
    this.grab = offset;
  }

  /** Drags the thumb so that the pointer is `y` pixels down the track. */
  drag(y: number): void {
    const layout = this.layout;
    if (!layout || layout.mode !== 'grid' || this.grab === null) return;
    const max = layout.box.h * this.g.k - (this.viewport.height - layout.inset.t - layout.inset.b);
    const at = max * Math.min(1, Math.max(0, (y - this.grab) / Math.max(1, this.bar.height - this.bar.thumbHeight)));
    this.g = clampCamera(layout, this.viewport, { k: this.g.k, x: this.g.x, y: layout.inset.t - layout.box.y * this.g.k - at });
    this.snap();
    this.go();
  }

  get thumbHeight(): number {
    return this.bar.thumbHeight;
  }

  private fit(): void {
    if (!this.layout) return;
    this.g = resetCamera(this.layout, this.viewport, this.g);
    this.go();
  }

  /** Escape: the picked Feed card first when nothing is in view, else back to the grid, else zoom out. */
  escape(): void {
    if (!this.where() && this.scene?.pick) this.host?.clearPick();
    else if (this.sel) this.back();
    else if (this.layout && isZoomed(this.layout, this.viewport, this.g)) this.fit();
  }

  private toRow(namespace: string): boolean {
    if (this.layout?.mode !== 'grid') return false;
    const camera = rowCamera(this.layout, this.viewport, namespace);
    if (!camera) return false;
    this.g = camera;
    this.go();
    return true;
  }

  /** A click on the page: the tile under it. */
  click(p: { x: number; y: number }): void {
    const key = this.hit(p);
    if (key) this.pick(key);
  }

  /** Page Up and Page Down, Home, End, the arrows, Enter and Space. True when the key was taken. */
  key(key: string): boolean {
    const layout = this.layout;
    if (!layout) return false;
    const paged = this.sel ? null : pageCamera(layout, this.viewport, this.g, key);
    if (paged) {
      this.kb = this.pointer = null;
      this.g = paged;
      this.go();
      return true;
    }
    if (!key.startsWith('Arrow')) {
      if ((key !== 'Enter' && key !== ' ') || !this.kb || document.activeElement !== this.dom.stage) return false;
      this.pick(this.kb);
      return true;
    }
    this.pointer = null;
    const current = this.kb && this.cards.get(this.kb)?.on ? this.kb : (this.hovered ?? this.selKey());
    const best = neighbourTile(layout, this.viewport, this.v, current, key);
    if (best) {
      this.kb = best;
      this.g = followTile(layout, this.viewport, this.v, best);
      this.go();
    }
    return true;
  }

  blur(): void {
    if (!this.kb) return;
    this.kb = null;
    this.go();
  }

  /** What is typed in a stack's find box. */
  search(pile: TileKey, query: string): void {
    const card = this.cards.get(pile);
    if (!card?.many) return;
    card.query = query;
    card.el.querySelector('.plist')?.replaceChildren(...memberRows(card.many.stack, query));
  }

  /** A press on something with a data-do. */
  act(what: string): void {
    const host = this.host;
    const split = (text: string) => {
      const at = text.indexOf(':');
      return at < 0 ? [text, ''] : [text.slice(0, at), text.slice(at + 1)];
    };
    const [verb, rest] = split(what) as [string, string];
    if (verb === 'zoom') {
      const [how, namespace] = split(rest) as [string, string];
      if (how === 'in') this.zoomBy(1.6);
      else if (how === 'out') this.zoomBy(1 / 1.6);
      else if (how === 'back') this.back();
      else if (how === 'row') this.toRow(namespace);
      else this.fly({ everything: true });
    } else if (verb === 'fly') {
      this.fly(rest.startsWith('pile:') ? { stack: rest as TileKey } : { object: rest as ObjectKey });
    } else if (verb === 'chat') {
      const about = this.scene?.snapshot?.model.objects.get(rest as ObjectKey);
      if (about) host?.ask(about);
    } else if (verb === 'feed' || verb === 'prop') {
      const mark = [...(this.scene?.fed.values() ?? [])].flat().find((m) => m.item === rest);
      if (mark) return void host?.follow(mark);
      const rollout = [...(this.scene?.rollouts.values() ?? [])].find((r) => r.change === rest);
      if (rollout) host?.openChange(rollout.session, rollout.change);
    } else if (verb === 'read') {
      const [which, key] = split(rest) as ['logs' | 'yaml', string];
      host?.read(which, key as ObjectKey);
    } else if (verb === 'retry') host?.retry(rest);
  }

  /* ---------- Going somewhere ---------- */

  fly(target: Target): void {
    this.pending = target;
    this.flush();
  }

  /** Goes where was asked, once the page holds it. Gives up when the first read ends without it. */
  private flush(): void {
    const target = this.pending;
    const layout = this.layout;
    const snapshot = this.scene?.snapshot;
    /* Asked for from another page: kept until the page is on screen. */
    if (!target || !layout || !snapshot || !this.dom.stage.isConnected) return;
    const read = snapshot.phase === 'ready';
    this.pending = null;
    if ('everything' in target) {
      this.back();
      this.fit();
    } else if ('stack' in target) {
      this.pick(target.stack);
    } else if ('object' in target) {
      if (!snapshot.model.objects.has(target.object)) {
        if (!read) this.pending = target;
        else this.host?.focused(this.where());
        return;
      }
      if (target.ring) this.ring = target.object;
      this.pick(target.object);
      this.ringCard();
    } else {
      this.back();
      const { namespaces } = this.scene!;
      if (namespaces.length && !namespaces.includes(target.namespace)) {
        /* The filter would leave it out, so it is cleared; the row is there on the next layout. */
        this.pending = target;
        this.host?.showAllNamespaces();
      } else if (!this.toRow(target.namespace)) {
        if (!read) this.pending = target;
      } else if (target.ring) this.ringElement(this.heads.label(target.namespace));
    }
  }

  private ringCard(): void {
    const key = this.ring;
    if (!key || !this.layout) return;
    this.ensure();
    const card = this.cards.get(this.layout.into.get(key as ObjectKey) ?? key);
    if (!card) return;
    this.ring = null;
    this.ringElement(card.el);
  }

  private ringElement(el: HTMLElement | null): void {
    if (!el) return;
    el.classList.remove('flash');
    void el.offsetWidth;
    el.classList.add('flash');
    window.setTimeout(() => el.classList.remove('flash'), RING_MS);
  }

  /**
   * Brings what the picked Feed card names into view, at the scale the person is at. Nothing moves when one of
   * them is on screen. From the graph of some other object, the grid comes back first.
   */
  show(): void {
    const layout = this.layout;
    if (!layout || !this.scene?.pick || !this.dom.stage.isConnected) return;
    const aimed = this.aimedTiles();
    if (!aimed.length) {
      if (this.sel) {
        this.back();
        window.setTimeout(() => this.show(), this.calm?.matches ? 60 : 700);
      }
      return;
    }
    if (this.anim) {
      window.setTimeout(() => this.show(), 300);
      return;
    }
    this.g = revealCamera(layout, this.viewport, this.g, aimed);
    this.go();
  }

  /**
   * The address names an object (?object=), or stopped naming one. `back` is set when the browser's Back or
   * Forward did it, `ring` when the find box did.
   */
  address(object: ObjectKey | null, back: boolean, ring = false): void {
    if (object === this.where() && !ring) return;
    /* Already on the way there, with its ring. */
    if (this.pending && 'object' in this.pending && this.pending.object === object && !ring) return;
    if (object) this.fly({ object, ring });
    else if (this.sel && back) this.back();
    else if (this.sel) this.host?.focused(this.where());
  }
}
