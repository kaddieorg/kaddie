import { useCallback } from 'react';

import type { LiveProposal } from '../../api/k8s';
import type { ResourceAddress } from '../../api/resources';
import type { SessionSummary } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { ModelText } from '../../components/ModelBadge';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { useExecApi, useSessionsApi } from '../../services';
import { objectFilter } from '../sessions/filters';
import { targetsObject } from './model';
import { usePages } from './usePages';

const byActivity = (a: SessionSummary, b: SessionSummary) => Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt);

function OpenProposals({ target }: { target: ResourceAddress }) {
  const exec = useExecApi();
  const { group, version, resource, namespace, name } = target;
  const pages = usePages<LiveProposal>(
    useCallback(
      async (token, signal) => {
        const p = await exec.listProposals({ limit: 100, ...(token ? { continueToken: token } : {}), signal });
        return { items: p.items.map((v) => v.proposal), next: p.continue };
      },
      [exec],
    ),
  );
  const mine = pages.items.filter((p) => targetsObject(p, { group, version, resource, namespace, name }));
  return (
    <div aria-label="Open proposals targeting this object" role="group">
      <h3>Open proposals targeting this object</h3>
      {pages.error ? <ErrorNotice error={pages.error} doing="list proposals" onRetry={pages.reload} /> : null}
      {pages.loading && pages.items.length === 0 ? <p aria-busy="true">Reading proposals…</p> : null}
      {!pages.error && !pages.loading && mine.length === 0 ? <p className="muted">No open proposal targets it{pages.hasMore ? ' on the pages read so far' : ''}.</p> : null}
      {mine.length > 0 ? (
        <ul>
          {mine.map((p) => (
            <li key={p.metadata.name}>
              <AppLink to={routes.proposal(p.metadata.name)}>
                <Text value={p.metadata.name} />
              </AppLink>
            </li>
          ))}
        </ul>
      ) : null}
      {pages.hasMore ? (
        <button type="button" onClick={pages.more} disabled={pages.loading}>
          Look at more proposals
        </button>
      ) : null}
    </div>
  );
}

/** Sessions that touched the object, most recently active first, and the open proposals that target it. */
export function ActivityPanel({ target, kind }: { target: ResourceAddress; kind: string }) {
  const sessions = useSessionsApi();
  const { group, namespace, name } = target;
  const object = objectFilter({ apiGroup: group, kind, namespace, name });
  const pages = usePages<SessionSummary>(
    useCallback(
      async (token, signal) => {
        const r = await sessions.list({ object }, token, signal);
        return { items: r.sessions, next: r.nextPageToken };
      },
      [sessions, object],
    ),
  );
  const items = [...pages.items].sort(byActivity);
  return (
    <section aria-label="Agent activity">
      <h2>Agent activity</h2>
      {pages.error ? <ErrorNotice error={pages.error} doing="list sessions" onRetry={pages.reload} /> : null}
      {pages.loading && pages.items.length === 0 ? <p aria-busy="true">Reading sessions…</p> : null}
      {!pages.error && !pages.loading && items.length === 0 ? <p>No session has touched this object.</p> : null}
      {items.length > 0 ? (
        <ul className="activity">
          {items.map((s) => (
            <li key={s.id}>
              <AppLink to={routes.session(s.id)}>
                <Text value={s.title || s.id} />
              </AppLink>{' '}
              <span className="muted">last active {formatTime(s.lastActivityAt)}</span>
              {s.lastRun?.summary ? <ModelText value={s.lastRun.summary} note="latest run summary" /> : null}
            </li>
          ))}
        </ul>
      ) : null}
      {pages.hasMore ? (
        <button type="button" onClick={pages.more} disabled={pages.loading}>
          Load more sessions
        </button>
      ) : null}
      <OpenProposals target={target} />
    </section>
  );
}
