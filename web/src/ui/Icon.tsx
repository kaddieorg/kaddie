import { createElement } from 'react';

import { ICONS, type IconName } from './icons';

const SVG_NS = 'http://www.w3.org/2000/svg';

/** One icon from the set. `className` adds to the base class `i`, as in `<Icon name="spin" className="spin" />`. */
export function Icon({ name, className }: { name: IconName; className?: string }) {
  return (
    <svg className={className ? `i ${className}` : 'i'} viewBox="0 0 24 24" aria-hidden="true">
      {ICONS[name].map(([tag, attrs], n) => createElement(tag, { key: n, ...reactAttrs(attrs) }))}
    </svg>
  );
}

const reactAttrs = (attrs: Readonly<Record<string, string>>): Record<string, string> =>
  Object.fromEntries(Object.entries(attrs).map(([k, v]) => [k.replace(/-([a-z])/g, (_, c: string) => c.toUpperCase()), v]));

/** The same icon as a DOM node, for the Cluster page's engine, which draws without React. */
export function iconNode(name: IconName, className = ''): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('class', className ? `i ${className}` : 'i');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  for (const [tag, attrs] of ICONS[name]) {
    const shape = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) shape.setAttribute(k, v);
    svg.append(shape);
  }
  return svg;
}
