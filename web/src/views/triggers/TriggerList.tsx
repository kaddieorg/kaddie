import { useCallback, useEffect } from 'react';

import { ApiError } from '../../api/errors';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { useSreMode } from '../../components/ModeBanner';
import { Text } from '../../components/Text';
import { formatInt, formatTime } from '../../format';
import { routes } from '../../routes';
import { useServices } from '../../services';
import { useLoad } from '../../hooks/useLoad';
import { modeOf, sourceDetail, sourceOf, suppressionText, validityLabel, validityOf } from './model';
import { TriggerEditor } from './TriggerEditor';

const count = (n: number | undefined): string => (n === undefined ? '0' : formatInt(n));

export function TriggerList() {
  const { k8s } = useServices();
  const mode = useSreMode();
  useEffect(() => {
    document.title = 'Trigger workbench · Kaddie';
  }, []);
  const triggers = useLoad(useCallback((s: AbortSignal) => k8s.listTriggers(s), [k8s]));
  const notServed = triggers.state.status === 'error' && triggers.state.error instanceof ApiError && triggers.state.error.status === 404;
  const paused = mode.state.status === 'ready' && mode.state.triggersPaused;

  return (
    <div className="view trigger-list">
      <h1>Trigger workbench</h1>
      <p className="muted">
        A trigger watches something and starts a session when it matches. In Shadow it only records what it would have done, so tune it here by
        reading its instances, then promote it.
      </p>
      {paused ? (
        <p role="note" className="notice">
          <strong>Triggers are paused.</strong> Nothing fires while they are paused, in Shadow or Active.
        </p>
      ) : null}

      {triggers.state.status === 'loading' ? <p aria-busy="true">Reading triggers…</p> : null}
      {notServed ? (
        <p role="note">The SRETrigger API is not served by this cluster, so there are no triggers to show.</p>
      ) : triggers.state.status === 'error' ? (
        <ErrorNotice error={triggers.state.error} doing="list triggers" onRetry={triggers.reload} />
      ) : null}
      {triggers.state.status === 'ready' ? (
        triggers.state.value.items.length === 0 ? (
          <p className="muted">No trigger exists. Create one below, or apply one of the examples in the documentation.</p>
        ) : (
          <table className="result-table">
            <caption className="visually-hidden">Triggers</caption>
            <thead>
              <tr>
                <th scope="col">Name</th>
                <th scope="col">Source</th>
                <th scope="col">Mode</th>
                <th scope="col">Valid</th>
                <th scope="col">Last fired</th>
                <th scope="col">Instances</th>
                <th scope="col">Firing</th>
                <th scope="col">Fired today</th>
                <th scope="col">Suppressed today</th>
              </tr>
            </thead>
            <tbody>
              {triggers.state.value.items.map((t) => {
                const st = t.status;
                return (
                  <tr key={t.metadata.name}>
                    <th scope="row">
                      <AppLink to={routes.trigger(t.metadata.name)}>
                        <Text value={t.metadata.name} />
                      </AppLink>
                    </th>
                    <td>
                      {sourceOf(t)} <Text value={sourceDetail(t)} className="muted" />
                    </td>
                    <td>{modeOf(t)}</td>
                    <td>{validityLabel(validityOf(t))}</td>
                    <td>{st?.lastFired ? formatTime(st.lastFired) : <span className="muted">never</span>}</td>
                    <td>{count(st?.instances)}</td>
                    <td>{count(st?.firingInstances)}</td>
                    <td>{count(st?.firedToday)}</td>
                    <td>
                      <Text value={suppressionText(st?.suppressedToday)} />
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )
      ) : null}

      <TriggerEditor create onSaved={triggers.reload} />
    </div>
  );
}
