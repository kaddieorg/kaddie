import { isSettingsPage, type SettingsPage } from '../routes';

/** The three pages. Anything that is not Sessions or Settings is the Cluster page, so an unknown address opens it. */
export type View = 'cluster' | 'sessions' | 'settings';

export interface Place {
  view: View;
  /** On Sessions: the session in the address, if any. */
  session: string | null;
  /** On Settings: which of the seven pages. */
  settings: SettingsPage | null;
}

export function placeOf(pathname: string): Place {
  const [, first = '', second = ''] = pathname.split('/');
  if (first === 'sessions') return { view: 'sessions', session: second ? decodeURIComponent(second) : null, settings: null };
  if (first === 'settings') return { view: 'settings', session: null, settings: isSettingsPage(second) ? second : 'general' };
  return { view: 'cluster', session: null, settings: null };
}

/** The label of each Settings page, in the order of its side list. */
export const SETTINGS_TITLES: Record<SettingsPage, string> = {
  general: 'General',
  triggers: 'Triggers',
  scope: 'Read access',
  repos: 'Repositories',
  tools: 'Tools',
  limits: 'Limits',
  system: 'System',
};
