/* Zoom levels: what a card draws at each size. */

/**
 * The level of detail of a card `width` pixels wide on screen. 0: a plain tile. 1: the short name of its kind.
 * 2: and its name. 3: status line, bars and the first Feed item. 4: facts, and up to 3 Feed items. 5: events
 * and the buttons.
 */
export type Level = 0 | 1 | 2 | 3 | 4 | 5;

export const levelOf = (width: number): Level => (width < 40 ? 0 : width < 88 ? 1 : width < 150 ? 2 : width < 236 ? 3 : width < 336 ? 4 : 5);

const BASE_WIDTH = [0, 40, 100, 164, 250, 350] as const;

/** The factor the type of a card grows by inside its level (the CSS variable --z). */
export const typeScale = (level: Level, width: number): number =>
  level ? Math.round(Math.min(1.3, Math.max(1, (width / BASE_WIDTH[level]) ** 0.55)) * 50) / 50 : 1;

export interface LevelInput {
  /** The card's width on screen. */
  width: number;
  /** How many tiles wide it is in the grid: a stack is 2. 1 in a graph. A level is worked out as if it were one. */
  tiles: number;
  /** Some other card is clicked. */
  otherSelected: boolean;
  stack: boolean;
}

export function cardLevel({ width, tiles, otherSelected, stack }: LevelInput): Level {
  const drawn = width / tiles;
  const level = levelOf(otherSelected ? width * 1.25 : drawn);
  /* A stack keeps its label for as long as there is room for it. */
  return stack && width >= 50 && level < 1 ? 1 : level;
}

/**
 * Whether a card is at full size, so its buttons are live: the clicked card, or one at least 236 wide per tile
 * that is not lifted by the pointer. This is when a pod is read in full (PodFacts).
 */
export const isActive = (input: { width: number; tiles: number; selected: boolean; lift: number }): boolean =>
  input.selected || (input.width / input.tiles >= 236 && input.lift < 1.05);

export interface CardState {
  level: Level;
  active: boolean;
  selected: boolean;
  /** Feed items on the card. */
  fed: number;
  /** A rollout the Feed's change is making. */
  rollingChange: boolean;
  /** The object is in the cluster (not missing, not proposed). */
  present: boolean;
  /** A Deployment, StatefulSet, DaemonSet or CronJob: its card tells its events. A Pod's does not. */
  workload: boolean;
}

export interface CardParts {
  shortName: boolean;
  name: boolean;
  /** "Kind in namespace" in the header, in place of the short name. */
  longKind: boolean;
  /** How many Feed rows to draw, and whether each has its label. */
  fedRows: number;
  fedLabels: boolean;
  status: boolean;
  rollout: boolean;
  bars: boolean;
  facts: boolean;
  /** How many of the object's events to draw. */
  events: number;
  chatButton: boolean;
  closeButton: boolean;
  footer: boolean;
}

export function cardParts(s: CardState): CardParts {
  const l = s.level;
  const room = l > 3 || !s.fed;
  return {
    shortName: l >= 1,
    name: l >= 2,
    longKind: l > 3,
    fedRows: l >= 3 ? Math.min(s.fed, l > 3 ? 3 : 1) : 0,
    fedLabels: l > 3,
    /* A small card with a Feed item shows the item: there is no room for the status line as well. */
    status: l >= 3 && room,
    rollout: l >= 3 && s.rollingChange,
    bars: l >= 3 && room && s.present,
    facts: l > 3,
    events: l > 4 && s.workload ? 3 : 0,
    chatButton: l === 4 && s.active && s.present,
    closeButton: l >= 3 && s.selected,
    footer: l > 4 && s.active,
  };
}

export interface StackParts {
  tag: boolean;
  name: boolean;
  longKind: boolean;
  fedRows: number;
  fedLabels: boolean;
  status: boolean;
  /** At level 3 a stack that is not pods says its name in the body. */
  nameLine: boolean;
  bars: boolean;
  facts: boolean;
  /** The find box and the list of its members. */
  list: boolean;
  closeButton: boolean;
  footer: boolean;
}

export function stackParts(s: { level: Level; active: boolean; selected: boolean; fed: number; pods: boolean }): StackParts {
  const l = s.level;
  const room = l > 3 || !s.fed;
  return {
    tag: l >= 1,
    name: l >= 2,
    longKind: l > 3,
    fedRows: l >= 3 ? Math.min(s.fed, l > 3 ? 3 : 1) : 0,
    fedLabels: l > 3,
    status: l >= 3 && s.pods && room,
    nameLine: l === 3 && !s.pods && !s.fed,
    bars: l >= 3 && s.pods && room,
    facts: l > 3,
    list: s.selected && l > 4,
    closeButton: l >= 3 && s.selected,
    footer: l > 4 && s.active,
  };
}
