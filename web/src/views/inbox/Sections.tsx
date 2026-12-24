import type { ReactNode } from 'react';

import type { SessionSummary } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { LoadSection } from '../../components/LoadSection';
import { liveOutcome } from '../../components/records/ProposalCard';
import { HighRiskFlag } from '../../components/HighRiskFlag';
import { ModelText } from '../../components/ModelBadge';
import { ObjectRef } from '../../components/ObjectRef';
import { addressRef } from '../../components/ObjectRef/resource';
import { arr } from '../../components/records/decode';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { appliedWhileOpen, REQUESTS_OF, decodeEdit, requestTarget } from '../proposals/model';
import { ageText, runState, type FindingGroup, type ProposalRow } from './model';
import type { Load } from '../../hooks/useLoad';
import type { Paged } from './useInbox';

/** One inbox section: its heading, the state of its read, and a note when the read stopped before the end. */
export function Section<T>({
  id,
  title,
  what,
  load,
  children,
  aside,
}: {
  id: string;
  title: string;
  /** What the section lists, for the note that more exists than was read. */
  what: string;
  load: Load<Paged<T>>;
  children: (v: Paged<T>) => ReactNode;
  aside?: (v: Paged<T>) => ReactNode;
}) {
  return (
    <section className="inbox-section" aria-labelledby={`inbox-${id}`}>
      <h2 id={`inbox-${id}`}>{title}</h2>
      <LoadSection load={load} doing={`read ${title.toLowerCase()}`}>
        {(v) => (
          <>
            {v.partial ? <PartialNote what={what} n={v.items.length} /> : null}
            {aside ? aside(v) : null}
            {children(v)}
          </>
        )}
      </LoadSection>
    </section>
  );
}

export function PartialNote({ what, n }: { what: string; n: number }) {
  return (
    <p className="muted" role="note">
      Partial: more than {n} {what} exist, so this may be incomplete.
    </p>
  );
}

function SessionLink({ id, title }: { id: string; title?: string }) {
  return (
    <AppLink to={routes.session(id)}>
      <Text value={title || id} />
    </AppLink>
  );
}

function Targets({ row }: { row: ProposalRow }) {
  const p = row.view.proposal;
  if (row.type === 'Git') {
    const edits = arr(p.spec.git?.edits).map(decodeEdit);
    return (
      <ul className="refs">
        {edits.map((e, i) => (
          <li key={i}>
            <Text value={`${e.operation || '?'} ${e.path}`} />
          </li>
        ))}
      </ul>
    );
  }
  return (
    <ul className="refs">
      {REQUESTS_OF(p).map((r, i) => {
        const t = requestTarget(r);
        return (
          <li key={i}>
            <ObjectRef {...addressRef(t)} name={t.name || '(all)'} />
          </li>
        );
      })}
    </ul>
  );
}

function gitState(row: ProposalRow): string | null {
  if (row.type !== 'Git') return null;
  const st = row.view.proposal.status ?? {};
  if (st.pr?.state) return `PR ${st.pr.state}`;
  if (st.approval?.phase === 'ReadyForPR') return 'Waiting for kaddie-git-writer';
  const phase = st.render?.phase;
  return `Render: ${phase ?? 'pending'}${st.render?.reason ? ` (${st.render.reason})` : ''}`;
}

export function ProposalItem({ row, now, full = false }: { row: ProposalRow; now: number; full?: boolean }) {
  const sid = row.view.proposal.spec.sessionId;
  const state = gitState(row) ?? (appliedWhileOpen(row.view.proposal) > 0 ? liveOutcome(row.view.proposal) : null);
  return (
    <li className="inbox-item">
      <p>
        <AppLink to={routes.proposal(row.name)}>
          <Text value={row.name} />
        </AppLink>{' '}
        <span className="tag">{row.type}</span> · {ageText(row.view.proposal.metadata.creationTimestamp, now)}
        {sid ? (
          <>
            {' '}
            · from session <SessionLink id={sid} />
          </>
        ) : null}
        {state ? (
          <>
            {' '}
            · <Text value={state} />
          </>
        ) : null}
      </p>
      <Targets row={row} />
      {row.highRisk ? <HighRiskFlag reasons={full ? row.reasons : row.reasons.slice(0, 1)} /> : null}
    </li>
  );
}

export function HighRiskCount({ n, label, partial }: { n: number; label: string; partial: boolean }) {
  return (
    <p className="high-risk-count">
      {label}: <strong>{n}</strong>
      {partial ? ' or more (partial: not every proposal was read)' : ''}
    </p>
  );
}

export function WaitingList({ rows, now }: { rows: ProposalRow[]; now: number }) {
  return rows.length === 0 ? (
    <p>Nothing is waiting for you.</p>
  ) : (
    <ul className="inbox-list">
      {rows.map((r) => (
        <ProposalItem key={r.view.proposal.metadata.uid || r.name} row={r} now={now} />
      ))}
    </ul>
  );
}

export function HighRiskList({ rows, now }: { rows: ProposalRow[]; now: number }) {
  return rows.length === 0 ? (
    <p>No high-risk proposals in the last 24 hours.</p>
  ) : (
    <ul className="inbox-list">
      {rows.map((r) => (
        <ProposalItem key={r.view.proposal.metadata.uid || r.name} row={r} now={now} full />
      ))}
    </ul>
  );
}

export function FindingsList({ groups }: { groups: FindingGroup[] }) {
  if (groups.length === 0) return <p>No new findings.</p>;
  return (
    <>
      {groups.map((g) => (
        <div key={g.trigger} className="inbox-group">
          <h3>
            {g.trigger ? (
              <AppLink to={routes.trigger(g.trigger)}>
                <Text value={g.trigger} />
              </AppLink>
            ) : (
              'Unknown trigger'
            )}{' '}
            {g.pinned ? <span className="tag">Scheduled, ran today</span> : null}
          </h3>
          <ul className="inbox-list">
            {g.sessions.map((s) => (
              <FindingItem key={s.id} s={s} />
            ))}
          </ul>
        </div>
      ))}
    </>
  );
}

function FindingItem({ s }: { s: SessionSummary }) {
  return (
    <li className="inbox-item">
      <p>
        <SessionLink id={s.id} title={s.title} /> · ended {s.lastRun ? formatTime(s.lastRun.endedAt) : ''} ({s.lastRun?.outcome}, <Text value={s.lastRun?.reason ?? ''} />)
      </p>
      {s.lastRun?.summary ? <ModelText value={s.lastRun.summary} /> : null}
      {s.objects.length > 0 ? (
        <ul className="refs">
          {s.objects.map((o, i) => (
            <li key={i}>
              <ObjectRef {...o} />
            </li>
          ))}
        </ul>
      ) : null}
      {s.proposals.length > 0 ? (
        <p>
          Proposals created:{' '}
          {s.proposals.map((n, i) => (
            <span key={n}>
              {i > 0 ? ', ' : ''}
              <AppLink to={routes.proposal(n)}>
                <Text value={n} />
              </AppLink>
            </span>
          ))}
        </p>
      ) : null}
    </li>
  );
}

export function SessionItems({ sessions, empty, stopped = false }: { sessions: SessionSummary[]; empty: string; stopped?: boolean }) {
  if (sessions.length === 0) return <p>{empty}</p>;
  return (
    <ul className="inbox-list">
      {sessions.map((s) => (
        <li key={s.id} className="inbox-item">
          <p>
            <SessionLink id={s.id} title={s.title} /> · <Text value={runState(s)} /> · last active {formatTime(s.lastActivityAt)}
            {stopped && s.lastRun ? <> · ended {formatTime(s.lastRun.endedAt)}</> : null}
          </p>
        </li>
      ))}
    </ul>
  );
}

