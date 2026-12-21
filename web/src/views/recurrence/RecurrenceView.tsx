import { useEffect, useMemo } from 'react';
import { useSearchParams } from 'react-router-dom';

import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { ModelText } from '../../components/ModelBadge';
import { ObjectRef } from '../../components/ObjectRef';
import { Text } from '../../components/Text';
import { formatInt, formatTime } from '../../format';
import { parseFilters, RECURRENCE_FILTER_KEYS, routes, type RecurrenceFilters } from '../../routes';
import { FilterForm } from '../sessions/FilterForm';
import { objectFilter } from '../sessions/filters';
import { groupSessions, GROUPINGS, NO_TRIGGER, recurring, type Group, type Grouping } from './model';
import { useOutcomes, useRecurrence, useThreshold, type OutcomeState } from './useRecurrence';

const TITLES: Record<Grouping, string> = { object: 'Object', namespace: 'Namespace', trigger: 'Trigger' };

function RecurrenceFilterForm({ filters }: { filters: RecurrenceFilters }) {
  return (
    <FilterForm label="Filter the recurrence view" idPrefix="r" filters={filters} keys={RECURRENCE_FILTER_KEYS} to={routes.recurrence}>
      {({ text, time, check }) => (
        <>
          {text('object', 'Object')}
          {text('namespace', 'Namespace')}
          {text('trigger', 'Trigger')}
          {time('from', 'Sessions started from')}
          {time('to', 'Sessions started until')}
          {check('recurring', 'Recurring only', '1')}
        </>
      )}
    </FilterForm>
  );
}

const counts = (m: ReadonlyMap<string, number>) => [...m.entries()].sort((a, b) => b[1] - a[1]).map(([k, n]) => `${k}: ${n}`).join(', ');

function outcomeText(s: OutcomeState | undefined): string {
  if (s === undefined) return 'reading';
  if (s === 'open') return 'no outcome yet';
  if (s === 'removed') return 'removed by retention: see the timeline';
  if (s === 'unread') return 'not read';
  return s;
}

function Row({ g, by, outcomes }: { g: Group; by: Grouping; outcomes: ReadonlyMap<string, OutcomeState> }) {
  const last = g.latest?.lastRun;
  return (
    <tr>
      <th scope="row">
        {by === 'object' && g.object ? (
          <ObjectRef {...g.object} />
        ) : by === 'trigger' && g.key !== NO_TRIGGER ? (
          <AppLink to={routes.trigger(g.key)}>
            <Text value={g.key} />
          </AppLink>
        ) : (
          <Text value={g.key} />
        )}
        {g.possiblyUndercounted ? <div className="muted">Possibly under-counted: a session in this group listed only part of its objects.</div> : null}
        {by === 'object' && g.object ? (
          <div>
            <AppLink to={routes.sessions({ object: objectFilter(g.object) })}>sessions</AppLink>
          </div>
        ) : null}
      </th>
      <td>{formatInt(g.sessions.length)}</td>
      <td>
        <Text value={counts(g.byTrigger)} />
      </td>
      <td>
        <Text value={counts(g.bySource)} />
      </td>
      <td>
        <time dateTime={g.first}>{formatTime(g.first)}</time>
      </td>
      <td>
        <time dateTime={g.last}>{formatTime(g.last)}</time>
      </td>
      <td>
        {g.proposals.length === 0 ? (
          'none'
        ) : (
          <ul>
            {g.proposals.map((p) => (
              <li key={p}>
                <AppLink to={routes.proposal(p)}>
                  <Text value={p} />
                </AppLink>
                : {outcomeText(outcomes.get(p))}
              </li>
            ))}
          </ul>
        )}
      </td>
      <td>
        {last?.summary ? <ModelText value={last.summary} /> : 'no finished run'}
        {g.latest ? <AppLink to={routes.session(g.latest.id)}>latest session</AppLink> : null}
      </td>
    </tr>
  );
}

export function RecurrenceView() {
  useEffect(() => {
    document.title = 'Recurrence view · Kaddie';
  }, []);
  const [search] = useSearchParams();
  const filters = useMemo(() => parseFilters(search, RECURRENCE_FILTER_KEYS), [search]);
  const by: Grouping = GROUPINGS.find((g) => g === filters.group) ?? 'object';
  const threshold = useThreshold();
  const loaded = useRecurrence(filters);
  const groups = useMemo(() => {
    const all = groupSessions(loaded.sessions, by);
    return filters.recurring === '1' ? recurring(all, threshold) : all;
  }, [loaded.sessions, by, filters.recurring, threshold]);
  const proposalNames = useMemo(() => [...new Set(groups.flatMap((g) => g.proposals))], [groups]);
  const outcomes = useOutcomes(loaded.status === 'ready' ? proposalNames : []);
  const truncated = loaded.sessions.filter((s) => s.objectsTruncated).length;
  return (
    <div className="view">
      <h1>Recurrence view</h1>
      <p className="muted">
        This is display only. Nothing here is written into a session, sent to the agent or used by any component: the agent does not remember across sessions, and
        this page is how you see what it cannot. It is computed from session summaries on each request and stored nowhere.
      </p>
      <p className="muted">Window: sessions started in the last 30 days unless you set one. Recurring means more than {threshold} sessions in the window.</p>
      <RecurrenceFilterForm filters={filters} />
      <nav aria-label="Grouping">
        {GROUPINGS.map((g) => (
          <AppLink key={g} to={routes.recurrence({ ...filters, group: g })} className={g === by ? 'nav-link active' : 'nav-link'}>
            By {g}
          </AppLink>
        ))}
      </nav>
      {loaded.status === 'loading' ? <p role="status">Reading sessions: {loaded.sessions.length} so far.</p> : null}
      {loaded.status === 'error' ? <ErrorNotice error={loaded.error} doing="list sessions" /> : null}
      {loaded.status === 'ready' && loaded.partial ? <p className="muted">The window holds more sessions than one view reads. Narrow the time window to see the rest.</p> : null}
      {truncated > 0 ? (
        <p className="muted">
          {truncated} session{truncated === 1 ? '' : 's'} listed only part of the objects touched (summaries keep at most 200), so counts per object are possibly
          under-counted.
        </p>
      ) : null}
      {groups.length > 0 ? (
        <table>
          <caption>Sessions by {by}</caption>
          <thead>
            <tr>
              <th scope="col">{TITLES[by]}</th>
              <th scope="col">Sessions</th>
              <th scope="col">By trigger</th>
              <th scope="col">By source</th>
              <th scope="col">First</th>
              <th scope="col">Last</th>
              <th scope="col">Proposals and outcomes</th>
              <th scope="col">Latest run</th>
            </tr>
          </thead>
          <tbody>
            {groups.map((g) => (
              <Row key={g.key} g={g} by={by} outcomes={outcomes} />
            ))}
          </tbody>
        </table>
      ) : loaded.status === 'ready' ? (
        <p>No sessions match in this window.</p>
      ) : null}
    </div>
  );
}
