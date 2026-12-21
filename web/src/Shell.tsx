import { Outlet, useLocation } from 'react-router-dom';
import { useEffect, useState } from 'react';

import { AppLink } from './components/AppLink';
import { ErrorBoundary } from './components/ErrorBoundary';
import { ModeBanner, ModeProvider } from './components/ModeBanner';
import { Text } from './components/Text';
import { useAuth } from './auth/AuthProvider';
import { routes } from './routes';
import { useServices } from './services';

function reportClientError(error: Error, route: string, enabled: boolean) {
  if (!enabled) return;
  void fetch('/api/client-errors', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ message: error.message, stack: error.stack ?? '', route }),
    credentials: 'omit',
  }).catch(() => undefined);
}

export function Shell() {
  const { whoami, signOut } = useAuth();
  const { auth } = useServices();
  const loc = useLocation();
  const [reporting, setReporting] = useState(false);
  useEffect(() => {
    void auth.loadConfig().then(
      (c) => setReporting(c.clientErrorReporting),
      () => undefined,
    );
  }, [auth]);

  return (
    <ModeProvider>
      <button
        type="button"
        className="skip-link"
        onClick={() => {
          const main = document.getElementById('main');
          main?.focus();
          main?.scrollIntoView?.();
        }}
      >
        Skip to content
      </button>
      <header className="app-header">
        <span className="brand">Kaddie</span>
        <nav aria-label="Main">
          <ul>
            <li>
              <AppLink nav to={routes.home()} className="nav-link" end>
                Inbox
              </AppLink>
            </li>
            <li>
              <AppLink nav to={routes.sessions()} className="nav-link">
                Sessions
              </AppLink>
            </li>
            <li>
              <AppLink nav to={routes.proposals()} className="nav-link">
                Proposals
              </AppLink>
            </li>
            <li>
              <AppLink nav to={routes.timeline()} className="nav-link">
                Timeline
              </AppLink>
            </li>
            <li>
              <AppLink nav to={routes.recurrence()} className="nav-link">
                Recurrence
              </AppLink>
            </li>
            <li>
              <AppLink nav to={routes.policy()} className="nav-link">
                Policy
              </AppLink>
            </li>
            <li>
              <AppLink nav to={routes.system()} className="nav-link">
                System
              </AppLink>
            </li>
          </ul>
        </nav>
        <div className="who">
          {whoami ? (
            <span>
              Signed in as <Text value={whoami.username} />
            </span>
          ) : null}
          <button type="button" onClick={() => void signOut()}>
            Sign out
          </button>
        </div>
      </header>
      <ModeBanner />
      <main id="main" tabIndex={-1}>
        <ErrorBoundary
          key={loc.pathname}
          onError={(e) => reportClientError(e, loc.pathname, reporting)}
          fallback={
            <div className="view">
              <h1>Something went wrong</h1>
              <p role="alert">This page failed to display. Reload it, or go to Sessions.</p>
            </div>
          }
        >
          <Outlet />
        </ErrorBoundary>
      </main>
    </ModeProvider>
  );
}
