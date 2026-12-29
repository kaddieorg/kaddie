/* What the Settings pages share: their header, a region that is read, a write from one control and the line
   that says why a control is off. */
import { useEffect, useId, useRef, useState, type ReactNode } from 'react';

import type { AccessState } from '../api/access';
import type { AccessCheck } from '../api/k8s';
import { PermissionError } from '../api/errors';
import { Text } from '../components/Text';
import type { RunState } from '../data';
import { useFeedActions } from '../feed/actions';
import type { SettingsPage } from '../routes';
import { useData, useServices } from '../services';
import { Failure, failureText, Stale } from '../sessions/parts';
import { NOT_SET_UP } from '../shell/Band';
import { toApiError, useResource, type ReadView } from '../state/resource';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { isAbout } from './waiting';

export const CAN_CONFIG: AccessCheck = { verb: 'patch', group: 'kaddie.org', resource: 'sreconfigs', name: 'default' };
export const CAN_TRIGGERS: AccessCheck = { verb: 'update', group: 'kaddie.org', resource: 'sretriggers' };
export const CAN_ROLE: AccessCheck = { verb: 'update', group: 'rbac.authorization.k8s.io', resource: 'clusterroles', name: 'kaddie-agent-read' };

export function PageHeader({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <header>
      <h1>{title}</h1>
      {children ? <p>{children}</p> : null}
    </header>
  );
}

/**
 * A region that is read from the server: still placeholders until it answers, what failed and Retry when it
 * does not, and the last value with a line under it when it can't be read again.
 */
export function Read<T>({ of, what, rows, children }: { of: ReadView<T>; what: string; rows: number; children: (value: T) => ReactNode }) {
  if (of.value === undefined) {
    if (of.error) return <Failure error={of.error} what={what} retry={() => void of.refresh()} />;
    return (
      <>
        {of.loading && (
          <div className="holds" aria-hidden="true">
            {Array.from({ length: rows }, (_, i) => (
              <div key={i} className="hold" />
            ))}
          </div>
        )}
        {of.slow && <p className="soft">Still reading {what}…</p>}
      </>
    );
  }
  return (
    <>
      {children(of.value)}
      {of.error && of.readAt !== null && <Stale readAt={of.readAt} retry={() => void of.refresh()} />}
    </>
  );
}

/**
 * Reads again once a change about this page has been applied, so the page shows what the change left behind
 * without waiting for the next poll.
 */
export function useReadAgainWhenApplied(page: SettingsPage, read: () => void) {
  const applied = useResource(useData().proposals)
    .value?.filter((v) => v.proposal.status?.execution && isAbout(v, page))
    .map((v) => `${v.proposal.metadata.name} ${v.proposal.status?.execution?.actedAt}`)
    .join();
  const before = useRef(applied);
  const again = useRef(read);
  again.current = read;
  useEffect(() => {
    if (before.current !== undefined && applied !== before.current) again.current();
    before.current = applied;
  }, [applied]);
}

/** Why a control is off. Nothing while the review is under way or could not be made: the server then decides. */
export function Gate({ access, what }: { access: AccessState; what: string }) {
  return access.status === 'denied' ? <p className="soft">You aren’t allowed to {what}.</p> : null;
}

/** Why no session starts, or '' when one can. A run state that isn't known stops nothing: the server then decides. */
export function stopOf(run: RunState | undefined): string {
  if (run?.mode !== 'Halted') return '';
  return run.missing ? NOT_SET_UP : 'Kaddie is halted';
}

/**
 * Why the buttons that ask Kaddie are off: `cant` is what it can't do, such as "change this trigger". With `paused` it
 * also says, while changes are paused, that what Kaddie drafts waits. `inline` is for a row, where a paragraph can't go.
 */
export function WhyOff({ cant, paused, inline, id }: { cant: string; paused?: boolean; inline?: boolean; id?: string }) {
  const run = useResource(useData().runState).value;
  const stop = stopOf(run);
  let text = '';
  if (stop) text = `${stop}, so it can’t ${cant}. Settings, General says how to start it${run?.missing ? '' : ' again'}.`;
  else if (paused && run?.mode === 'ExecutionPaused') text = 'Changes are paused. Kaddie can still draft a change, and it waits until changes are resumed.';
  if (!text) return null;
  return inline ? (
    <span className="meta" id={id}>
      {text}
    </span>
  ) : (
    <p className="soft" id={id}>
      {text}
    </p>
  );
}

/** Hands a request to Kaddie: the button writes `message` into a new conversation, for the person to send. */
export function AskKaddie({ act, message }: { act: string; message: string }) {
  const { compose } = useFeedActions();
  const why = useId();
  const stop = stopOf(useResource(useData().runState).value);
  return (
    <>
      <WhyOff cant="do this" id={why} />
      <div className="acts">
        <button type="button" className="btn pri" data-do={act} disabled={!!stop} aria-describedby={stop ? why : undefined} onClick={() => compose(message)}>
          <Icon name="chat" />
          Ask Kaddie
        </button>
      </div>
    </>
  );
}

/** Text to run or to commit, with a button that copies it. */
export function CopyBlock({ name, text }: { name: string; text: string }) {
  const { ui } = useServices();
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      say(ui, 'Copied.');
    } catch {
      say(ui, 'Couldn’t copy. Select the text and copy it by hand.');
    }
  };
  return (
    <div className="copy">
      <pre tabIndex={0}>
        <Text value={text} />
      </pre>
      <button type="button" className="btn small" data-do={`copy:${name}`} onClick={() => void copy()}>
        <Icon name="copy" />
        Copy
      </button>
    </div>
  );
}

interface FieldProps {
  id: string;
  label: string;
  value: string;
  placeholder: string;
  /** What is wrong with the value, drawn in place of the hint. */
  error?: string | undefined;
  hint?: string;
  onChange: (value: string) => void;
}

/** A labelled text field. */
export function Field({ id, label, value, placeholder, error, hint, onChange }: FieldProps) {
  return (
    <div className={error ? 'fld bad' : 'fld'}>
      <label htmlFor={id}>{label}</label>
      <input
        id={id}
        className="inp"
        value={value}
        placeholder={placeholder}
        autoComplete="off"
        spellCheck={false}
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? `e-${id}` : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      {error ? (
        <p className="err" id={`e-${id}`}>
          {error}
        </p>
      ) : hint ? (
        <p className="soft">{hint}</p>
      ) : null}
    </div>
  );
}

/** The server's message about a write it refused, beside the control that asked. */
export function Refused({ error }: { error: string }) {
  return error ? (
    <p className="sendfail" role="alert">
      {error}
    </p>
  ) : null;
}

function refusal(e: unknown): string {
  const error = toApiError(e);
  return `Not saved. ${error instanceof PermissionError ? failureText(error, '') : error.message}`;
}

interface Write {
  busy: boolean;
  error: string;
  /** Sends one write. True once the server has accepted it. */
  run: (send: () => Promise<void>) => Promise<boolean>;
}

/**
 * One write from one control: the control is off and spins until the server answers. Turning a focused button
 * off takes the focus from it, so it is given back once the button is on again.
 */
export function useWrite(): Write {
  const [state, setState] = useState({ busy: false, error: '' });
  const run = async (send: () => Promise<void>) => {
    const control = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    setState({ busy: true, error: '' });
    let error = '';
    try {
      await send();
    } catch (e) {
      error = refusal(e);
    }
    setState({ busy: false, error });
    requestAnimationFrame(() => {
      if (control?.isConnected && (document.activeElement === document.body || !document.activeElement)) control.focus({ preventScroll: true });
    });
    return !error;
  };
  return { ...state, run };
}
