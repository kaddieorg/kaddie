/* What the person has done in the Feed, kept in the browser for as long as the page is open. Nothing is stored
   or sent. Only the drawer's front tab is drawn, so what has to outlive a visit to Ask Kaddie is here. */
import { createStore, type Store } from '../state/store';
import type { Face, FeedFilter } from './feed';

/** The Feed card a question was asked from, kept above the conversation. It is a copy made when you asked, so it stays after the card has left the Feed. */
export interface Pin extends Face {
  key: string;
  head: string;
}

export interface FeedUi {
  filter: FeedFilter;
  /** The key of the card picked: what it names is ringed on the Cluster page. */
  pick: string | null;
  pin: Pin | null;
  /** Rows, tables and lists of the cards' changes that have been opened or closed. Absent means as they start. */
  folds: ReadonlyMap<string, boolean>;
  /** A change the Ask Kaddie tab is to bring into view. Taken once. */
  show: { session: string; change: string; key: string } | null;
  /** A message the Ask Kaddie tab is to send at once, to a new session when `session` is null. Taken once. */
  send: { session: string | null; text: string } | null;
  /** A card the Feed is to scroll to and light. Taken once. */
  land: string | null;
}

export interface FeedMemory {
  ui: Store<FeedUi>;
  /** Where the Feed was scrolled to, and under which namespace choice. Not part of `ui`: nothing redraws when it moves. */
  place: { top: number; namespaces: string | null };
  /** Every source has answered once, so a later new one does not take the Feed back to loading. */
  readOnce: boolean;
  forget: () => void;
}

const fresh = (): FeedUi => ({ filter: 'all', pick: null, pin: null, folds: new Map(), show: null, send: null, land: null });

export function createFeedMemory(): FeedMemory {
  const memory: FeedMemory = {
    ui: createStore<FeedUi>(fresh()),
    place: { top: 0, namespaces: null },
    readOnce: false,
    forget: () => {
      memory.ui.set(fresh());
      memory.place = { top: 0, namespaces: null };
      memory.readOnce = false;
    },
  };
  return memory;
}
