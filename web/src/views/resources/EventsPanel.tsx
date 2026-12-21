import { useCallback } from 'react';

import type { KubeEvent, ResourceAddress } from '../../api/resources';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { useResourcesApi } from '../../services';
import { objectFilter } from '../sessions/filters';
import { usePages } from './usePages';

const when = (e: KubeEvent): string => e.lastTimestamp ?? e.eventTime ?? e.firstTimestamp ?? '';

export function EventsPanel({ target, kind }: { target: ResourceAddress; kind: string }) {
  const resources = useResourcesApi();
  const { group, version, resource, namespace, name } = target;
  const pages = usePages<KubeEvent>(
    useCallback(
      async (token, signal) => {
        const l = await resources.events({ group, version, resource, namespace, name }, kind, token ? { continueToken: token } : {}, signal);
        return { items: l.items ?? [], next: l.metadata?.continue };
      },
      [resources, group, version, resource, namespace, name, kind],
    ),
  );
  const items = [...pages.items].sort((a, b) => Date.parse(when(b)) - Date.parse(when(a)));
  return (
    <section aria-label="Events">
      <h2>Events</h2>
      <p className="muted">
        Kubernetes keeps events for about an hour. For a longer memory, see{' '}
        <AppLink to={routes.sessions({ object: objectFilter({ apiGroup: group, kind, namespace, name }) })}>sessions that touched this object</AppLink>.
      </p>
      {pages.error ? <ErrorNotice error={pages.error} doing="read events" onRetry={pages.reload} /> : null}
      {pages.loading && pages.items.length === 0 ? <p aria-busy="true">Reading events…</p> : null}
      {!pages.loading && !pages.error && items.length === 0 ? <p>No events for this object right now.</p> : null}
      {items.length > 0 ? (
        <table className="result-table">
          <caption className="visually-hidden">Events</caption>
          <thead>
            <tr>
              <th scope="col">Last seen</th>
              <th scope="col">Type</th>
              <th scope="col">Reason</th>
              <th scope="col">Count</th>
              <th scope="col">Message</th>
            </tr>
          </thead>
          <tbody>
            {items.map((e, i) => (
              <tr key={e.metadata?.uid ?? i}>
                <td>{when(e) ? formatTime(when(e)) : ''}</td>
                <td>
                  <Text value={e.type ?? ''} />
                </td>
                <td>
                  <Text value={e.reason ?? ''} />
                </td>
                <td>{e.count ?? 1}</td>
                <td>
                  <Text value={e.message ?? ''} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : null}
      {pages.hasMore ? (
        <button type="button" onClick={pages.more} disabled={pages.loading}>
          Load more events
        </button>
      ) : null}
    </section>
  );
}
