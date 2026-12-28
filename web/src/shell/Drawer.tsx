import { useEffect, useRef, type KeyboardEvent, type ReactNode } from 'react';

import { useFeedCount } from '../feed/count';
import { isNarrow, type DrawerTab } from '../state/ui';
import { Icon } from '../ui/Icon';
import { useDrawer } from './useDrawer';

/* The drawer. It runs the full height of the window, beside the page when there is room and over
   it when there is not. Only the tab in front is drawn. A closing drawer keeps the tab it had in
   front, so it slides away with its contents in it. */
export function Drawer({ shown, feed, ask }: { shown: DrawerTab | null; feed: ReactNode; ask: ReactNode }) {
  const drawer = useDrawer();
  const n = useFeedCount();
  const last = useRef<DrawerTab>(shown ?? 'feed');
  if (shown) last.current = shown;
  const front = last.current;

  // Escape closes a drawer that lies over the page.
  useEffect(() => {
    if (!shown) return;
    const esc = (e: globalThis.KeyboardEvent) => {
      const t = e.target as Element | null;
      if (e.key !== 'Escape' || !isNarrow() || e.metaKey || e.ctrlKey || e.altKey) return;
      if (t?.closest?.('input,textarea,select,dialog') && t.id !== 'msg') return;
      drawer.close();
    };
    document.addEventListener('keydown', esc);
    return () => document.removeEventListener('keydown', esc);
  }, [shown, drawer]);

  const onTabKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!/^Arrow(Left|Right)$/.test(e.key) || e.metaKey || e.ctrlKey || e.altKey) return;
    const to = shown === 'feed' ? 'ask' : 'feed';
    drawer.open(to);
    requestAnimationFrame(() => document.getElementById(`tab-${to}`)?.focus());
  };

  return (
    <aside id="drawer" aria-label="Feed and Ask Kaddie" hidden={!shown} data-tab={shown ?? ''}>
      <header className="dtop">
        <div className="dtabs" role="tablist" aria-label="What the drawer shows" onKeyDown={onTabKey}>
          <button
            id="tab-feed"
            type="button"
            role="tab"
            data-do="drawer:feed"
            aria-controls="feedpane"
            aria-selected={front === 'feed'}
            onClick={() => drawer.open('feed')}
          >
            <Icon name="feed" />
            <span>Feed</span>
            <b id="n2" aria-label="items in the Feed" hidden={!n}>
              {n}
            </b>
          </button>
          <button
            id="tab-ask"
            type="button"
            role="tab"
            data-do="drawer:ask"
            aria-controls="askpane"
            aria-selected={front === 'ask'}
            onClick={() => drawer.open('ask')}
          >
            <Icon name="chat" />
            <span>Ask Kaddie</span>
          </button>
        </div>
        <button type="button" className="ticon" data-do="drawer:" aria-label="Close the drawer" onClick={drawer.close}>
          <Icon name="close" />
        </button>
      </header>
      <section id="feedpane" role="tabpanel" aria-labelledby="tab-feed" hidden={front !== 'feed'}>
        {front === 'feed' ? feed : null}
      </section>
      <section id="askpane" role="tabpanel" aria-labelledby="tab-ask" hidden={front !== 'ask'}>
        {front === 'ask' ? ask : null}
      </section>
    </aside>
  );
}
