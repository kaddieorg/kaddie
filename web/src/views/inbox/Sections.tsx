import type { ReactNode } from 'react';

import type { SessionSummary } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { HighRiskFlag } from '../../components/HighRiskFlag';
import { ModelText } from '../../components/ModelBadge';
import { ObjectRef } from '../../components/ObjectRef';
import { arr, objectRefs, splitApiVersion } from '../../components/records/decode';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { REQUESTS_OF, decodeEdit } from '../proposals/model';
import { ageText, runState, type FindingGroup, type ProposalRow } from './model';
import type { Load } from './useInbox';

export function Section<T>({ id, title, load, children, aside }: { id: string; title: string; load: Load<T>; children: (v: T) => ReactNode; aside?: (v: T) => ReactNode }) {
  return (
    <section className="inbox-section" aria-labelledby={`inbox-${id}`}>
      <h2 id={`inbox-${id}`}>{title}</h2>
      {load.status === 'loading' ? <p role="status">Loading…</p> : null}
      {load.status === 'error' ? <ErrorNotice error={load.error} doing={`read ${title.toLowerCase()}`} /> : null}
      {load.status === 'ready' ? (
        <>
          {aside ? aside(load.value) : null}
          {children(load.value)}
        </>
      ) : null}
    </section>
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
        const { group, version } = splitApiVersion(r.apiVersion);
        return (
          <li key={i}>
            <ObjectRef apiGroup={group} version={version} resource={r.resource} namespace={r.namespace} name={r.name || '(all)'} />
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
  const git = gitState(row);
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
        {git ? (
          <>
            {' '}
            · <Text value={git} />
          </>
        ) : null}
      </p>
      <Targets row={row} />
      {row.highRisk ? <HighRiskFlag reasons={full ? row.reasons : row.reasons.slice(0, 1)} /> : null}
      {full ? <Protections row={row} /> : null}
    </li>
  );
}

function Protections({ row }: { row: ProposalRow }) {
  const found = [...new Set(row.reasons.flatMap((r) => (typeof r === 'object' && r.protection ? [r.protection] : [])))];
  if (found.length === 0) return null;
  return (
    <p>
      Matching protection:{' '}
      {found.map((r, i) => (
        <span key={r}>
          {i > 0 ? ', ' : ''}
          <AppLink to={routes.policyProtection(r)}>
            <Text value={r} />
          </AppLink>
        </span>
      ))}
    </p>
  );
}

export function HighRiskCount({ n, label }: { n: number; label: string }) {
  return (
    <p className="high-risk-count">
      {label}: <strong>{n}</strong>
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
  const objects = objectRefs(s.objects);
  return (
    <li className="inbox-item">
      <p>
        <SessionLink id={s.id} title={s.title} /> · ended {s.lastRun ? formatTime(s.lastRun.endedAt) : ''} ({s.lastRun?.outcome}, <Text value={s.lastRun?.reason ?? ''} />)
      </p>
      {s.lastRun?.summary ? <ModelText value={s.lastRun.summary} /> : null}
      {objects.length > 0 ? (
        <ul className="refs">
          {objects.map((o, i) => (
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

