import { useEffect, useState, type ReactNode } from 'react';

import { PermissionError, type ApiError } from '../api/errors';
import { ObjectRef } from '../components/ObjectRef';
import { Text } from '../components/Text/Text';
import type { ObjectRefData } from '../api/types';
import { LOADING_DELAY_MS, SLOW_AFTER_MS } from '../state/resource';
import { Icon } from '../ui/Icon';
import type { IconName } from '../ui/icons';
import type { Moment } from './time';

/** A workload's name is a button to its card on the Cluster page; any other object's name is plain code. The object
    itself must be the workload: matching on namespace/name alone would also link a Service named like its
    Deployment. */
const ON_CLUSTER: Record<string, readonly string[]> = { apps: ['Deployment', 'StatefulSet', 'DaemonSet'], batch: ['CronJob', 'Job'] };
export const isWorkload = (o: ObjectRefData): boolean => !!o.namespace && (ON_CLUSTER[o.apiGroup]?.includes(o.kind) ?? false);

export function ObjectName({ object, exists = true }: { object: ObjectRefData; exists?: boolean }) {
  return <ObjectRef {...object} onCluster={exists} />;
}

export function When({ at }: { at: Moment }) {
  return (
    <time dateTime={at.iso} title={at.title}>
      {at.text}
    </time>
  );
}

export function Code({ value }: { value: string }) {
  return (
    <code>
      <Text value={value} />
    </code>
  );
}

export type Row = [string, ReactNode];

/** Facts by name, and what is said under them. */
export function Rows({ rows, children }: { rows: Row[]; children?: ReactNode }) {
  return (
    <div className="req">
      <table>
        <tbody>
          {rows.map(([name, value]) => (
            <tr key={name}>
              <th scope="row">{name}</th>
              <td>{value}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {children}
    </div>
  );
}

export const Spin = () => <Icon name="spin" className="spin" />;

export interface BtnProps {
  act: string;
  onClick: () => void;
  pri?: boolean;
  quiet?: boolean;
  disabled?: boolean;
  /** A write is under way: the button is off and shows the spinner in place of its own icon. */
  busy?: boolean;
  icon?: IconName;
  /** The id of the line that says why the button is off. */
  why?: string | undefined;
  children: ReactNode;
}

export function Btn({ act, onClick, pri, quiet, disabled, busy, icon, why, children }: BtnProps) {
  return (
    <button
      type="button"
      className={`btn${pri ? ' pri' : ''}${quiet ? ' quiet' : ''}`}
      data-do={act}
      disabled={disabled || busy}
      aria-busy={busy || undefined}
      aria-describedby={why}
      onClick={onClick}
    >
      {busy ? <Spin /> : icon ? <Icon name={icon} /> : null}
      {children}
    </button>
  );
}

/** True from 200 ms into a wait, and `slow` from 10 s, so nothing flashes for a fast read. */
export function useWaiting(waiting: boolean): { loading: boolean; slow: boolean } {
  const [age, setAge] = useState<'new' | 'loading' | 'slow'>('new');
  useEffect(() => {
    setAge('new');
    if (!waiting) return;
    const timers = [setTimeout(() => setAge('loading'), LOADING_DELAY_MS), setTimeout(() => setAge('slow'), SLOW_AFTER_MS)];
    return () => timers.forEach(clearTimeout);
  }, [waiting]);
  return { loading: waiting && age !== 'new', slow: waiting && age === 'slow' };
}

/** What a failed read says: who lacks what for a 403, else what failed and the server's message. */
export function failureText(error: ApiError, what: string): string {
  if (error instanceof PermissionError) {
    return `You don’t have permission to ${error.verb} ${error.resource} ${error.namespace ? `in the namespace ${error.namespace}` : 'across the cluster'}.`;
  }
  return `Couldn’t read ${what}. ${error.message}`;
}

export function Failure({ error, what, retry }: { error: ApiError; what: string; retry: () => void }) {
  return (
    <div className="readfail" role="alert">
      <p>{failureText(error, what)}</p>
      <Btn act="retry" onClick={retry}>
        Retry
      </Btn>
    </div>
  );
}

const clock = (at: number): string => new Date(at).toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit' });

/** Under a value that could not be read again: the value stays on screen. */
export function Stale({ readAt, retry }: { readAt: number; retry: () => void }) {
  return (
    <p className="stale" role="status">
      Couldn’t refresh. Showing what was read at {clock(readAt)}.{' '}
      <button type="button" data-do="retry" onClick={retry}>
        Retry
      </button>
    </p>
  );
}
