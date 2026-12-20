import { useCallback, useEffect, useRef, useState } from 'react';

import { ApiError } from '../../api/errors';
import type { TriggerInstance } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { ObjectRef } from '../../components/ObjectRef';
import { Text } from '../../components/Text';
import { formatInt, formatTime } from '../../format';
import { routes } from '../../routes';
import { useSessionsApi } from '../../services';
import { signalText, subjectView, type TriggerMode } from './model';

export type InstancesState = { status: 'loading' } | { status: 'error'; error: ApiError } | { status: 'ready'; items: TriggerInstance[]; next: string | undefined };

export function useInstances(trigger: string, mode: TriggerMode) {
  const sessions = useSessionsApi();
  const [state, setState] = useState<InstancesState>({ status: 'loading' });
  const [more, setMore] = useState(false);
  const page = useRef<AbortController | null>(null);

  useEffect(() => {
    const ctl = new AbortController();
    setState({ status: 'loading' });
    setMore(false);
    sessions.triggerInstances(trigger, { mode }, ctl.signal).then(
      (r) => !ctl.signal.aborted && setState({ status: 'ready', items: r.instances ?? [], next: r.nextPageToken }),
      (e: unknown) => !ctl.signal.aborted && setState({ status: 'error', error: e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed') }),
    );
    return () => {
      ctl.abort();
      page.current?.abort();
    };
  }, [sessions, trigger, mode]);

  const loadMore = useCallback(async () => {
    if (state.status !== 'ready' || !state.next) return;
    page.current?.abort();
    const ctl = new AbortController();
    page.current = ctl;
    setMore(true);
    try {
      const r = await sessions.triggerInstances(trigger, { mode, pageToken: state.next }, ctl.signal);
      if (!ctl.signal.aborted) setState({ status: 'ready', items: [...state.items, ...(r.instances ?? [])], next: r.nextPageToken });
    } catch (e) {
      if (!ctl.signal.aborted) setState({ status: 'error', error: e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed') });
    } finally {
      if (!ctl.signal.aborted) setMore(false);
    }
  }, [sessions, trigger, mode, state]);

  return { state, loadMore, loadingMore: more };
}

function Subject({ instance }: { instance: TriggerInstance }) {
  const s = subjectView(instance.subject);
  if (s.kind === 'schedule') return <span className="muted">the schedule</span>;
  if (s.kind === 'name') {
    return (
      <>
        <Text value={s.name} /> <span className="muted">(webhook)</span>
      </>
    );
  }
  return <ObjectRef apiGroup={s.apiGroup} version={s.version} resource={s.resource} namespace={s.namespace} name={s.name} />;
}

export function InstancesTable({ instances, mode }: { instances: TriggerInstance[]; mode: TriggerMode }) {
  if (instances.length === 0) {
    return <p className="muted">This trigger has no instance in {mode} yet. An instance appears the first time something matches.</p>;
  }
  return (
    <table className="result-table">
      <caption className="visually-hidden">Instances of the trigger in {mode}</caption>
      <thead>
        <tr>
          <th scope="col">Subject</th>
          <th scope="col">Currently firing</th>
          <th scope="col">Times fired</th>
          <th scope="col">Last fired</th>
          <th scope="col">Sessions</th>
          <th scope="col">Last signal</th>
        </tr>
      </thead>
      <tbody>
        {instances.map((i) => (
          <tr key={i.id}>
            <th scope="row">
              <Subject instance={i} />
            </th>
            <td>{i.currentlyFiring ? 'Yes' : 'No'}</td>
            <td>{formatInt(i.countFired)}</td>
            <td>{i.lastFired ? formatTime(i.lastFired) : <span className="muted">never</span>}</td>
            <td>
              {i.mode === 'Active' ? (
                <AppLink to={routes.sessions({ triggerInstance: i.id })}>Sessions this instance started</AppLink>
              ) : (
                <span className="muted">Shadow: none started</span>
              )}
            </td>
            <td>{i.signal === undefined ? <span className="muted">none</span> : <Text value={signalText(i.signal)} />}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export function InstancesSection({ trigger, mode }: { trigger: string; mode: TriggerMode }) {
  const { state, loadMore, loadingMore } = useInstances(trigger, mode);
  return (
    <section aria-label="Instances">
      <h2>Instances</h2>
      <p className="muted">
        One row per instance in {mode}, firing ones first, then the most recently fired. {mode === 'Shadow' ? 'A Shadow instance shows how many times it would have fired; nothing was started.' : null}
      </p>
      {state.status === 'loading' ? <p aria-busy="true">Reading instances…</p> : null}
      {state.status === 'error' ? (
        <>
          {state.error.status === 403 ? (
            <p role="note">
              Instances need <code>get</code> on <code>sresessions</code> and on this <code>sretrigger</code>, plus read access to each instance’s
              namespace.
            </p>
          ) : null}
          <ErrorNotice error={state.error} doing="read this trigger’s instances" />
        </>
      ) : null}
      {state.status === 'ready' ? (
        <>
          <InstancesTable instances={state.items} mode={mode} />
          {state.next ? (
            <button type="button" disabled={loadingMore} onClick={() => void loadMore()}>
              Load more
            </button>
          ) : null}
        </>
      ) : null}
    </section>
  );
}
