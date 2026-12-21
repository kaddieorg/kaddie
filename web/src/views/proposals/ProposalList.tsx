import { useCallback, useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';

import { ApiError } from '../../api/errors';
import type { ProposalView } from '../../api/exec';
import type { LiveProposal } from '../../api/k8s';
import { AppLink } from '../../components/AppLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { HighRiskFlag, type Reason } from '../../components/HighRiskFlag';
import { liveOutcome } from '../../components/records/ProposalCard';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { useServices } from '../../services';
import { hasOutcome, isExpired, proposalType, riskReasons } from './model';

const FILTERS = [
  { value: 'actionable', label: 'Actionable' },
  { value: 'highrisk', label: 'High risk' },
  { value: 'awaiting', label: 'Awaiting approval' },
  { value: 'finished', label: 'Finished' },
  { value: 'all', label: 'All' },
] as const;
type FilterValue = (typeof FILTERS)[number]['value'];
const isFilter = (v: string | null): v is FilterValue => FILTERS.some((f) => f.value === v);

interface Row {
  p: LiveProposal;
  highRisk: boolean;
  risk: Reason[];
  open: boolean;
  expired: boolean;
}

function matches(f: FilterValue, r: Row): boolean {
  switch (f) {
    case 'actionable':
      return r.open && !r.expired;
    case 'highrisk':
      return r.highRisk;
    case 'awaiting': {
      const st = r.p.status ?? {};
      return proposalType(r.p) === 'Git' && r.open && !r.expired && st.render?.phase === 'Rendered' && !st.approval;
    }
    case 'finished':
      return !r.open;
    case 'all':
      return true;
  }
}

interface Loaded {
  items: ProposalView[];
  next: string | undefined;
}

export function ProposalList() {
  const { exec, auth } = useServices();
  const [params, setParams] = useSearchParams();
  const filter: FilterValue = isFilter(params.get('filter')) ? (params.get('filter') as FilterValue) : 'actionable';
  const type = params.get('type') ?? '';
  const session = params.get('session') ?? '';

  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [expiry, setExpiry] = useState(0);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let live = true;
    setData(null);
    setError(null);
    void auth.loadConfig().then(
      (c) => live && setExpiry(c.proposalExpirySeconds),
      () => undefined,
    );
    exec.listProposals().then(
      (l) => live && setData({ items: l.items ?? [], next: l.continue }),
      (e: unknown) => live && setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed')),
    );
    return () => {
      live = false;
    };
  }, [exec, auth, attempt]);

  const loadMore = useCallback(async () => {
    if (!data?.next) return;
    setLoadingMore(true);
    try {
      const l = await exec.listProposals({ continueToken: data.next });
      setData({ items: [...data.items, ...(l.items ?? [])], next: l.continue });
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed'));
    } finally {
      setLoadingMore(false);
    }
  }, [exec, data]);

  const rows: Row[] = useMemo(() => {
    const now = Date.now();
    return (data?.items ?? []).map((v) => ({
        p: v.proposal,
        highRisk: v.highRisk,
        risk: riskReasons(v),
        open: !hasOutcome(v.proposal),
        expired: isExpired(v.proposal, expiry, now),
    }));
  }, [data, expiry]);
  const shown = rows
    .filter((r) => matches(filter, r))
    .filter((r) => (type ? proposalType(r.p) === type : true))
    .filter((r) => (session ? r.p.spec.sessionId === session : true))
    .sort((a, b) => Date.parse(b.p.metadata.creationTimestamp ?? '') - Date.parse(a.p.metadata.creationTimestamp ?? ''));
  const highRiskCount = rows.filter((r) => r.highRisk).length;

  const set = (k: string, v: string) => {
    const next = new URLSearchParams(params);
    if (v) next.set(k, v);
    else next.delete(k);
    setParams(next);
  };

  return (
    <div className="view">
      <h1>Proposals</h1>
      <p className="high-risk-count">
        High-risk proposals: <strong>{highRiskCount}</strong>
        {data?.next ? ' so far (more are not loaded yet)' : ''}. Evaluated by kaddie-ui just now, as you, for every proposal listed here; nothing is stored.
      </p>
      <form className="filters" aria-label="Filter proposals" onSubmit={(e) => e.preventDefault()}>
        <div className="field">
          <label htmlFor="pf-filter">Show</label>
          <select id="pf-filter" value={filter} onChange={(e) => set('filter', e.target.value)}>
            {FILTERS.map((f) => (
              <option key={f.value} value={f.value}>
                {f.label}
              </option>
            ))}
          </select>
        </div>
        <div className="field">
          <label htmlFor="pf-type">Type</label>
          <select id="pf-type" value={type} onChange={(e) => set('type', e.target.value)}>
            <option value="">Any</option>
            <option value="Api">Api</option>
            <option value="Git">Git</option>
          </select>
        </div>
        <div className="field">
          <label htmlFor="pf-session">Session</label>
          <input id="pf-session" type="text" value={session} onChange={(e) => set('session', e.target.value.trim())} />
        </div>
      </form>
      {error ? <ErrorNotice error={error} doing="list proposals" onRetry={() => setAttempt((n) => n + 1)} /> : null}
      {!data && !error ? <p aria-busy="true">Loading proposals…</p> : null}
      {data ? (
        shown.length === 0 ? (
          <p role="note">No proposals match this filter.{rows.length > 0 ? ` ${rows.length} loaded in all.` : ''}</p>
        ) : (
          <table className="proposal-table">
            <caption className="visually-hidden">Proposals, newest first</caption>
            <thead>
              <tr>
                <th scope="col">Proposal</th>
                <th scope="col">Type</th>
                <th scope="col">State</th>
                <th scope="col">Created</th>
                <th scope="col">Risk</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((r) => (
                <tr key={r.p.metadata.uid || r.p.metadata.name}>
                  <th scope="row">
                    <AppLink to={routes.proposal(r.p.metadata.name)}>
                      <Text value={r.p.metadata.name} />
                    </AppLink>
                  </th>
                  <td>
                    <Text value={proposalType(r.p)} />
                  </td>
                  <td>
                    {r.open && r.expired ? 'Expired' : <Text value={liveOutcome(r.p)} />}
                  </td>
                  <td title={r.p.metadata.creationTimestamp}>{r.p.metadata.creationTimestamp ? formatTime(r.p.metadata.creationTimestamp) : ''}</td>
                  <td>{r.highRisk ? <HighRiskFlag reasons={r.risk} /> : <span className="muted">Not flagged</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )
      ) : null}
      {data?.next ? (
        <p>
          <button type="button" onClick={() => void loadMore()} disabled={loadingMore}>
            {loadingMore ? 'Loading…' : 'Load more proposals'}
          </button>
        </p>
      ) : null}
    </div>
  );
}
