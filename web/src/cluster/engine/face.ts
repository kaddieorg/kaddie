/* What one card or stack holds, as DOM nodes. Which parts a card of a given size draws is levels.ts, and what they
   say is cards.ts and stacks.ts: this only makes the nodes. */
import type { FeedMark } from '../../feed/cluster';
import type { ObjectKey } from '../../routes';
import { iconNode } from '../../ui/Icon';
import type { IconName } from '../../ui/icons';
import { plural } from '../../ui/words';
import { cardOf, statusOf, type Bar, type Card, type CardContext, type Fact, type Status, type Tone } from '../cards';
import { cardParts, stackParts, type Level } from '../levels';
import { metaOf, type ClusterModel } from '../model';
import type { Rollout } from '../rollouts';
import { stackCard, stackRows, type Fed, type Stack, type StackCard } from '../stacks';
import type { ObjectEvent } from '../store';
import type { ClusterObject } from '../types';
import { ago, kindsWord } from '../words';
import { btn, h, type Child } from './dom';

/** One event as its row on a card says it. */
export interface EventRow {
  tone: 'bad' | 'edit';
  text: string;
  when: string;
}

/** What a single card says beyond its status line. */
export interface OneDetail {
  card: Card;
  events: readonly EventRow[];
  rollout: Rollout | null;
}

export interface ManyDetail {
  stack: StackCard;
  /** The owner its members share. */
  owner: { kind: string; name: string } | null;
}

/** The kinds whose card tells their events and has both of the reader's buttons. */
const WORKLOADS = new Set(['Deployment', 'StatefulSet', 'DaemonSet', 'CronJob']);

export const isWorkload = (o: ClusterObject): boolean => WORKLOADS.has(o.kind) && (o.group === 'apps' || o.group === 'batch') && isPlain(o);

/** In the cluster: neither a reference to something missing nor something a change would create. */
export const isPlain = (o: ClusterObject): boolean => o.detail.level !== 'missing' && o.detail.level !== 'proposed';

const eventRow = (event: ObjectEvent, now: number): EventRow => ({
  tone: event.type === 'Warning' ? 'bad' : 'edit',
  text: event.count > 1 ? `${event.message}, ${event.count} times` : event.message,
  when: event.at === null ? '' : ago(event.at, now),
});

export interface Reads {
  model: ClusterModel;
  context: CardContext;
  events: ReadonlyMap<ObjectKey, readonly ObjectEvent[]>;
  rollouts: ReadonlyMap<ObjectKey, Rollout>;
}

export const oneStatus = (reads: Reads, o: ClusterObject): Status => statusOf(reads.model, o, reads.context);

export const oneDetail = (reads: Reads, o: ClusterObject): OneDetail => ({
  card: cardOf(reads.model, o, reads.context),
  events: (reads.events.get(o.key) ?? []).slice(0, 3).map((e) => eventRow(e, reads.context.now)),
  rollout: reads.rollouts.get(o.key) ?? null,
});

export function manyDetail(reads: Reads, t: Stack, fed: Fed<FeedMark>): ManyDetail {
  const owner = t.mixed ? null : (metaOf(t.members[0]!)?.owner ?? null);
  return { stack: stackCard(reads.model, t, reads.context, fed), owner: owner && { kind: owner.kind, name: owner.name } };
}

/** Where a card stands as it is drawn. */
export interface Look {
  level: Level;
  /** The level it had before: rows that are new fade in. */
  before: number;
  /** At full size, so its buttons are live. */
  active: boolean;
  selected: boolean;
}

const row = (look: Look, since: number, cls: string, ...children: Child[]) =>
  h('div', { class: `rw ${cls}${since > look.before && look.before > 0 ? ' in' : ''}` }, ...children);

const fedRows = (look: Look, fed: readonly FeedMark[], count: number, labels: boolean) =>
  fed.slice(0, count).map((mark) => row(look, 3, 'fd', iconNode(mark.icon), h('span', {}, ...(labels ? [h('b', {}, mark.label), ' '] : []), mark.head)));

const factRows = (look: Look, facts: readonly Fact[]) => facts.map((f) => row(look, 4, 'f', h('span', {}, f.label), h('b', {}, f.value)));

function shareBar(ready: number, total: number): HTMLElement {
  const bar = h('span', { class: 'pbar', role: 'img', 'aria-label': `${ready} of ${total} ready` });
  if (ready) bar.appendChild(h('u')).style.flexGrow = String(ready);
  if (total > ready) bar.appendChild(h('i')).style.flexGrow = String(total - ready);
  return bar;
}

function barNode(bar: Bar): HTMLElement {
  if (bar.bar === 'share') return shareBar(bar.ready, bar.total);
  if (bar.bar === 'squares') {
    const ready = bar.squares.filter((s) => s === 'ready').length;
    return h(
      'span',
      { class: 'pips', role: 'img', 'aria-label': `${ready} of ${bar.squares.length} ready` },
      ...bar.squares.map((s) => h('i', { class: s === 'ready' ? '' : s === 'changing' ? 'chg' : 'off' })),
    );
  }
  const fill = h('u');
  fill.style.width = `${Math.min(100, bar.percent)}%`;
  return h('span', { class: 'gauge' }, h('em', {}, bar.label), h('i', {}, fill), h('b', {}, bar.text));
}

const closeButton = () => {
  const button = h('button', { class: 'cbtn', 'data-do': 'zoom:back', 'aria-label': 'Show every object again', title: 'Show every object again' });
  button.appendChild(iconNode('close'));
  return button;
};

const MARKS: Partial<Record<Tone, readonly [IconName, string]>> = { chg: ['spin', 'spin'], new: ['proposed', ''] };

/** A single object. `detail` is asked for only at the sizes that draw it. */
export function cardFace(o: ClusterObject, status: Status, fed: readonly FeedMark[], detail: () => OneDetail, look: Look): Node[] {
  const workload = isWorkload(o);
  const plain = isPlain(o);
  const parts = cardParts({
    level: look.level,
    active: look.active,
    selected: look.selected,
    fed: fed.length,
    rollingChange: status.tone === 'chg',
    present: plain,
    workload,
  });
  if (!parts.shortName) return [];
  if (look.level === 1) return [h('b', { class: 'k' }, o.short)];
  const mark = MARKS[status.tone];
  const markNode = mark ? iconNode(mark[0], mark[1]) : null;
  if (look.level === 2) return [h('div', { class: 'hd' }, h('span', { class: 'k' }, o.short, markNode), h('b', { class: 'n' }, o.name))];

  const { card, events, rollout } = detail();
  const tools: Node[] = [];
  if (parts.chatButton) {
    const chat = h('button', { class: 'cbtn', 'data-do': `chat:${o.key}`, 'aria-label': `Ask Kaddie about ${o.name}`, title: 'Ask Kaddie about this' });
    chat.appendChild(iconNode('chat'));
    tools.push(chat);
  }
  if (parts.closeButton) tools.push(closeButton());
  const head = h(
    'div',
    { class: 'hd' },
    h('span', { class: 'k' }, parts.longKind ? `${o.kind}${o.namespace ? ` in ${o.namespace}` : ''}` : o.short, markNode),
    h('b', { class: 'n' }, o.name),
    tools.length ? h('span', { class: 'tools' }, ...tools) : null,
  );
  const live = parts.rollout ? rollout : null;
  const body = h(
    'div',
    { class: 'bd' },
    ...fedRows(look, fed, parts.fedRows, parts.fedLabels),
    parts.status ? row(look, 3, '', h('p', { class: 'say' }, status.text)) : null,
    live ? row(look, 3, '', h('span', { class: 'wait landing' }, `Change rolling out: ${live.title}`)) : null,
    parts.bars && card.pictured ? row(look, 3, 'viz', ...card.bars.map(barNode)) : null,
    ...(parts.facts ? factRows(look, card.facts) : []),
    ...events.slice(0, parts.events).map((e) => row(look, 5, `ev ${e.tone}`, iconNode(e.tone === 'bad' ? 'bad' : 'edit'), h('span', {}, `${e.text} `, h('small', {}, e.when)))),
  );
  if (!parts.footer) return [head, body];

  /* The button under the card: the newest Feed item's, else the change rolling out. */
  const top = fed[0];
  const main = top
    ? top.button.to === 'change'
      ? btn(top.button.words, `prop:${top.item}`, { pri: true, small: true })
      : btn(top.button.words, `feed:${top.item}`, { pri: true, small: true })
    : live
      ? btn('Open the change', `prop:${live.change}`, { pri: true, small: true })
      : null;
  const foot = h(
    'div',
    { class: 'ft' },
    main,
    plain ? btn('Ask Kaddie', `chat:${o.key}`, main ? { small: true } : { pri: true, small: true, icon: 'chat' }) : null,
    look.selected && workload ? btn('Logs', `read:logs:${o.key}`, { small: true, quiet: true }) : null,
    look.selected && workload ? btn('YAML', `read:yaml:${o.key}`, { small: true, quiet: true }) : null,
    look.selected && !workload && o.kind === 'Pod' && o.group === '' && plain ? btn('Logs', `read:logs:${o.key}`, { small: true, quiet: true }) : null,
  );
  return [head, body, foot];
}

/** The rows of a stack's list, and the line under them. */
export function memberRows(card: StackCard, query: string): Node[] {
  const { rows, note } = stackRows(card, query);
  return [
    ...rows.map((m) =>
      h(
        'button',
        { class: 'prow', 'data-do': `fly:${m.key}`, title: `Show ${m.name} on its own` },
        h('code', {}, m.name),
        h('span', {}, m.status),
        m.fed ? h('b', { class: 'fm', title: `${plural(m.fed, 'item')} in the Feed` }, String(m.fed)) : null,
      ),
    ),
    ...(note ? [h('p', { class: 'pmore' }, note)] : []),
  ];
}

export function stackFace(t: Stack, detail: ManyDetail, fed: readonly FeedMark[], look: Look, query: string): Node[] {
  const n = t.members.length;
  const pods = t.kind === 'Pod' && t.members[0]!.group === '';
  const parts = stackParts({ level: look.level, active: look.active, selected: look.selected, fed: fed.length, pods });
  if (!parts.tag) return [];
  /* The label of a stack at every size: the short name of the kind and how many. The count is never cut off. */
  const tag = () => [h('span', {}, t.short), h('i', {}, `×${n}`)];
  if (look.level === 1) return [h('b', { class: 'k kx' }, ...tag())];
  if (look.level === 2) return [h('div', { class: 'hd' }, h('span', { class: 'k kx' }, ...tag()), h('b', { class: 'n' }, t.name))];

  const { stack, owner } = detail;
  const head = h(
    'div',
    { class: 'hd' },
    parts.longKind
      ? h('span', { class: 'k' }, `${kindsWord(t.kind, n)}${owner && t.namespace ? ` in ${t.namespace}` : ''}`)
      : h('span', { class: 'k kx' }, ...tag()),
    h('b', { class: 'n' }, t.name),
    parts.closeButton ? h('span', { class: 'tools' }, closeButton()) : null,
  );
  let list: HTMLElement | null = null;
  if (parts.list) {
    const find = h('input', {
      class: 'pfind',
      type: 'search',
      'data-pile': t.key,
      value: query,
      placeholder: 'Find one by name or status',
      'aria-label': `Find one of the ${n} by name or status`,
      autocomplete: 'off',
      spellcheck: 'false',
    });
    list = row(look, 5, 'pl', find, h('div', { class: 'plist' }, ...memberRows(stack, query)));
  }
  const body = h(
    'div',
    { class: 'bd' },
    ...fedRows(look, fed, parts.fedRows, parts.fedLabels),
    /* Pods have a count worth reading: how many are ready. For any other kind the header already says how many there are. */
    parts.status ? row(look, 3, '', h('p', { class: 'say' }, stack.status.text)) : null,
    parts.nameLine ? row(look, 3, '', h('p', { class: 'say' }, t.name.charAt(0).toUpperCase() + t.name.slice(1))) : null,
    ...(parts.bars ? stack.bars.map((bar) => row(look, 3, 'viz', barNode(bar))) : []),
    ...(parts.facts ? factRows(look, stack.facts) : []),
    list,
  );
  if (!parts.footer) return [head, body];
  const buttons = [
    look.selected ? null : btn(`List all ${n}`, `fly:${t.key}`, { pri: true, small: true }),
    t.owner && owner ? btn(`Ask Kaddie about ${owner.name}`, `chat:${t.owner}`, look.selected ? { pri: true, small: true, icon: 'chat' } : { small: true }) : null,
  ].filter((b) => b !== null);
  return buttons.length ? [head, body, h('div', { class: 'ft' }, ...buttons)] : [head, body];
}
