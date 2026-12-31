/* Settings: the one of the seven pages that is picked, inside its frame (shell/SettingsFrame.tsx). It is reached
   through the gear, and by the links that lead to one of its pages. */
import { useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { useLocation } from 'react-router-dom';

import type { SettingsPage as PageName } from '../routes';
import { SettingsFrame } from '../shell/SettingsFrame';
import { placeOf } from '../shell/view';
import { GeneralPage } from './GeneralPage';
import { LimitsPage } from './LimitsPage';
import { RepositoriesPage, type RepositoriesView } from './RepositoriesPage';
import { BLANK_REPOSITORY } from './repositories';
import { SCOPE_VIEW, ScopePage } from './ScopePage';
import { BLANK_SOURCE } from './source';
import { SystemPage } from './SystemPage';
import { ToolsPage, type ToolsView } from './ToolsPage';
import { TriggersPage } from './TriggersPage';

export function SettingsPage() {
  const page = placeOf(useLocation().pathname).settings ?? 'general';
  const view = useRef<HTMLElement>(null);
  const [trigger, setTrigger] = useState('');
  const [scope, setScope] = useState(SCOPE_VIEW);
  const [repos, setRepos] = useState<RepositoriesView>({ adding: false, form: BLANK_REPOSITORY, open: '' });
  const [tools, setTools] = useState<ToolsView>({ adding: false, form: BLANK_SOURCE, open: '' });

  // Another page starts at its top.
  useLayoutEffect(() => {
    if (view.current) view.current.scrollTop = 0;
  }, [page]);

  const pages: Record<PageName, ReactNode> = {
    general: <GeneralPage />,
    triggers: <TriggersPage open={trigger} onOpen={setTrigger} />,
    scope: <ScopePage view={scope} onView={setScope} />,
    repos: <RepositoriesPage view={repos} onView={setRepos} scroller={view} />,
    tools: <ToolsPage view={tools} onView={setTools} scroller={view} />,
    limits: <LimitsPage />,
    system: <SystemPage />,
  };

  return (
    <SettingsFrame page={page} scroller={view}>
      {pages[page]}
    </SettingsFrame>
  );
}
