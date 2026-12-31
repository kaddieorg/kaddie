/* What the Cluster page takes from the Feed: which objects to ring, and for each object the Feed items that name
   it, so it can number cards without reading how the Feed is made. The page presses the Feed's buttons through
   useFeedActions: `follow` for an item's button, `clearPick` for Escape. */
import { useCallback } from 'react';

import { objectKey, type ObjectKey } from '../routes';
import { useServices } from '../services';
import { useUi } from '../state/ui';
import { useStore } from '../state/store';
import type { ObjectRefData } from '../api/types';
import { useFeedActions } from './actions';
import { faceOf, inNamespaces, type Face, type FeedItem, type FeedKind } from './feed';
import { useFeed } from './useFeed';

/** One Feed item as an object's card says it. */
export interface FeedMark extends Face {
  /** The key of the Feed item. */
  item: string;
  head: string;
  /** The button under it: what it says and where it leads. */
  button:
    | { words: 'Review request' | 'Open change' | 'Review the change'; to: 'change' }
    | { words: 'Open in Feed'; to: 'card' };
}

export interface FeedMarks {
  /** The objects the card picked in the Feed names. Empty when none is picked. */
  picked: ReadonlySet<ObjectKey>;
  /** Per object, the items that name it, newest first: the number on the card is how many. */
  byObject: ReadonlyMap<ObjectKey, readonly FeedMark[]>;
}

const keyOf = (o: ObjectRefData): ObjectKey => objectKey({ group: o.apiGroup, kind: o.kind, namespace: o.namespace, name: o.name });

const BUTTONS: Record<FeedKind, FeedMark['button']> = {
  review: { words: 'Review the change', to: 'change' },
  access: { words: 'Review request', to: 'change' },
  repo: { words: 'Review request', to: 'change' },
  pr: { words: 'Open change', to: 'change' },
  failed: { words: 'Open change', to: 'change' },
  warning: { words: 'Open in Feed', to: 'card' },
  broken: { words: 'Open in Feed', to: 'card' },
};

function markOf(item: FeedItem): FeedMark {
  return { item: item.key, head: item.head, ...faceOf(item), button: BUTTONS[item.kind] };
}

/** Pure: the marks of the items listed under the namespace choice. */
export function feedMarks(items: readonly FeedItem[], namespaces: readonly string[], pick: string | null): FeedMarks {
  const byObject = new Map<ObjectKey, FeedMark[]>();
  const picked = new Set<ObjectKey>();
  for (const item of items.filter((i) => inNamespaces(i, namespaces))) {
    for (const key of new Set([...item.marks, ...(item.creates ?? [])].map(keyOf))) {
      let marks = byObject.get(key);
      if (!marks) byObject.set(key, (marks = []));
      marks.push(markOf(item));
      if (item.key === pick) picked.add(key);
    }
  }
  return { picked, byObject };
}

export function useFeedMarks(): FeedMarks & { follow: (mark: FeedMark) => void; clearPick: () => void } {
  const { feed, ui } = useServices();
  const { items } = useFeed();
  const namespaces = useUi(ui, (s) => s.ns);
  const pick = useStore(feed.ui, (s) => s.pick);
  const actions = useFeedActions();
  const follow = useCallback(
    (mark: FeedMark) => {
      const item = items.find((i) => i.key === mark.item);
      if (mark.button.to === 'change' && item && 'name' in item) actions.review(item);
      else actions.showCard(item, mark.item);
    },
    [items, actions],
  );
  return { ...feedMarks(items, namespaces, pick), follow, clearPick: actions.clearPick };
}
