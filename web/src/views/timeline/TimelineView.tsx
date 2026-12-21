import { useEffect, useMemo, useState, type FormEvent } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';

import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { ModelText } from '../../components/ModelBadge';
import { ObjectRef } from '../../components/ObjectRef';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { parseFilters, routes, TIMELINE_FILTER_KEYS, type TimelineFilters } from '../../routes';
import { fromLocalInput, objectFilterError, toLocalInput } from '../sessions/filters';
import {
  groupByObject,
  matchesFilters,
  followUpFor,
  type EntryGroup,
  type Fetched,
  type FollowUp,
  type TimelineEntry,
} from './model';
import { useTimeline, type Progress } from './useTimeline';

const LABELS: Record<(typeof TIMELINE_FILTER_KEYS)[number], string> = {
  namespace: 'Namespace',
  object: 'Object',
  type: 'Type',
  actor: 'Actor',
  trigger: 'Trigger',
  outcome: 'Outcome',
  from: 'Sessions started from',
  to: 'Sessions started until',
  group: 'Group by object',
};

function FilterForm({ filters }: { filters: TimelineFilters }) {
  const navigate = useNavigate();
  const [draft, setDraft] = useState<TimelineFilters>(filters);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setDraft(filters), [filters]);
  const set = (k: keyof TimelineFilters, v: string) => setDraft((d) => ({ ...d, [k]: v }));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const err = objectFilterError(draft.object?.trim() ?? '');
    setError(err);
    if (err) return;
    const clean: TimelineFilters = {};
    for (const k of TIMELINE_FILTER_KEYS) if (draft[k]?.trim()) clean[k] = draft[k]!.trim();
    navigate(routes.timeline(clean));
  };
  const text = (k: 'namespace' | 'object' | 'actor' | 'trigger' | 'outcome') => (
    <div className="field" key={k}>
      <label htmlFor={`t-${k}`}>{LABELS[k]}</label>
      <input id={`t-${k}`} type="text" value={draft[k] ?? ''} onChange={(e) => set(k, e.target.value)} aria-invalid={k === 'object' && error !== null} />
    </div>
  );
  return (
    <form className="filters" onSubmit={submit} aria-label="Filter the timeline">
      {text('namespace')}
      {text('object')}
      <div className="field">
        <label htmlFor="t-type">{LABELS.type}</label>
        <select id="t-type" value={draft.type ?? ''} onChange={(e) => set('type', e.target.value)}>
          <option value="">Any</option>
          <option value="Api">Api</option>
          <option value="Git">Git</option>
        </select>
      </div>
      {text('actor')}
      {text('trigger')}
      {text('outcome')}
      <div className="field">
        <label htmlFor="t-from">{LABELS.from}</label>
        <input id="t-from" type="datetime-local" value={toLocalInput(draft.from)} onChange={(e) => set('from', fromLocalInput(e.target.value))} />
      </div>
      <div className="field">
        <label htmlFor="t-to">{LABELS.to}</label>
        <input id="t-to" type="datetime-local" value={toLocalInput(draft.to)} onChange={(e) => set('to', fromLocalInput(e.target.value))} />
      </div>
      <div className="field">
        <label htmlFor="t-group">
          <input id="t-group" type="checkbox" checked={draft.group === 'object'} onChange={(e) => set('group', e.target.checked ? 'object' : '')} /> {LABELS.group}
        </label>
      </div>
      {error ? <p role="alert">{error}</p> : null}
      <button type="submit">Apply</button>
    </form>
  );
}

function ProgressLine({ p }: { p: Progress }) {
  const notes: string[] = [];
  if (p.sessionsPartial) notes.push('The window holds more sessions than one view reads. Narrow the time window to see the rest.');
  if (p.proposalsCapped) notes.push('Only the first proposals were checked. Narrow the time window to see the rest.');
  if (p.recordsPartial) notes.push('Some sessions are long: only their first records were read, so a rebuilt entry may be missing.');
  if (p.unobserved > 0) notes.push(`${p.unobserved} removed proposal${p.unobserved === 1 ? '' : 's'} had no recorded outcome signal and cannot be shown. See the audit log.`);
  if (p.failed > 0) notes.push(`${p.failed} read${p.failed === 1 ? '' : 's'} failed. The list is partial.`);
  return (
    <div className="timeline-progress" role="status">
      {p.stage === 'done' ? (
        <p>
          Done. Read {p.sessions} sessions and {p.proposalsChecked} proposals; {p.removed} removed by retention.
        </p>
      ) : (
        <p>
          {p.stage === 'listing'
            ? `Listing sessions: ${p.sessions} so far.`
            : p.stage === 'checking'
              ? `Reading proposals live: ${p.proposalsChecked} of ${p.proposalsTotal}.`
              : `Rebuilding ${p.removed} removed proposal${p.removed === 1 ? '' : 's'} from session records.`}{' '}
          Results appear as they arrive.
        </p>
      )}
      {notes.map((n) => (
        <p key={n} className="muted">
          {n}
        </p>
      ))}
    </div>
  );
}

function FollowUpView({ f }: { f: FollowUp }) {
  return (
    <div className="followup">
      <p>
        <strong>The agent&apos;s follow-up</strong> (what the agent said afterwards, not a measured result)
      </p>
      {!f.run ? (
        <p>No follow-up run was recorded.</p>
      ) : !f.run.ended ? (
        <p>The follow-up run has not ended.</p>
      ) : (
        <>
          <p>
            Run <Text value={f.run.id} /> {f.run.outcome ? <>ended <Text value={f.run.outcome} /></> : 'ended'}.
          </p>
          {f.run.summary ? <ModelText value={f.run.summary} /> : null}
          <p>{f.createdProposal ? 'The follow-up run created another proposal.' : 'The follow-up run created no other proposal.'}</p>
        </>
      )}
    </div>
  );
}

function LiveFollowUp({ entry, load }: { entry: TimelineEntry; load: (id: string) => Promise<Fetched> }) {
  const [state, setState] = useState<{ status: 'idle' | 'loading' | 'failed' } | { status: 'ready'; f: FollowUp | null; partial: boolean }>({ status: 'idle' });
  if (state.status === 'ready') {
    return state.f ? <FollowUpView f={state.f} /> : <p>No proposal-outcome signal is recorded for this proposal{state.partial ? ' in the records read' : ''}.</p>;
  }
  return (
    <p>
      <button
        type="button"
        disabled={state.status === 'loading'}
        onClick={() => {
          setState({ status: 'loading' });
          load(entry.sessionId).then(
            (r) => setState({ status: 'ready', f: followUpFor(r.records, entry.proposal)?.followUp ?? null, partial: r.partial }),
            () => setState({ status: 'failed' }),
          );
        }}
      >
        Load the agent&apos;s follow-up
      </button>
      {state.status === 'failed' ? ' The records could not be read.' : null}
    </p>
  );
}

function Entry({ e, load }: { e: TimelineEntry; load: (id: string) => Promise<Fetched> }) {
  const live = e.provenance === 'live';
  return (
    <li className="timeline-entry" data-provenance={e.provenance}>
      <p>
        <time dateTime={e.time} title={e.time}>
          {formatTime(e.time)}
        </time>{' '}
        <strong>
          <Text value={e.type || 'Unknown type'} />
        </strong>{' '}
        <AppLink to={routes.proposal(e.proposal)}>
          <Text value={e.proposal} />
        </AppLink>
      </p>
      {live ? (
        <p className="muted">Live: read from the API server just now.</p>
      ) : (
        <p className="notice">
          <strong>Drafted copy.</strong> The live object has been removed by retention. This is rebuilt from the agent&apos;s copy of what it drafted and the
          outcome signal it received. It cannot be acted on.
        </p>
      )}
      <dl className="facts">
        <dt>Outcome</dt>
        <dd>
          <Text value={e.outcome} />
          {live ? null : <span className="muted"> (as observed at the time)</span>}
        </dd>
        <dt>Who</dt>
        <dd>
          {e.actors === null ? (
            <>Not carried by the record: see audit log.</>
          ) : e.actors.length === 0 ? (
            'not recorded on the proposal'
          ) : (
            <ul>
              {e.actors.map((a) => (
                <li key={`${a.role}:${a.who}`}>
                  <Text value={a.who} /> {a.role}
                </li>
              ))}
            </ul>
          )}
        </dd>
        <dt>Targets</dt>
        <dd>
          {e.targets.length === 0 && e.paths.length === 0 ? 'none recorded' : null}
          {e.targets.map((t, i) => (
            <span key={i} className="timeline-target">
              <ObjectRef {...t} />{' '}
            </span>
          ))}
          {e.paths.map((p) => (
            <code key={p}>
              <Text value={p} />{' '}
            </code>
          ))}
        </dd>
        {e.results.length > 0 ? (
          <>
            <dt>Results</dt>
            <dd>
              <ol start={0}>
                {e.results.map((r) => (
                  <li key={r.index}>
                    request {r.index}: <Text value={r.outcome} />
                    {r.message ? <>: <Text value={r.message} /></> : null}
                  </li>
                ))}
              </ol>
            </dd>
          </>
        ) : null}
        <dt>Session</dt>
        <dd>
          <AppLink to={routes.session(e.sessionId, e.runId ? { run: e.runId } : {})}>
            <Text value={e.sessionId} />
          </AppLink>
          {e.runId ? (
            <>
              , run <Text value={e.runId} />
            </>
          ) : null}
        </dd>
        {e.trigger ? (
          <>
            <dt>Started by trigger</dt>
            <dd>
              <AppLink to={routes.trigger(e.trigger)}>
                <Text value={e.trigger} />
              </AppLink>
            </dd>
          </>
        ) : null}
      </dl>
      {e.followUp !== undefined ? (
        e.followUp ? (
          <FollowUpView f={e.followUp} />
        ) : null
      ) : (
        <LiveFollowUp entry={e} load={load} />
      )}
    </li>
  );
}

function Group({ g, load }: { g: EntryGroup; load: (id: string) => Promise<Fetched> }) {
  return (
    <section>
      <h2>{g.target ? <ObjectRef {...g.target} /> : 'No object targets'}</h2>
      <ol className="timeline">
        {g.entries.map((e) => (
          <Entry key={e.key} e={e} load={load} />
        ))}
      </ol>
    </section>
  );
}

export function TimelineView() {
  useEffect(() => {
    document.title = 'Agent change timeline · Kaddie';
  }, []);
  const [search] = useSearchParams();
  const filters = useMemo(() => parseFilters(search, TIMELINE_FILTER_KEYS), [search]);
  const { entries, progress, error, loadRecords } = useTimeline({
    ...(filters.namespace ? { namespace: filters.namespace } : {}),
    ...(filters.object ? { object: filters.object } : {}),
    ...(filters.trigger ? { trigger: filters.trigger } : {}),
    ...(filters.from ? { from: filters.from } : {}),
    ...(filters.to ? { to: filters.to } : {}),
  });
  const shown = useMemo(
    () => entries.filter((e) => matchesFilters(e, filters)).sort((a, b) => (a.time < b.time ? 1 : a.time > b.time ? -1 : 0)),
    [entries, filters],
  );
  return (
    <div className="view">
      <h1>Agent change timeline</h1>
      <p className="muted">
        Every proposal with an outcome, newest first. This page only reads: it never acts and never re-proposes. It is not a cluster change log. Time window: sessions
        started in the last 30 days unless you set one.
      </p>
      <FilterForm filters={filters} />
      <ProgressLine p={progress} />
      {error ? <ErrorNotice error={error} doing="read the timeline" /> : null}
      {filters.group === 'object' ? (
        groupByObject(shown).map((g) => <Group key={g.key} g={g} load={loadRecords} />)
      ) : (
        <ol className="timeline">
          {shown.map((e) => (
            <Entry key={e.key} e={e} load={loadRecords} />
          ))}
        </ol>
      )}
      {progress.stage === 'done' && !error && shown.length === 0 ? <p>No proposal with an outcome matches in this window.</p> : null}
    </div>
  );
}
