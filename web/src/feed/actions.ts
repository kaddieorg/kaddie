/* What a press in the Feed does. The Cluster page uses the same ones, through cluster.ts. Nothing here writes to
   the cluster: Dismiss is in sessions/dismiss.ts. */
import { useCallback, useMemo } from 'react';
import { useNavigate } from 'react-router-dom';

import { routes } from '../routes';
import { useServices } from '../services';
import { isNarrow } from '../state/ui';
import { REDO_MESSAGE } from '../sessions/change';
import { REDO_PULL_REQUEST } from '../sessions/changeWords';
import { useFill } from '../sessions/Composer';
import { useNamespaces } from '../shell/useNamespaces';
import { say } from '../state/ui';
import { faceOf, inNamespaces, type ChangeItem, type FeedItem } from './feed';
import { askText } from './words';

export interface FeedActions {
  /** Picks a card: what it names is ringed on the Cluster page. Picking it again clears it. */
  pick: (key: string) => void;
  clearPick: () => void;
  /** A press on a card's own controls. While another card is picked, the pick moves to this one, or clears when this one names no object. */
  movePick: (item: FeedItem) => void;
  /** Clears the pick if it is on this card, as when the card is dismissed. */
  dropPick: (key: string) => void;
  /** Opens the session that drafted a change, at the change. Nothing is pinned above it: the change itself is there, in full. */
  review: (change: ChangeItem) => void;
  /** The same for a change the Feed no longer lists, as one that is rolling out. */
  showChange: (session: string, change: string) => void;
  /** Starts a conversation about one object: nothing is sent until the person sends it. */
  investigate: (about: string) => void;
  /** Starts a conversation with `text` in the message box, for the person to finish and send. */
  compose: (text: string) => void;
  /** Starts a conversation with `message` and sends it at once, as the Logs reader's "Ask about this line". */
  explain: (message: string) => void;
  /** A change that failed: asks for a new one, in the session that drafted the first. This one is sent straight away. */
  redo: (change: ChangeItem) => void;
  /** Pins a warning or a broken trigger above a conversation and fills the message box. Nothing is sent until the person sends it. */
  ask: (item: Extract<FeedItem, { kind: 'warning' | 'broken' }>) => void;
  openTrigger: (name: string) => void;
  /** Opens one card in the drawer, from the card pinned above a conversation or from the Cluster page. */
  showCard: (item: FeedItem | undefined, key: string) => void;
}

export function useFeedActions(): FeedActions {
  const { feed, ui } = useServices();
  const navigate = useNavigate();
  const fill = useFill('ask');
  // Through the hook, so that the address of the page forgets the choice with the browser.
  const { setNs } = useNamespaces();

  const openChat = useCallback((session: string | null) => ui.set((s) => ({ ...s, drawer: 'ask', askSession: session })), [ui]);

  const showChange = useCallback(
    (session: string, change: string): boolean => {
      if (!session) {
        say(ui, 'The session that drafted this change can’t be opened.');
        return false;
      }
      openChat(session);
      feed.ui.set((s) => ({ ...s, pin: null, show: { session, change, key: `${change}:${Date.now()}` } }));
      return true;
    },
    [feed, ui, openChat],
  );

  /** Opens a change's session with the change in view. False when that session can't be opened. */
  const openAt = useCallback(
    (change: ChangeItem): boolean => showChange(change.origin.from === 'unknown' ? '' : change.session, change.name),
    [showChange],
  );

  const compose = useCallback(
    (text: string) => {
      openChat(null);
      feed.ui.set((s) => ({ ...s, pin: null }));
      fill(text);
    },
    [feed, openChat, fill],
  );

  return useMemo(
    () => ({
      compose,
      pick: (key) => feed.ui.set((s) => ({ ...s, pick: s.pick === key ? null : key })),
      clearPick: () => feed.ui.set((s) => (s.pick ? { ...s, pick: null } : s)),
      movePick: ({ key, marks }) => feed.ui.set((s) => (s.pick && s.pick !== key ? { ...s, pick: marks.length ? key : null } : s)),
      dropPick: (key) => feed.ui.set((s) => (s.pick === key ? { ...s, pick: null } : s)),
      review: (change) => void openAt(change),
      showChange: (session, change) => void showChange(session, change),
      investigate: (about) => compose(`Investigate ${about}: `),
      explain: (text) => {
        openChat(null);
        feed.ui.set((s) => ({ ...s, pin: null, send: { session: null, text } }));
      },
      redo: (change) => {
        if (openAt(change)) feed.ui.set((s) => ({ ...s, send: { session: change.session, text: change.stage === null ? REDO_MESSAGE : REDO_PULL_REQUEST } }));
      },
      ask: (item) => {
        openChat(item.kind === 'warning' ? (item.looked?.session ?? null) : null);
        feed.ui.set((s) => ({ ...s, pin: { key: item.key, head: item.head, ...faceOf(item) } }));
        fill(askText(item));
      },
      openTrigger: (name) => {
        // On a narrow screen the drawer lies over the page it is leading to.
        if (isNarrow()) ui.set((s) => ({ ...s, drawer: null }));
        navigate(routes.settings('triggers', { trigger: name }));
      },
      showCard: (item, key) => {
        if (item && !inNamespaces(item, ui.get().ns)) setNs([]);
        ui.set((s) => ({ ...s, drawer: 'feed' }));
        feed.ui.set((s) => ({ ...s, filter: 'all', land: key, pick: item?.marks.length ? key : s.pick }));
      },
    }),
    [feed, ui, navigate, fill, compose, openAt, showChange, openChat, setNs],
  );
}
