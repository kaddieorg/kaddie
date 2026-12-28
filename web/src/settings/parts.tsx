/* What the Settings pages share: their header, a region that is read, a write from one control and the line
   that says why a control is off. */
import { useEffect, useRef, useState, type ReactNode } from 'react';

import type { AccessState } from '../api/access';
import type { AccessCheck } from '../api/k8s';
import { PermissionError } from '../api/errors';
import type { SettingsPage } from '../routes';
import { useData } from '../services';
import { Failure, failureText, Spin, Stale } from '../sessions/parts';
import { toApiError, useResource, type ReadView } from '../state/resource';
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

export interface Write {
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

/** An on/off switch. It says what it switches in its label, and the words beside it say what each side means. */
export function Switch({ on, act, label, disabled, busy, onClick }: { on: boolean; act: string; label: string; disabled: boolean; busy: boolean; onClick: () => void }) {
  return (
    <button type="button" className="sw" role="switch" aria-checked={on} aria-label={label} data-do={act} disabled={disabled || busy} aria-busy={busy || undefined} onClick={onClick}>
      <i>{busy ? <Spin /> : null}</i>
    </button>
  );
}
