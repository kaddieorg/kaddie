/* Settings, Triggers: the switch for automatic sessions, the box that drafts a trigger, the waiting changes and the
   triggers. */
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';

import { useAccess } from '../api/access';
import type { TriggerItem } from '../api/k8s';
import { runStateOf, type RunState } from '../data';
import { useFeedActions } from '../feed/actions';
import { routes, TRIGGER_PARAM } from '../routes';
import { useData, useServices } from '../services';
import { useResource } from '../state/resource';
import { say } from '../state/ui';
import { ChangeDeck } from './ChangeDeck';
import { CAN_CONFIG, CAN_TRIGGERS, Gate, PageHeader, Read, Refused, Switch, useWrite } from './parts';
import { inOrder } from './trigger';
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
  const data = useData();
  const { k8s, ui } = useServices();
  const access = useAccess(CAN_CONFIG);
  const write = useWrite();
  const paused = state.triggersPaused;

  const toggle = () =>
    void write
      .run(async () => {
        const written = await k8s.patchSreConfig({ spec: { triggersPaused: !paused } });
        data.runState.set(runStateOf(written));
        void data.runState.refresh();
      })
      .then((ok) => ok && say(ui, paused ? 'Automatic sessions are on again.' : 'Automatic sessions are paused.'));

  return (
    <>
      <div className="setrow">
        <span className="it">
          <b>Automatic sessions</b>
          <span className="meta">{paused ? 'Paused. No trigger starts or resumes a session. People still can.' : 'On. Active triggers start sessions when they fire.'}</span>
        </span>
        <Switch on={!paused} act="pause" label="Automatic sessions" disabled={access.status === 'denied'} busy={write.busy} onClick={toggle} />
      </div>
      <Refused error={write.error} />
      <Gate access={access} what="change Kaddie’s settings (patch sreconfigs)" />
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
    if (run.value?.mode === 'Halted') {
      return say(ui, 'Kaddie is halted, so it can’t take a message. Resume it in Settings.', { label: 'Open', run: () => navigate(routes.settings('general')) });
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
                <Row key={item.metadata.name} item={item} open={open === item.metadata.name} denied={access.status === 'denied'} onOpen={onOpen} />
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

/** One row with its writes: the mode and the delete of one trigger. */
function Row({ item, open, denied, onOpen }: { item: TriggerItem; open: boolean; denied: boolean; onOpen: (name: string) => void }) {
  const data = useData();
  const { k8s, ui } = useServices();
  const { compose } = useFeedActions();
  const write = useWrite();
  const [writing, setWriting] = useState<'Shadow' | 'Active' | null>(null);
  const [confirming, setConfirming] = useState(false);
  const { name } = item.metadata;
  const resumes = item.spec?.session?.resume === 'ProposalSession';

  /* The list as the write leaves it, then as the server has it. */
  const put = (change: (items: TriggerItem[]) => TriggerItem[]) => {
    data.triggers.set(change(data.triggers.get().value ?? []));
    void data.triggers.refresh();
  };

  const setMode = async (mode: 'Shadow' | 'Active') => {
    setWriting(mode);
    const ok = await write.run(async () => {
      const written = await k8s.patchTriggerMode(name, mode);
      put((items) => items.map((t) => (t.metadata.name === name ? written : t)));
    });
    setWriting(null);
    if (!ok) return;
    say(ui, mode === 'Active' ? `${name} is active. It ${resumes ? 'resumes' : 'starts'} a session the next time it fires.` : `${name} is in shadow mode. It records and starts nothing.`);
  };

  const remove = async () => {
    const ok = await write.run(async () => {
      await k8s.deleteTrigger(name);
      put((items) => items.filter((t) => t.metadata.name !== name));
    });
    if (!ok) return;
    onOpen('');
    say(ui, `Deleted the trigger ${name}.`);
  };

  return (
    <TriggerRow
      item={item}
      open={open}
      confirming={confirming}
      denied={denied}
      write={write}
      writing={writing}
      onToggle={() => {
        setConfirming(false);
        onOpen(open ? '' : name);
      }}
      onMode={(mode) => void setMode(mode)}
      onAsk={compose}
      onConfirm={setConfirming}
      onDelete={() => void remove()}
    />
  );
}
