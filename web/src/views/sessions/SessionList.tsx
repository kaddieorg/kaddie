import { useEffect, useMemo, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';

import { isApiError } from '../../api/errors';
import type { ApiError } from '../../api/errors';
import type { SessionSummary } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { CopyLink } from '../../components/CopyLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { parseFilters, routes, SESSION_FILTER_KEYS, type SessionFilters } from '../../routes';
import { useSessionsApi } from '../../services';
import { Composer } from './Composer';
import { FILTER_LABELS } from './filters';
import { FilterForm } from './FilterForm';

function runState(s: SessionSummary): string {
  if (s.currentRun) return `${s.currentRun.state}, attempt ${s.currentRun.attempt}`;
  if (s.lastRun) return `${s.lastRun.outcome} (${s.lastRun.reason})`;
  return 'No run yet';
}

interface Loaded {
  items: SessionSummary[];
  next: string | undefined;
}

function SessionFilterForm({ filters }: { filters: SessionFilters }) {
  const navigate = useNavigate();
  return (
    <FilterForm
      label="Filter sessions"
      idPrefix="f"
      filters={filters}
      keys={SESSION_FILTER_KEYS}
      to={routes.sessions}
      submitLabel="Apply filters"
      actions={
        <button type="button" onClick={() => navigate(routes.sessions())}>
          Clear filters
        </button>
      }
    >
      {({ text, time, select }) => (
        <>
          {select('source', FILTER_LABELS.source, ['Human', 'Trigger'])}
          {text('trigger', FILTER_LABELS.trigger)}
          {text('triggerInstance', FILTER_LABELS.triggerInstance)}
          {text('requestedBy', FILTER_LABELS.requestedBy)}
          {text('namespace', FILTER_LABELS.namespace)}
          {text('object', FILTER_LABELS.object, 'f-object-help')}
          {text('proposal', FILTER_LABELS.proposal)}
          {time('from', FILTER_LABELS.from)}
          {time('to', FILTER_LABELS.to)}
          <p id="f-object-help" className="muted">
            Object: apiGroup/kind/namespace/name, for example apps/Deployment/prod/web.
          </p>
        </>
      )}
    </FilterForm>
  );
}

export function SessionList() {
  const sessions = useSessionsApi();
  const [params] = useSearchParams();
  const filterKey = JSON.stringify(parseFilters(params, SESSION_FILTER_KEYS));
  const filters = useMemo(() => JSON.parse(filterKey) as SessionFilters, [filterKey]);
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  const [loading, setLoading] = useState(true);
  const [epoch, setEpoch] = useState(0);

  useEffect(() => {
    const ctl = new AbortController();
    setLoading(true);
    setError(null);
    sessions.list(filters, undefined, ctl.signal).then(
      (r) => {
        setData({ items: r.sessions, next: r.nextPageToken });
        setLoading(false);
      },
      (e: unknown) => {
        if (ctl.signal.aborted) return;
        setError(isApiError(e) ? e : null);
        setLoading(false);
      },
    );
    return () => ctl.abort();
  }, [sessions, filters, epoch]);

  const more = async () => {
    if (!data?.next) return;
    setLoading(true);
    try {
      const r = await sessions.list(filters, data.next);
      setData({ items: [...data.items, ...r.sessions], next: r.nextPageToken });
      setError(null);
    } catch (e) {
      setError(isApiError(e) ? e : null);
    }
    setLoading(false);
  };

  useEffect(() => {
    document.title = 'Sessions · Kaddie';
  }, []);

  return (
    <div className="view">
      <h1>Sessions</h1>
      <section aria-labelledby="start-h" className="start-session">
        <h2 id="start-h">Start a session</h2>
        <Composer />
      </section>
      <section aria-labelledby="list-h">
        <h2 id="list-h">All sessions you can read</h2>
        <SessionFilterForm filters={filters} />
        <p>
          <CopyLink to={routes.sessions(filters)} /> <button type="button" onClick={() => setEpoch((n) => n + 1)}>Refresh</button>
        </p>
        {error ? <ErrorNotice error={error} doing="list sessions" onRetry={() => setEpoch((n) => n + 1)} /> : null}
        {loading && !data ? <p role="status">Loading sessions…</p> : null}
        {data && data.items.length === 0 && !loading && !error ? <p>No sessions match.</p> : null}
        {data && data.items.length > 0 ? (
          <table className="sessions-table">
            <caption className="sr-only">Sessions, most recently active first</caption>
            <thead>
              <tr>
                <th scope="col">Title</th>
                <th scope="col">Source and trigger</th>
                <th scope="col">Requested by</th>
                <th scope="col">Run state</th>
                <th scope="col">Namespaces</th>
                <th scope="col">Proposals</th>
                <th scope="col">Last activity</th>
              </tr>
            </thead>
            <tbody>
              {data.items.map((s) => (
                <tr key={s.id}>
                  <th scope="row">
                    <AppLink to={routes.session(s.id)}>
                      <Text value={s.title || s.id} />
                    </AppLink>
                  </th>
                  <td>
                    <Text value={s.trigger ? `${s.source}: ${s.trigger}` : s.source} />
                  </td>
                  <td>
                    <Text value={s.requestedBy} />
                  </td>
                  <td>
                    <Text value={runState(s)} />
                  </td>
                  <td>
                    {s.namespaces.length > 0 ? <Text value={s.namespaces.join(', ')} /> : 'none'}
                    {s.clusterWide ? ', cluster-wide' : ''}
                  </td>
                  <td>{s.proposals.length}</td>
                  <td>
                    <time dateTime={s.lastActivityAt} title={s.lastActivityAt}>
                      {formatTime(s.lastActivityAt)}
                    </time>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : null}
        {data?.next ? (
          <button type="button" onClick={() => void more()} disabled={loading}>
            Load more sessions
          </button>
        ) : null}
      </section>
    </div>
  );
}
