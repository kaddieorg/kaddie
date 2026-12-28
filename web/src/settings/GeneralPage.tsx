/* Settings, General: the run state, the theme, what the signed-in person may change, and sign out. */
import { useRef, useState, type FormEvent } from 'react';

import { useAccess, type AccessState } from '../api/access';
import type { AccessCheck } from '../api/k8s';
import { useAuth } from '../auth/AuthProvider';
import { Text } from '../components/Text';
import { runStateOf, type RunMode, type RunState } from '../data';
import { readTheme, saveTheme, type ThemeChoice } from '../prefs/theme';
import { useData, useServices } from '../services';
import { Failure, Spin } from '../sessions/parts';
import { useMe } from '../sessions/useChange';
import { MODE } from '../shell/Band';
import { useResource } from '../state/resource';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { CAN_CONFIG, CAN_ROLE, CAN_TRIGGERS, Gate, PageHeader, Read, Refused, useWrite } from './parts';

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
  const me = useMe();
  const access = useAccess(CAN_CONFIG);
  const write = useWrite();
  const [picked, setPicked] = useState<RunMode | null>(null);
  const [reason, setReason] = useState('');
  const why = useRef<HTMLTextAreaElement>(null);
  const rows = useRef<HTMLDivElement>(null);
  const now = state.mode;
  const pick = picked !== now ? picked : null;
  const to = pick && MODE[pick];
  const denied = access.status === 'denied';

  const choose = (mode: RunMode | null) => {
    setPicked(mode === now ? null : mode);
    setReason('');
    if (mode && mode !== now) requestAnimationFrame(() => why.current?.focus());
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const text = reason.trim();
    if (!pick || !text) return why.current?.focus();
    const ok = await write.run(async () => {
      const written = await k8s.patchSreConfig({ spec: { mode: pick, reason: text, changedBy: me } });
      data.runState.set(runStateOf(written));
      void data.runState.refresh();
    });
    if (!ok) return;
    setPicked(null);
    setReason('');
    say(ui, MODE[pick].done);
    rows.current?.querySelector<HTMLElement>(`[data-do="modepick:${pick}"]`)?.focus({ preventScroll: true });
  };

  return (
    <>
      <div className="opts" role="radiogroup" aria-labelledby="h-run" ref={rows}>
        {MODES.map((mode) => (
          <button key={mode} type="button" role="radio" aria-checked={mode === (pick ?? now)} data-do={`modepick:${mode}`} disabled={denied || write.busy} onClick={() => choose(mode)}>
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
      <Gate access={access} what="change Kaddie’s settings (patch sreconfigs)" />
      {to && (
        <form className="confirm" data-form="mode" onSubmit={submit}>
          <label htmlFor="modereason">Why? Everyone sees this while it lasts.</label>
          <textarea id="modereason" ref={why} rows={2} maxLength={1024} required value={reason} onChange={(e) => setReason(e.target.value)} />
          <p className="soft">
            Recorded as set by <Text value={me} />.
          </p>
          <div className="acts">
            <button className="btn pri" disabled={write.busy || !me} aria-busy={write.busy || undefined}>
              {write.busy && <Spin />}
              {to.act}
            </button>
            <button type="button" className="btn" data-do="modepick:" disabled={write.busy} onClick={() => choose(null)}>
              Cancel
            </button>
          </div>
          <Refused error={write.error} />
        </form>
      )}
    </>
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
];

function YourAccess() {
  const { signOut, whoami } = useAuth();
  const [leaving, setLeaving] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const config = useAccess(MINE[0]![0], attempt);
  const triggers = useAccess(MINE[1]![0], attempt);
  const role = useAccess(MINE[2]![0], attempt);
  const answers: AccessState[] = [config, triggers, role];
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
