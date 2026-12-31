/* Settings: the list of the seven pages beside the one picked. It is drawn by the page, and at once while the page's
   file is still being fetched. */
import type { ReactNode, Ref } from 'react';
import { useNavigate } from 'react-router-dom';

import { routes, SETTINGS_PAGES, type SettingsPage } from '../routes';
import { SETTINGS_TITLES } from './view';

export function SettingsFrame({ page, scroller, children }: { page: SettingsPage; scroller?: Ref<HTMLElement>; children: ReactNode }) {
  const navigate = useNavigate();
  return (
    <main id="view" ref={scroller}>
      <div className="page settings">
        <nav aria-label="Settings">
          {SETTINGS_PAGES.map((name) => (
            <button key={name} type="button" data-do={`go:${name}`} aria-current={name === page ? 'page' : undefined} onClick={() => navigate(routes.settings(name))}>
              {SETTINGS_TITLES[name]}
            </button>
          ))}
        </nav>
        {/* Keyed, so that a form or a waiting confirmation does not follow to another page. */}
        <div className="pane" key={page}>
          {children}
        </div>
      </div>
    </main>
  );
}
