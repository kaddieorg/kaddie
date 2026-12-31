import { useNavigate } from 'react-router-dom';

import type { RunMode } from '../data';
import { useFeedCount } from '../feed/count';
import { routes } from '../routes';
import { useData } from '../services';
import { useResource } from '../state/resource';
import type { DrawerTab } from '../state/ui';
import { Icon } from '../ui/Icon';
import type { IconName } from '../ui/icons';
import { NamespacePicker } from './NamespacePicker';
import { useDrawer } from './useDrawer';
import type { Place } from './view';

/* The page-level band, under the top bar on every page. Left: what this page is (its title, and on
   the Cluster page and Sessions the namespace picker). Right: the buttons that open the drawer. */
export function Band({ place, shown }: { place: Place; shown: DrawerTab | null }) {
  const drawer = useDrawer();
  const n = useFeedCount();
  const onSessions = place.view === 'sessions';
  return (
    /* A region and not a second <header>: the top bar is the page's one banner. */
    <div id="band" role="region" aria-labelledby="bandtitle">
      <div className="otop" id="otop">
        {place.view === 'settings' ? (
          <p className="ptitle" id="bandtitle">
            Settings
          </p>
        ) : (
          <h1 id="bandtitle">{onSessions ? 'Sessions' : 'Cluster'}</h1>
        )}
        {place.view === 'settings' ? null : <NamespacePicker />}
        <ModePill />
      </div>
      {/* These two buttons open the drawer on the right, each on its own tab. While the drawer is open its tabs stand in for them.
          On Sessions the page is the conversation, so the band has neither button. */}
      <div className="side" role="group" aria-label="Open the drawer">
        <button
          id="feedbtn"
          type="button"
          title="Feed"
          data-do="drawer:feed"
          aria-controls="drawer"
          aria-expanded={shown === 'feed'}
          hidden={onSessions}
          onClick={() => drawer.open('feed')}
        >
          <Icon name="feed" />
          <span>Feed</span>
          <b id="n" aria-label="items in the Feed" hidden={!n}>
            {n}
          </b>
        </button>
        <button
          id="askbtn"
          type="button"
          title="Ask Kaddie"
          data-do="drawer:ask"
          aria-controls="drawer"
          aria-expanded={shown === 'ask'}
          hidden={onSessions}
          onClick={() => drawer.open('ask')}
        >
          <Icon name="chat" />
          <span data-short="Ask">Ask Kaddie</span>
        </button>
      </div>
    </div>
  );
}

interface Mode {
  name: string;
  ic: IconName;
  tone: 'ok' | 'warn' | 'bad';
  /** What the state does, the button that sets it, and what is said once it is set. */
  effect: string;
  act: string;
  done: string;
}

/** How each run state reads: SREConfig spec.mode. The same table drives Settings, General. */
export const MODE: Record<RunMode, Mode> = {
  Enabled: {
    name: 'Running',
    ic: 'check',
    tone: 'ok',
    effect: 'Sessions run, triggers fire and changes can be applied.',
    act: 'Resume',
    done: 'Kaddie is running again. Nothing restarts by itself: stopped runs stay stopped, and triggers fire the next time they match.',
  },
  ExecutionPaused: {
    name: 'Changes paused',
    ic: 'clock',
    tone: 'warn',
    effect: 'No change can be applied and no pull request is opened. Kaddie still investigates and drafts, and sessions continue.',
    act: 'Pause changes',
    done: 'Changes are paused. Nothing can be applied until someone resumes.',
  },
  Halted: {
    name: 'Halted',
    ic: 'bad',
    tone: 'bad',
    effect: 'Everything stops except reading what already happened. Runs in progress are stopped, no session starts, no trigger fires and no change can be applied. Every pull request Kaddie has open is closed for good.',
    act: 'Halt Kaddie',
    done: 'Kaddie is halted.',
  },
};

/** What is said of a halt that is there because SREConfig/default does not exist. */
export const NOT_SET_UP = 'Kaddie isn’t set up yet';

/** Shown in the band of every page while Kaddie is not running, so nobody wonders why nothing happens. It leads to the switch. */
function ModePill() {
  const navigate = useNavigate();
  const run = useResource(useData().runState).value;
  if (!run || run.mode === 'Enabled') return null;
  const m = MODE[run.mode];
  return (
    <button type="button" className={`pill ${m.tone}`} title={run.missing ? NOT_SET_UP : undefined} data-do="go:general" onClick={() => navigate(routes.settings('general'))}>
      <Icon name={m.ic} />
      {m.name}
    </button>
  );
}
