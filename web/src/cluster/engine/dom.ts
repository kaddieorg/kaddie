/* The few DOM calls the Cluster page's engine makes. Cluster data only ever becomes text nodes or attribute
   values: nothing here parses markup. */
import { iconNode } from '../../ui/Icon';
import type { IconName } from '../../ui/icons';
import type { Rect } from '../grid';

type Attrs = Readonly<Record<string, string | number | boolean | null | undefined>>;
export type Child = Node | string | false | null | undefined;

/** An element with attributes and children. An attribute that is false, null or undefined is left out. */
export function h<K extends keyof HTMLElementTagNameMap>(tag: K, attrs: Attrs = {}, ...children: Child[]): HTMLElementTagNameMap[K] {
  const el = document.createElement(tag);
  for (const [name, value] of Object.entries(attrs)) {
    if (value === false || value === null || value === undefined) continue;
    el.setAttribute(name, value === true ? '' : String(value));
  }
  add(el, ...children);
  return el;
}

export function add(el: Node, ...children: Child[]): void {
  for (const child of children) {
    if (child === false || child === null || child === undefined || child === '') continue;
    el.appendChild(typeof child === 'string' ? document.createTextNode(child) : child);
  }
}

const SVG_NS = 'http://www.w3.org/2000/svg';

export function svg(tag: string, attrs: Attrs = {}, text?: string): SVGElement {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [name, value] of Object.entries(attrs)) if (value !== undefined && value !== null && value !== false) el.setAttribute(name, String(value));
  if (text) el.textContent = text;
  return el;
}

export interface ButtonLook {
  pri?: boolean;
  quiet?: boolean;
  small?: boolean;
  icon?: IconName;
}

/** `act` is what a press does, read back from data-do. */
export function btn(label: string, act: string, look: ButtonLook = {}): HTMLButtonElement {
  const cls = `btn${look.pri ? ' pri' : ''}${look.quiet ? ' quiet' : ''}${look.small ? ' small' : ''}`;
  return h('button', { class: cls, 'data-do': act }, look.icon ? iconNode(look.icon) : null, label);
}

/** Toggles without touching the DOM when nothing changed. */
export function setHidden(el: HTMLElement, hidden: boolean): void {
  if (el.hidden !== hidden) el.hidden = hidden;
}

export function setText(el: Element, text: string): void {
  if (el.textContent !== text) el.textContent = text;
}

/** Position and size, to a tenth of a pixel. */
export function place(el: HTMLElement, r: Rect): void {
  el.style.transform = `translate(${r.x.toFixed(1)}px,${r.y.toFixed(1)}px)`;
  el.style.width = `${r.w.toFixed(1)}px`;
  el.style.height = `${r.h.toFixed(1)}px`;
}

/** Position, and size when given, on whole pixels: for labels and bands. */
export function move(el: HTMLElement, x: number, y: number, w?: number, h?: number): void {
  el.style.transform = `translate(${Math.round(x)}px,${Math.round(y)}px)`;
  if (w === undefined || h === undefined) return;
  el.style.width = `${Math.round(w)}px`;
  el.style.height = `${Math.round(h)}px`;
}
