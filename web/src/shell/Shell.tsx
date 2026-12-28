import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Outlet, useLocation } from 'react-router-dom';

import { FeedPane } from '../feed/FeedPane';
import { useServices } from '../services';
import { AskPane } from '../sessions/AskPane';
import { useUi } from '../state/ui';
import { Band } from './Band';
import { useBodyClass } from './bodyClass';
import { Drawer } from './Drawer';
import { PageLoad, preloadPages } from './pages';
import { Toast } from './Toast';
import { TopBar } from './TopBar';
import { placeOf, SETTINGS_TITLES } from './view';

/** Two frames from now: once the browser has painted what was just set. */
const afterPaint = (run: () => void): (() => void) => {
  let b = 0;
  const a = requestAnimationFrame(() => {
    b = requestAnimationFrame(run);
  });
  return () => {
    cancelAnimationFrame(a);
    cancelAnimationFrame(b);
  };
};

/* The frame of every page: top bar, band, the page, the drawer. It paints from fixed text before
   any read returns. Each page draws its own <main>. */
export function Shell() {
  const place = placeOf(useLocation().pathname);
  const { ui, feed } = useServices();
  const drawer = useUi(ui, (s) => s.drawer);
  // The Sessions page has no drawer: the page is the conversation, and a change is reviewed inside it.
  // What was open is kept, so the Cluster page and Settings get it back as it was left.
  const onSessions = place.view === 'sessions';
  const shown = onSessions ? null : drawer;

  useBodyClass('with-drawer', shown !== null);
  useBodyClass('plain', onSessions);

  // The drawer slides open and shut only once the page is up, so a page that loads with it open does
  // not start with it moving. Arriving at Sessions or leaving it with the drawer open, the drawer is
  // there or not at once, without sliding, because the whole page changes in the same moment.
  const [ready, setReady] = useState(false);
  const wasOnSessions = useRef(onSessions);
  useLayoutEffect(() => {
    if (wasOnSessions.current === onSessions) return;
    wasOnSessions.current = onSessions;
    if (ui.get().drawer) setReady(false);
  }, [onSessions, ui]);
  useEffect(() => (ready ? undefined : afterPaint(() => setReady(true))), [ready]);
  useBodyClass('ready', ready);
  useEffect(() => {
    if (ready) preloadPages();
  }, [ready]);

  // The top bar gives up its extras by its own width, not the window's: the drawer takes room from it.
  const bar = useRef<HTMLElement>(null);
  const [barWidth, setBarWidth] = useState(Infinity);
  useLayoutEffect(() => {
    const el = bar.current;
    if (!el) return;
    const fit = () => setBarWidth(el.clientWidth);
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  useBodyClass('snug', barWidth < 960);
  useBodyClass('tight', barWidth < 760);

  // The gear and the Sessions button come back to where the person was.
  useEffect(() => {
    if (place.settings && ui.get().settingsPage !== place.settings) ui.set((s) => ({ ...s, settingsPage: place.settings! }));
    if (onSessions && ui.get().lastSession !== place.session) ui.set((s) => ({ ...s, lastSession: place.session }));
    // A visit to Sessions lets go of the Feed card pinned above the drawer's conversation.
    if (onSessions && feed.ui.get().pin) feed.ui.set((s) => ({ ...s, pin: null }));
  }, [place.settings, place.session, onSessions, ui, feed]);

  useEffect(() => {
    // The Sessions page names itself, with the open conversation's title.
    if (place.view === 'sessions') return;
    const title = place.view === 'cluster' ? 'Cluster' : SETTINGS_TITLES[place.settings ?? 'general'];
    document.title = `${title} · Kaddie`;
  }, [place.view, place.settings]);

  return (
    <>
      <TopBar place={place} barRef={bar} />
      <Band place={place} shown={shown} />
      <PageLoad place={place}>
        <Outlet />
      </PageLoad>
      {/* On Sessions the page is the conversation, so the drawer draws none of its own. */}
      <Drawer shown={shown} feed={onSessions ? null : <FeedPane />} ask={onSessions ? null : <AskPane />} />
      <Toast />
    </>
  );
}
