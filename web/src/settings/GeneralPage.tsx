/* Settings, General: the run state, the theme, what the signed-in person may change, and sign out. */
import { useRef, useState, type FormEvent } from 'react';

import { useAccess, type AccessState } from '../api/access';
import type { AccessCheck } from '../api/k8s';
import { useAuth } from '../auth/AuthProvider';
import { DocsLink } from '../components/AppLink';
import { Text } from '../components/Text';
import { runStateOf, type RunMode, type RunState } from '../data';
import { markWords } from '../data/ownership';
import { useFeedActions } from '../feed/actions';
import { readTheme, saveTheme, type ThemeChoice } from '../prefs/theme';
import { useData, useServices } from '../services';
import { Failure, Spin } from '../sessions/parts';
import { useMe } from '../sessions/useChange';
import { MODE } from '../shell/Band';
import { useResource } from '../state/resource';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { Halted } from './Halted';
import { CAN_CONFIG, CAN_ROLE, CAN_TRIGGERS, CopyBlock, Gate, PageHeader, Read, Refused, useWrite } from './parts';
import { modeMessage, modeYaml, wayOf } from './runState';

/** What sending a Git change to a pull request writes. */
const CAN_SEND: AccessCheck = { verb: 'update', group: 'kaddie.org', resource: 'sreproposals', subresource: 'status', namespace: 'kaddie-system' };

export function GeneralPage() {
  return (
    <>
      <PageHeader title="General" />
      <RunStateSection />
      <Appearance />
      <YourAccess />
    </>
  );
}

const MODES = Object.keys(MODE) as RunMode[];

function RunStateSection() {
  const run = useResource(useData().runState);
  return (
    <section aria-labelledby="h-run">
      <h2 id="h-run">Run state</h2>
      <Read of={run} what="the run state" rows={3}>
        {(state) => <RunStates state={state} />}
      </Read>
    </section>
  );
}

function RunStates({ state }: { state: RunState }) {
  const data = useData();
  const { k8s, ui } = useServices();
  const { compose } = useFeedActions();
  const me = useMe();
  const config = useAccess(CAN_CONFIG);
  const send = useAccess(CAN_SEND);
  const write = useWrite();
  const [picked, setPicked] = useState<RunMode | null>(null);
  const [reason, setReason] = useState('');
  const why = useRef<HTMLTextAreaElement>(null);
  const rows = useRef<HTMLDivElement>(null);
  const { mode: now, mark } = state;
  const way = wayOf(state);
  const off = way === 'outside' || (!mark && config.status === 'denied');
  const pick = !off && picked !== now ? picked : null;

  const choose = (mode: RunMode | null) => {
    setPicked(mode === now ? null : mode);
    setReason('');
    if (mode && mode !== now) requestAnimationFrame(() => why.current?.focus());
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const text = reason.trim();
    if (!pick || !text) return why.current?.focus();
    if (way === 'kaddie') {
      choose(null);
      return compose(modeMessage(pick, text, !!mark));
    }
    const ok = await write.run(async () => {
      try {
        // The version makes the server refuse this once someone has halted Kaddie or put the object under git since it was read.
        const written = await k8s.patchSreConfig({ metadata: { resourceVersion: state.resourceVersion }, spec: { mode: pick, reason: text, changedBy: me } });
        data.runState.set(runStateOf(written));
      } finally {
        void data.runState.refresh();
      }
    });
    if (!ok) return;
    choose(null);
    say(ui, MODE[pick].done);
    rows.current?.querySelector<HTMLElement>(`[data-do="modepick:${pick}"]`)?.focus({ preventScroll: true });
  };

  return (
    <>
      {mark && (
        <p className="lead">
          Kaddie’s settings are deployed from git by <Text value={markWords(mark)} />. The run state is changed in the manifest that declares them.
        </p>
      )}
      <div className={way === 'outside' ? 'opts fixed' : 'opts'} role="radiogroup" aria-labelledby="h-run" ref={rows}>
        {MODES.map((mode) => (
          <button key={mode} type="button" role="radio" aria-checked={mode === (pick ?? now)} data-do={`modepick:${mode}`} disabled={off || write.busy} onClick={() => choose(mode)}>
            <span className={`st ${MODE[mode].tone}`}>
              <Icon name={MODE[mode].ic} />
            </span>
            <span className="it">
              <b>
                {MODE[mode].name}
                {mode === now && (
                  <>
                    {' '}
                    <small>Now</small>
                  </>
                )}
              </b>
              <span className="meta">{MODE[mode].effect}</span>
              {mode === now && state.changedBy && (
                <span className="meta">
                  <Text value={`Set by ${state.changedBy}${state.reason ? `: ${state.reason}` : ''}`} />
                </span>
              )}
            </span>
          </button>
        ))}
      </div>
      {way === 'outside' ? (
        <Halted state={state} />
      ) : mark ? (
        <Gate access={send} what="send a change to a pull request (update sreproposals/status)" />
      ) : (
        <Gate access={config} what="change Kaddie’s settings (patch sreconfigs)" />
      )}
      {pick && way === 'manifest' && (
        <div className="confirm">
          <p>Kaddie can’t make this change: no pull request is opened while changes are paused. Set it in the manifest of SREConfig default, with a reason. It takes effect when that is merged and synced.</p>
          <CopyBlock name="mode.yaml" text={modeYaml(pick, '', me || '<username>')} />
          <div className="acts">
            <button type="button" className="btn" data-do="modepick:" onClick={() => choose(null)}>
              Close
            </button>
          </div>
        </div>
      )}
      {pick && way !== 'manifest' && (
        <form className="confirm" data-form="mode" onSubmit={submit}>
          {way === 'page' && <p>Kaddie can’t make this change: no change can be applied while changes are paused. This page sets it instead.</p>}
          <label htmlFor="modereason">Why? Everyone sees this while it lasts.</label>
          <textarea id="modereason" ref={why} rows={2} maxLength={1024} required value={reason} onChange={(e) => setReason(e.target.value)} />
          {way === 'kaddie' && (
            <p>
              {mark
                ? 'Kaddie drafts the change to the manifest and you send it to a pull request. It takes effect when that is merged and synced, not at once.'
                : 'Kaddie drafts the change and you apply it in the session. It takes effect when you apply it, not before.'}
              {pick === 'Halted' && (
                <>
                  {' '}
                  To stop Kaddie sooner,{' '}
                  <DocsLink onClick={() => say(ui, 'The steps are in docs/runbook.md, under “L1: Halt Kaddie”.')}>see the docs</DocsLink>.
                </>
              )}
            </p>
          )}
          {pick === 'Halted' && <ClosesPullRequests />}
          {way === 'page' && (
            <p className="soft">
              Recorded as set by <Text value={me} />.
            </p>
          )}
          <div className="acts">
            <button className="btn pri" disabled={write.busy || (way === 'page' && !me)} aria-busy={write.busy || undefined}>
              {write.busy && <Spin />}
              {MODE[pick].act}
            </button>
            <button type="button" className="btn" data-do="modepick:" disabled={write.busy} onClick={() => choose(null)}>
              Cancel
            </button>
          </div>
          {way === 'page' && <Refused error={write.error} />}
        </form>
      )}
    </>
  );
}

/** What a halt does to the pull requests that are open now. */
function ClosesPullRequests() {
  const open = useResource(useData().proposals).value?.filter((v) => v.proposal.status?.pr?.state === 'Open').length;
  if (!open) return null;
  return (
    <p>
      This closes {plural(open, 'open pull request')}. Kaddie doesn’t reopen {open === 1 ? 'it' : 'them'}.
    </p>
  );
}

const THEMES: readonly [ThemeChoice, string][] = [
  ['system', 'Match system'],
  ['light', 'Light'],
  ['dark', 'Dark'],
];

function Appearance() {
  const [theme, setTheme] = useState(readTheme);
  return (
    <section aria-labelledby="h-look">
      <h2 id="h-look">Appearance</h2>
      <div className="seg" role="group" aria-labelledby="h-look">
        {THEMES.map(([choice, label]) => (
          <button
            key={choice}
            type="button"
            data-do={`theme:${choice}`}
            aria-pressed={theme === choice}
            onClick={() => {
              saveTheme(choice);
              setTheme(choice);
            }}
          >
            {label}
          </button>
        ))}
      </div>
    </section>
  );
}

const MINE: readonly [AccessCheck, string][] = [
  [CAN_CONFIG, 'Change the run state and settings'],
  [CAN_TRIGGERS, 'Add, change and delete triggers'],
  [CAN_ROLE, 'Change what Kaddie can read'],
  [CAN_SEND, 'Send changes to a pull request'],
];

function YourAccess() {
  const { signOut, whoami } = useAuth();
  const [leaving, setLeaving] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const config = useAccess(MINE[0]![0], attempt);
  const triggers = useAccess(MINE[1]![0], attempt);
  const role = useAccess(MINE[2]![0], attempt);
  const send = useAccess(MINE[3]![0], attempt);
  const answers: AccessState[] = [config, triggers, role, send];
  const failed = answers.map((a) => (a.status === 'unknown' ? a.failed : undefined)).find((e) => e !== undefined);
  return (
    <section aria-labelledby="h-me">
      <h2 id="h-me">Your access</h2>
      <p className="lead">These permissions define what you can change about Kaddie.</p>
      <ul className="rows">
        <li>
          <span className="it">
            {whoami ? (
              <>
                <b>
                  <Text value={whoami.username} />
                </b>
                {whoami.groups?.length ? (
                  <span className="meta">
                    <Text value={`In ${whoami.groups.join(', ')}`} />
                  </span>
                ) : null}
              </>
            ) : (
              <span className="holdval" aria-hidden="true" />
            )}
          </span>
          <button
            type="button"
            className="btn small"
            data-do="signout"
            disabled={leaving}
            aria-busy={leaving || undefined}
            onClick={() => {
              setLeaving(true);
              void signOut().finally(() => setLeaving(false));
            }}
          >
            {leaving && <Spin />}
            Sign out
          </button>
        </li>
        {MINE.map(([check, label], i) => {
          const status = answers[i]!.status;
          const allowed = status === 'allowed';
          return (
            <li key={check.resource}>
              <span className={`st ${allowed ? 'ok' : ''}`}>{status === 'checking' ? null : <Icon name={allowed ? 'check' : status === 'denied' ? 'minus' : 'question'} />}</span>
              <span className="it">
                <b>{label}</b>
              </span>
              {status === 'checking' ? (
                <span className="holdval" aria-hidden="true" />
              ) : (
                <span className="val">{allowed ? 'Allowed' : status === 'denied' ? 'Not allowed' : 'Not checked'}</span>
              )}
            </li>
          );
        })}
      </ul>
      {failed && <Failure error={failed} what="your access" retry={() => setAttempt((n) => n + 1)} />}
    </section>
  );
}
