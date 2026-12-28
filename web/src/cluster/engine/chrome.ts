/* What is on the page besides the cards: the stage's own elements, the column titles, the namespace labels and
   their bands, the scrollbar, the lines between cards and the two lines of words. */
import type { FeedMark } from '../../feed/cluster';
import { iconNode } from '../../ui/Icon';
import { plural } from '../../ui/words';
import { columnHeads, rowHeads, scrollbarOf, type AnyLayout, type Camera } from '../camera';
import { focusLine, type GraphLayout } from '../graph';
import { rowFed, type GridLayout, type Viewport } from '../grid';
import type { Note } from '../states';
import { isStack, type Fed, type TileKey } from '../stacks';
import { btn, h, move, setHidden, setText, svg } from './dom';
import { HeadNotes } from './notes';

export interface Stage {
  stage: HTMLDivElement;
  lanes: HTMLDivElement;
  wires: SVGSVGElement;
  heads: HTMLDivElement;
  focus: HTMLDivElement;
  hint: HTMLParagraphElement;
  bar: HTMLDivElement;
  thumb: HTMLElement;
  tip: HTMLElement;
  fit: HTMLButtonElement;
  /** The zoom buttons, not shown until there is something to zoom. */
  zoom: HTMLDivElement;
  nub: HTMLElement;
  meas: HTMLDivElement;
}

const STAGE_LABEL =
  'Every object in the cluster. Arrow keys move between objects. Enter shows only what an object depends on. Page Up and Page Down scroll when the namespaces do not all fit.';

export function buildStage(): Stage {
  const lanes = h('div', { id: 'lanes', 'aria-hidden': 'true' });
  const wires = svg('svg', { id: 'wires', 'aria-hidden': 'true' }) as SVGSVGElement;
  const heads = h('div', { id: 'heads' });
  const focus = h('div', { id: 'focus', role: 'status' });
  const hint = h('p', { id: 'zhint' });
  const thumb = h('i');
  const tip = h('b', { hidden: true });
  const bar = h(
    'div',
    {
      id: 'vbar',
      role: 'scrollbar',
      'aria-orientation': 'vertical',
      'aria-controls': 'stage',
      'aria-label': 'Scroll through the namespaces',
      'aria-valuemin': 0,
      'aria-valuemax': 100,
      'aria-valuenow': 0,
      hidden: true,
    },
    thumb,
    tip,
  );
  const zoom = (act: string, icon: 'minus' | 'plus', label: string) => {
    const button = h('button', { class: 'btn small icon', 'data-do': act, 'aria-label': label });
    button.appendChild(iconNode(icon));
    return button;
  };
  const fit = btn('Fit to screen', 'zoom:all', { small: true });
  const nub = h('i', { class: 'nub', hidden: true, 'aria-hidden': 'true' });
  const meas = h('div', { class: 'meas', 'aria-hidden': 'true' });
  const controls = h('div', { class: 'zctl', hidden: true }, zoom('zoom:out', 'minus', 'Zoom out'), zoom('zoom:in', 'plus', 'Zoom in'), fit);
  const stage = h(
    'div',
    { id: 'stage', tabindex: 0, role: 'group', 'aria-label': STAGE_LABEL },
    lanes,
    wires,
    heads,
    focus,
    hint,
    bar,
    controls,
    nub,
    meas,
  );
  return { stage, lanes, wires, heads, focus, hint, bar, thumb, tip, fit, zoom: controls, nub, meas };
}

/* ---------- Column titles, namespace labels and their bands ---------- */

const rowName = (namespace: string) => namespace || 'Cluster-wide';

interface RowLabel {
  el: HTMLButtonElement;
  /** What it says now, to write it only when that changes. */
  said: string;
  /** Its height the last time it was seen. */
  height: number;
}

export class Heads {
  private columns: HTMLElement[] = [];
  private labels = new Map<string, RowLabel>();
  /** A label's height as measured before it is drawn, plus 4 (gridLayout's `labelHeight`). */
  private measured = new Map<string, number>();
  private order: string[] = [];
  private shown = new Set<number>();
  private readonly notes: HeadNotes;

  constructor(private readonly dom: Stage) {
    this.notes = new HeadNotes(dom.stage);
  }

  /** Measures the namespaces not yet measured, all at once so the page is laid out once for them. */
  measure(namespaces: Iterable<string>): void {
    const added: [string, HTMLElement][] = [];
    for (const namespace of namespaces) {
      if (this.measured.has(namespace)) continue;
      const button = h(
        'button',
        { class: 'rlab', tabindex: -1 },
        h('span', {}, h('b', {}, rowName(namespace)), h('b', { class: 'fm' }, '00')),
        h('small', {}, '0 objects'),
      );
      this.dom.meas.appendChild(button);
      added.push([namespace, button]);
    }
    for (const [namespace, el] of added) this.measured.set(namespace, el.offsetHeight ? el.offsetHeight + 4 : 40);
    for (const [, el] of added) el.remove();
  }

  labelHeight = (namespace: string): number => this.measured.get(namespace) ?? 40;

  /** Measures again, as after the fonts arrive. True when a height changed. */
  remeasure(): boolean {
    const before = new Map(this.measured);
    if (!before.size) return false;
    this.measured.clear();
    this.measure(before.keys());
    return [...before].some(([namespace, height]) => this.measured.get(namespace) !== height);
  }

  /** The words and classes. Nothing moves here. */
  paint(layout: GridLayout, fed: Fed<FeedMark>, aimed: (key: TileKey) => boolean, notes: readonly Note[]): void {
    this.notes.paint(layout, notes);
    /* Column title: fixed text, one per group of kinds. */
    layout.columns.forEach((column, i) => {
      let el = this.columns[i];
      if (!el) {
        el = h('span');
        this.columns[i] = el;
        this.dom.heads.insertBefore(el, this.dom.heads.children[i] ?? null);
      }
      const said = `${column.id}|${column.count}`;
      if (el.dataset.said === said) return;
      el.dataset.said = said;
      el.className = `clab g-${column.id}`;
      /* A column with nothing in it is there for its line, which says why: a 0 would say the cluster has none. */
      el.replaceChildren(h('i'), document.createTextNode(column.label), ...(column.count ? [h('small', {}, String(column.count))] : []));
    });
    for (const el of this.columns.splice(layout.columns.length)) el.remove();

    const keep = new Set(layout.rows.map((r) => r.namespace));
    for (const [namespace, label] of this.labels) {
      if (keep.has(namespace)) continue;
      label.el.remove();
      this.labels.delete(namespace);
    }
    layout.rows.forEach((row, i) => {
      let label = this.labels.get(row.namespace);
      if (!label) this.labels.set(row.namespace, (label = { el: h('button', { 'data-do': `zoom:row:${row.namespace}` }), said: '', height: 0 }));
      const count = rowFed(layout, row, fed);
      const cls = `rlab${i === 0 ? ' first' : ''}${row.tiles.some(aimed) ? ' aim' : ''}`;
      const said = `${cls}|${count}|${row.count}`;
      const el = label.el;
      if (label.said !== said) {
        label.said = said;
        const stuck = el.classList.contains('stuck');
        const flash = el.classList.contains('flash');
        el.className = `${cls}${stuck ? ' stuck' : ''}${flash ? ' flash' : ''}`;
        el.setAttribute('aria-label', `Zoom to ${row.namespace || 'the cluster-wide objects'}${count ? `, ${plural(count, 'item')} in the Feed` : ''}`);
        el.replaceChildren(
          h('span', {}, h('b', {}, rowName(row.namespace)), count ? h('b', { class: 'fm', title: `${plural(count, 'item')} in the Feed` }, String(count)) : null),
          h('small', {}, plural(row.count, 'object')),
        );
      }
      const at = this.dom.heads.children[layout.columns.length + i];
      /* Moved only when out of place: moving a button takes its focus away. */
      if (at !== el) this.dom.heads.insertBefore(el, at ?? null);
    });
    this.order = layout.rows.map((r) => r.namespace);

    /* The bands are kept from one layout to the next: made afresh they had no place until the next frame, and
       blinked out for as long as the page was resizing. */
    const lanes = this.dom.lanes;
    while (lanes.children.length > layout.rows.length) lanes.lastChild!.remove();
    while (lanes.children.length < layout.rows.length) lanes.appendChild(h('i', { class: 'lane' }));
  }

  /** A graph has no bands. */
  clearLanes(): void {
    this.dom.lanes.replaceChildren();
    this.shown.clear();
  }

  /** The label of one namespace, for the ring the find box asks for. */
  label(namespace: string): HTMLButtonElement | null {
    return this.labels.get(namespace)?.el ?? null;
  }

  /** Where they are now. A row off the screen is switched off once and then skipped. */
  place(layout: GridLayout, viewport: Viewport, camera: Camera): void {
    const columns = columnHeads(layout, viewport, camera);
    this.notes.place(columns, viewport);
    columns.forEach((head, i) => {
      const el = this.columns[i];
      if (!el) return;
      setHidden(el, head.hidden);
      el.style.maxWidth = `${head.maxWidth}px`;
      el.classList.toggle('short', head.short);
      el.classList.toggle('cut', head.cut);
      move(el, head.x, 0);
    });

    const index = new Map(this.order.map((namespace, i) => [namespace, i]));
    const visible = rowHeads(layout, viewport, camera, (namespace, stuck) => {
      const label = this.labels.get(namespace);
      if (!label) return 40;
      label.el.classList.toggle('stuck', stuck);
      /* A hidden label measures 0, so its height comes from the last time it was seen or from the measuring pass. */
      label.height = label.el.offsetHeight || label.height || (this.measured.get(namespace) ?? 44) - 4;
      return label.height;
    });
    const seen = new Set<number>();
    for (const head of visible) {
      const i = index.get(head.row.namespace);
      const label = this.labels.get(head.row.namespace);
      const lane = i === undefined ? undefined : (this.dom.lanes.children[i] as HTMLElement | undefined);
      if (i === undefined || !label || !lane) continue;
      seen.add(i);
      setHidden(lane, false);
      move(lane, head.lane.x, head.lane.y, head.lane.w, head.lane.h);
      setHidden(label.el, head.hidden);
      move(label.el, head.x, head.y);
    }
    const first = this.shown.size === 0;
    for (let i = 0; i < this.order.length; i++) {
      if (seen.has(i) || (!first && !this.shown.has(i))) continue;
      const lane = this.dom.lanes.children[i] as HTMLElement | undefined;
      const label = this.labels.get(this.order[i]!);
      if (lane) setHidden(lane, true);
      if (label) setHidden(label.el, true);
    }
    this.shown = seen;
  }

  /** The layout changed under the labels: every one is placed or hidden again. */
  forget(): void {
    this.shown.clear();
  }
}

/* ---------- The scrollbar of a grid taller than the screen ---------- */

export class Bar {
  private drawn = '';
  /** The track's and the thumb's height, for turning a drag into a place. */
  height = 0;
  thumbHeight = 0;

  constructor(private readonly dom: Stage) {}

  paint(layout: AnyLayout, viewport: Viewport, camera: Camera, show: boolean, dragging: boolean): void {
    const at = show ? scrollbarOf(layout, viewport, camera) : null;
    const { bar, thumb, tip } = this.dom;
    setHidden(bar, !at);
    if (!at) return;
    const drawn = `${at.top}|${at.height}|${at.thumb.toFixed(1)}|${at.offset.toFixed(1)}`;
    if (drawn !== this.drawn) {
      this.drawn = drawn;
      this.height = at.height;
      this.thumbHeight = at.thumb;
      bar.style.top = `${at.top}px`;
      bar.style.height = `${at.height}px`;
      thumb.style.height = `${at.thumb.toFixed(1)}px`;
      thumb.style.transform = `translateY(${at.offset.toFixed(1)}px)`;
      bar.setAttribute('aria-valuenow', String(at.percent));
    }
    /* While the thumb is dragged, a label names the first namespace in view. */
    if (!dragging) return;
    setText(tip, rowName(at.first));
    tip.style.transform = `translateY(${(at.offset + at.thumb / 2 - 12).toFixed(1)}px)`;
  }
}

/* ---------- Lines ---------- */

export interface Wire {
  tag: 'path' | 'text';
  cls: string;
  d?: string;
  x?: string;
  y?: string;
  opacity?: number;
  text?: string;
}

export class Wires {
  private drawn = '';

  constructor(private readonly dom: Stage) {}

  paint(wires: readonly Wire[]): void {
    const drawn = JSON.stringify(wires);
    if (drawn === this.drawn) return;
    this.drawn = drawn;
    this.dom.wires.replaceChildren(
      ...wires.map((w) => {
        const el = svg(w.tag, { class: w.cls, d: w.d, x: w.x, y: w.y }, w.text);
        if (w.opacity !== undefined) el.style.opacity = String(w.opacity);
        return el;
      }),
    );
  }
}

/* ---------- The line over a graph, and the hint ---------- */

export function paintFocus(dom: Stage, layout: GraphLayout | null): void {
  const said = layout ? JSON.stringify(focusLine(layout)) : '';
  if (dom.focus.dataset.said === said) return;
  dom.focus.dataset.said = said;
  if (!layout) {
    dom.focus.replaceChildren();
    return;
  }
  const line = focusLine(layout);
  const stacked = isStack(layout.tiles.get(layout.picked)!);
  dom.focus.replaceChildren(
    h(
      'p',
      {},
      h('b', {}, line.lead),
      ...(!stacked || line.middle
        ? [line.middle ? ' ' : null, line.middle ? h('i', {}, line.middle) : null, ' ', h('code', {}, line.name)]
        : [' ', h('i', {}, line.name)]),
      ' ',
      h('i', {}, line.tail),
      ' ',
      h('span', {}, line.count),
    ),
    btn('Show every object', 'zoom:back', { small: true, icon: 'back' }),
  );
}

export interface HintState {
  graph: boolean;
  /** The grid scrolls. */
  deep: boolean;
  width: number;
  stacks: boolean;
  /** How many cards on screen the picked Feed card names. */
  aimed: number;
  /** No pointer that can rest on a card. */
  touch: boolean;
  mac: boolean;
}

export function hintText(s: HintState): string {
  if (s.aimed) {
    return `The ringed ${s.aimed > 1 ? 'objects are' : 'object is'} what the card you picked in the Feed names.${s.touch ? '' : ' Esc clears it.'}`;
  }
  const more = s.deep && !s.graph;
  const moves = `Scroll to move, pinch or ${s.mac ? '⌘' : 'Ctrl'} + scroll to zoom.`;
  const hint = s.graph
    ? 'Solid line: owns. Dashed line: uses. Dotted line: the thing it points at isn’t in the cluster.'
    : s.touch
      ? 'Drag to move, pinch to zoom. Tap an object to see only what it is tied to.'
      : more
        ? `${moves}${s.width < 900 ? '' : ' Click an object to see only what it is tied to.'}`
        : `${moves} Click an object to see only what it is tied to. A number marks an object with an item in the Feed.`;
  /* A grid that scrolls keeps its hint to one line where it can: how to move comes first there. */
  return !more && s.stacks ? `${hint} A stacked card stands for many alike.` : hint;
}
