/* Settings, Triggers: automatic sessions, the box that drafts a trigger, the waiting changes and the triggers. The page
   writes nothing itself: each button hands a request to Kaddie. */
import { useEffect, useId, useRef, useState, type FormEvent } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';

import { useAccess } from '../api/access';
import { Text } from '../components/Text';
import type { RunState } from '../data';
import { markWords } from '../data/ownership';
import { useFeedActions } from '../feed/actions';
import { routes, TRIGGER_PARAM } from '../routes';
import { useData, useServices } from '../services';
import { useResource } from '../state/resource';
import { say } from '../state/ui';
import { ChangeDeck } from './ChangeDeck';
import { CAN_CONFIG, CAN_TRIGGERS, Gate, PageHeader, Read, stopOf, WhyOff } from './parts';
import { automaticAsk, inOrder } from './trigger';
import { TriggerRow } from './TriggerRow';

export interface TriggersPageProps {
  /** The one trigger that is open. It is kept while the person looks at another Settings page. */
  open: string;
  onOpen: (name: string) => void;
}

export function TriggersPage({ open, onOpen }: TriggersPageProps) {
  const data = useData();
  const run = useResource(data.runState);
  return (
    <>
      <PageHeader title="Triggers">Start sessions automatically: either on a schedule with a cron definition, or in response to cluster state changes.</PageHeader>
      <div>
        <Read of={run} what="the settings" rows={1}>
          {(state) => <Automatic state={state} />}
        </Read>
      </div>
      <Asker />
      <ChangeDeck page="triggers" />
      <Triggers open={open} onOpen={onOpen} />
    </>
  );
}

function Automatic({ state }: { state: RunState }) {
  const { compose } = useFeedActions();
  const access = useAccess(CAN_CONFIG);
  const why = useId();
  const { triggersPaused: paused, mark } = state;
  const stop = stopOf(state);

  if (state.missing) {
    return (
      <div className="setrow">
        <span className="it">
          <b>Automatic sessions</b>
          <span className="meta">Kaddie isn’t set up yet, so no trigger starts a session. Settings, General says how to start it.</span>
        </span>
      </div>
    );
  }
  return (
    <>
      <div className="setrow">
        <span className="it">
          <b>Automatic sessions</b>
          <span className="meta">{paused ? 'Paused. No trigger starts or resumes a session. People still can.' : 'On. Active triggers start sessions when they fire.'}</span>
          {mark && (
            <span className="meta">
              <Text value={`Deployed from git by ${markWords(mark)}.`} />
            </span>
          )}
          <WhyOff cant="change this" paused inline id={why} />
        </span>
        <button
          type="button"
          className="btn small"
          data-do="pauseask"
          aria-label={paused ? 'Turn on automatic sessions' : 'Pause automatic sessions'}
          aria-describedby={stop ? why : undefined}
          disabled={!!stop || (!mark && access.status === 'denied')}
          onClick={() => compose(automaticAsk(state))}
        >
          {paused ? 'Turn on' : 'Pause'}
        </button>
      </div>
      {!mark && <Gate access={access} what="change Kaddie’s settings (patch sreconfigs)" />}
    </>
  );
}

function Asker() {
  const data = useData();
  const { ui } = useServices();
  const navigate = useNavigate();
  const { explain } = useFeedActions();
  const run = useResource(data.runState);
  const [text, setText] = useState('');
  const box = useRef<HTMLInputElement>(null);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const typed = text.trim();
    if (!typed) return box.current?.focus();
    const stop = stopOf(run.value);
    if (stop) {
      return say(ui, `${stop}, so it can’t take a message. Settings says how to start it${run.value?.missing ? '' : ' again'}.`, { label: 'Open', run: () => navigate(routes.settings('general')) });
    }
    setText('');
    explain(`Add a trigger: ${typed}`);
  };

  return (
    <form className="asker" data-form="newtrig" onSubmit={submit}>
      <label htmlFor="newtrig">What should Kaddie watch for?</label>
      <div>
        <input id="newtrig" ref={box} placeholder="A Job fails twice in a row" autoComplete="off" value={text} onChange={(e) => setText(e.target.value)} />
        <button className="btn pri">Draft a trigger</button>
      </div>
    </form>
  );
}

/** Brings the trigger the address names into view and opens it, as a Feed card's trigger link does. */
function useArrival(onOpen: (name: string) => void, list: React.RefObject<HTMLUListElement | null>): void {
  const location = useLocation();
  const asked = new URLSearchParams(location.search).get(TRIGGER_PARAM) ?? '';
  const taken = useRef('');
  const wanted = useRef('');
  useEffect(() => {
    if (!asked || taken.current === location.key) return;
    taken.current = location.key;
    wanted.current = asked;
    onOpen(asked);
  }, [asked, location.key, onOpen]);
  // The row may be read later than the address, so this looks again after each render until it finds it. It waits
  // for the row to be open: a closed list is too short to bring a low row to the middle.
  useEffect(() => {
    if (!wanted.current) return;
    // One trigger is open at a time.
    const row = list.current?.querySelector('button[aria-expanded="true"]');
    if (row?.getAttribute('data-do') !== `trig:${wanted.current}`) return;
    wanted.current = '';
    if (typeof row.scrollIntoView === 'function') row.scrollIntoView({ block: 'center' });
  });
}

function Triggers({ open, onOpen }: TriggersPageProps) {
  const data = useData();
  const triggers = useResource(data.triggers);
  const access = useAccess(CAN_TRIGGERS);
  const list = useRef<HTMLUListElement>(null);
  useArrival(onOpen, list);

  return (
    <div>
      <Read of={triggers} what="the triggers" rows={3}>
        {(items) =>
          items.length ? (
            <ul className="trigs" ref={list}>
              {inOrder(items).map((item) => (
                <TriggerRow key={item.metadata.name} item={item} open={open === item.metadata.name} onOpen={onOpen} />
              ))}
            </ul>
          ) : (
            <p className="soft">No triggers yet. Say above what Kaddie should watch for, and it drafts one.</p>
          )
        }
      </Read>
      <Gate access={access} what="change triggers (update sretriggers)" />
    </div>
  );
}
