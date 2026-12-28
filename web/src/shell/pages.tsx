/* The pages that are not the home page, each in a file of its own. The frame stays while one is fetched, and
   both are fetched once the first page is up, so that going to them shows no wait. */
import { lazy, Suspense, type ReactNode } from 'react';

import { ErrorBoundary } from '../components/ErrorBoundary';
import { SettingsFrame } from './SettingsFrame';
import { SETTINGS_TITLES, type Place } from './view';

const sessions = () => import('../sessions/SessionsPage');
const settings = () => import('../settings/SettingsPage');

export const SessionsPage = lazy(() => sessions().then((m) => ({ default: m.SessionsPage })));
export const SettingsPage = lazy(() => settings().then((m) => ({ default: m.SettingsPage })));

export function preloadPages(): void {
  /* A fetch that fails is met again, and shown, when the page is opened. */
  for (const load of [sessions, settings]) load().catch(() => undefined);
}

/** A page with what is known before its file is in: Settings its side list and heading, Sessions its own empty
    main. The band above has the page's name either way. */
function Bare({ place, children }: { place: Place; children?: ReactNode }) {
  if (place.view !== 'settings') return <main id={place.view === 'sessions' ? 'sessview' : 'mapview'}>{children}</main>;
  const page = place.settings ?? 'general';
  return (
    <SettingsFrame page={page}>
      <header>
        <h1>{SETTINGS_TITLES[page]}</h1>
      </header>
      {children}
    </SettingsFrame>
  );
}

/* The file of a page could not be fetched, as after an upgrade or with the network gone. */
const unloaded = (
  <div className="readfail unloaded" role="alert">
    <p>This page couldn’t be loaded.</p>
    <button type="button" className="btn small" onClick={() => window.location.reload()}>
      Reload
    </button>
  </div>
);

/** Stands around the page. While its file is fetched there is the frame and what the page is called. */
export function PageLoad({ place, children }: { place: Place; children: ReactNode }) {
  return (
    <ErrorBoundary resetKey={place.view} fallback={<Bare place={place}>{unloaded}</Bare>}>
      <Suspense fallback={<Bare place={place} />}>{children}</Suspense>
    </ErrorBoundary>
  );
}
