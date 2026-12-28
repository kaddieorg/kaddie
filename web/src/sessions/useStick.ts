import { useCallback, useEffect, useLayoutEffect, useRef, useState, type MouseEvent } from 'react';

/** Closer to the end than this counts as at the end. */
const NEAR_END_PX = 60;

const isNearEnd = (list: Element) => list.scrollHeight - list.scrollTop - list.clientHeight < NEAR_END_PX;

export interface Stick {
  ref: (el: HTMLUListElement | null) => void;
  onScroll: () => void;
  onClickCapture: (e: MouseEvent) => void;
  /** The person has scrolled up to read. */
  away: boolean;
  /** Goes to the newest, and stays there. */
  toEnd: () => void;
  /** Leaves the list where something else is scrolling it. */
  release: () => void;
}

/**
 * Keeps the newest record in view, unless the person has scrolled up to read. Content arrives in its
 * own time (records, then each change's read and preview), so it follows what the list draws, not
 * only what the records are. Opening or closing a row never moves the list.
 */
export function useStick(sessionKey: string | null): Stick {
  const [list, setList] = useState<HTMLUListElement | null>(null);
  const [away, setAway] = useState(false);
  const stuck = useRef(true);
  const held = useRef(false);

  const measure = useCallback(() => {
    if (!list) return;
    stuck.current = isNearEnd(list);
    setAway(!stuck.current);
  }, [list]);

  // The button follows the person's own scrolling: what arrives or opens never brings it up.
  const follow = useCallback(() => {
    if (!list) return;
    if (held.current) stuck.current = isNearEnd(list);
    else if (stuck.current) list.scrollTop = list.scrollHeight;
  }, [list]);

  // Arriving at a session starts at its end.
  useLayoutEffect(() => {
    stuck.current = true;
    setAway(false);
  }, [sessionKey]);
  useLayoutEffect(() => {
    if (list) follow();
  }, [sessionKey, list, follow]);

  useEffect(() => {
    if (!list) return;
    const changes = new MutationObserver(follow);
    changes.observe(list, { childList: true, subtree: true, characterData: true });
    // A new height (the list is shown, the window is shorter) keeps the end in view. A new width does not move the
    // list: opening Details leaves it where it is.
    let height = list.clientHeight;
    const resized = () => {
      if (list.clientHeight === height) return;
      height = list.clientHeight;
      follow();
    };
    const sizes = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(resized);
    sizes?.observe(list);
    return () => {
      changes.disconnect();
      sizes?.disconnect();
    };
  }, [list, follow]);

  return {
    ref: setList,
    onScroll: measure,
    onClickCapture: (e) => {
      if (!(e.target as Element).closest('[aria-expanded]')) return;
      held.current = true;
      setTimeout(() => (held.current = false), 0);
    },
    away,
    toEnd: useCallback(() => {
      stuck.current = true;
      setAway(false);
      follow();
    }, [follow]),
    release: useCallback(() => {
      stuck.current = false;
    }, []),
  };
}
