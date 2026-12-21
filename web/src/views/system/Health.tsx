import { useCallback, type ReactNode } from 'react';

import { PermissionError } from '../../api/errors';
import type { SessionSummary } from '../../api/types';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Forbidden } from '../../components/Forbidden';
import { Text } from '../../components/Text';
import { formatInt } from '../../format';
import { useServices } from '../../services';
import { hasOutcome, isExpired, proposalType } from '../proposals/model';
import { useLoad, type Load } from '../../hooks/useLoad';

const DAY = 24 * 3600 * 1000;
const QUOTA_KEY = 'count/sreproposals.kaddie.org';

function Loading({ what }: { what: string }) {
  return <p aria-busy="true">Loading {what}…</p>;
}

function counts(items: string[]): [string, number][] {
  const m = new Map<string, number>();
  for (const i of items) m.set(i, (m.get(i) ?? 0) + 1);
  return [...m.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));
}

function CountList({ rows, empty }: { rows: [string, number][]; empty: string }) {
  if (rows.length === 0) return <p className="muted">{empty}</p>;
  return (
    <ul>
      {rows.map(([k, n]) => (
        <li key={k}>
          <Text value={k} />: {formatInt(n)}
        </li>
      ))}
    </ul>
  );
}

interface SectionProps<T> {
  title: string;
  state: Load<T>;
  retry: () => void;
  children: (v: T) => ReactNode;
}

function Section<T>({ title, state, retry, children }: SectionProps<T>) {
  return (
    <section aria-label={title}>
      <h2>{title}</h2>
      {state.status === 'loading' ? <Loading what={title.toLowerCase()} /> : null}
      {state.status === 'error' ? <ErrorNotice error={state.error} doing={`read ${title.toLowerCase()}`} onRetry={retry} /> : null}
      {state.status === 'ready' ? children(state.value) : null}
    </section>
  );
}

export function ProposalHealth({ expirySeconds }: { expirySeconds: number }) {
  const { k8s, exec } = useServices();
  const proposals = useLoad(useCallback(async (signal) => {
    const l = await exec.listProposals({ limit: 100, signal });
    return { items: l.items ?? [], more: !!l.continue };
  }, [exec]));
  const quota = useLoad(useCallback(async (signal) => (await k8s.listSystemQuotas(signal)).items ?? [], [k8s]));
  const now = Date.now();
  return (
    <>
      <Section title="Proposal health" state={proposals.state} retry={proposals.reload}>
        {({ items, more }) => {
          const open = items.filter((v) => !hasOutcome(v.proposal) && !isExpired(v.proposal, expirySeconds, now)).map((v) => v.proposal);
          const recent = items.filter((v) => {
            const t = Date.parse(v.proposal.metadata.creationTimestamp ?? '');
            return !Number.isNaN(t) && now - t <= DAY && v.highRisk;
          });
          return (
            <>
              {more ? <p className="muted">Counted over the first {items.length} proposals only.</p> : null}
              <p className="field-label">Open proposals by type</p>
              <CountList rows={counts(open.map(proposalType))} empty="No open proposals." />
              <p className="field-label">High-risk proposals in the last 24 hours</p>
              <p>{formatInt(recent.length)} flagged by kaddie-ui’s evaluation, computed just now as you. First reason of each:</p>
              <CountList
                rows={counts(recent.map((v) => v.static[0]?.reason ?? 'RenderFailed'))}
                empty="None."
              />
            </>
          );
        }}
      </Section>
      <section aria-label="Proposal quota">
        <h3>Stored proposals against the quota</h3>
        {quota.state.status === 'loading' ? <Loading what="the quota" /> : null}
        {quota.state.status === 'error' ? (
          quota.state.error instanceof PermissionError ? (
            <Forbidden error={quota.state.error} />
          ) : (
            <ErrorNotice error={quota.state.error} doing="read the proposal quota" onRetry={quota.reload} />
          )
        ) : null}
        {quota.state.status === 'ready'
          ? (() => {
              const q = quota.state.value.find((x) => x.status?.hard?.[QUOTA_KEY] !== undefined);
              return q ? (
                <p>
                  {q.status?.used?.[QUOTA_KEY] ?? '0'} of {q.status?.hard?.[QUOTA_KEY]} in quota <Text value={q.metadata.name} />.
                </p>
              ) : (
                <p className="muted">No ResourceQuota in kaddie-system limits the number of stored proposals.</p>
              );
            })()
          : null}
      </section>
    </>
  );
}

const MAX_PAGES = 4;

interface SessionStats {
  activeToday: number;
  running: number;
  queued: number;
  startedBySource: [string, number][];
  stoppedByReason: [string, number][];
  complete: boolean;
}

export function SessionHealth() {
  const { sessions } = useServices();
  const { state, reload } = useLoad(useCallback(async (signal) => {
    const startOfDay = new Date();
    startOfDay.setUTCHours(0, 0, 0, 0);
    const since = startOfDay.getTime();
    const all: SessionSummary[] = [];
    let token: string | undefined;
    let complete = false;
    for (let page = 0; page < MAX_PAGES; page++) {
      const r = await sessions.list({}, token, signal);
      all.push(...r.sessions);
      token = r.nextPageToken;
      const last = r.sessions[r.sessions.length - 1];
      if (!token || (last && Date.parse(last.lastActivityAt) < since)) {
        complete = true;
        break;
      }
    }
    const today = (ts: string | undefined) => !!ts && Date.parse(ts) >= since;
    const stats: SessionStats = {
      activeToday: all.filter((s) => today(s.lastActivityAt)).length,
      running: all.filter((s) => s.currentRun && (s.currentRun.state === 'Running' || s.currentRun.state === 'Claimed')).length,
      queued: all.filter((s) => s.currentRun?.state === 'Queued').length,
      startedBySource: counts(all.filter((s) => today(s.createdAt)).map((s) => s.source)),
      stoppedByReason: counts(
        all.filter((s) => s.lastRun && s.lastRun.outcome !== 'Completed' && today(s.lastRun.endedAt)).map((s) => `${s.lastRun?.outcome}: ${s.lastRun?.reason}`),
      ),
      complete,
    };
    return stats;
  }, [sessions]));
  return (
    <Section title="Session health" state={state} retry={reload}>
      {(s) => (
        <>
          {!s.complete ? <p className="muted">Counted over the most recently active sessions only.</p> : null}
          <ul>
            <li>Sessions with activity today (UTC): {formatInt(s.activeToday)}</li>
            <li>Runs active: {formatInt(s.running)}</li>
            <li>Runs queued: {formatInt(s.queued)}</li>
          </ul>
          <p className="field-label">Sessions started today by source</p>
          <CountList rows={s.startedBySource} empty="None started today." />
          <p className="field-label">Stopped runs today by reason</p>
          <CountList rows={s.stoppedByReason} empty="No run stopped today." />
        </>
      )}
    </Section>
  );
}

export function TriggerHealth() {
  const { k8s } = useServices();
  const { state, reload } = useLoad(
    useCallback(async (signal) => {
      try {
        return { served: true as const, items: (await k8s.listTriggers(signal)).items ?? [] };
      } catch (e) {
        if (e && typeof e === 'object' && 'status' in e && (e as { status: number }).status === 404) return { served: false as const, items: [] };
        throw e;
      }
    }, [k8s]),
  );
  return (
    <Section title="Trigger health" state={state} retry={reload}>
      {(v) => {
        if (!v.served) {
          return (
            <p role="note">
              Triggers are not available here: the SRETrigger API is not served by this cluster. Nothing about triggers can be shown. Pausing and
              resuming triggers above still works.
            </p>
          );
        }
        const invalid = v.items.filter((t) => t.status?.conditions?.some((c) => c.type === 'Valid' && c.status === 'False'));
        const fired = v.items.reduce((n, t) => n + (t.status?.firedToday ?? 0), 0);
        const suppressed = counts(
          v.items.flatMap((t) => Object.entries(t.status?.suppressedToday ?? {}).flatMap(([reason, n]) => Array<string>(n).fill(reason))),
        );
        return (
          <>
            <p className="field-label">Triggers by mode</p>
            <CountList rows={counts(v.items.map((t) => t.spec?.mode ?? 'Shadow'))} empty="No triggers." />
            <p>Fires today: {formatInt(fired)}.</p>
            <p className="field-label">Suppressed today, by reason</p>
            <CountList rows={suppressed} empty="Nothing suppressed today." />
            <p className="field-label">Invalid triggers</p>
            {invalid.length === 0 ? (
              <p className="muted">No invalid triggers.</p>
            ) : (
              <ul>
                {invalid.map((t) => (
                  <li key={t.metadata.name}>
                    <Text value={t.metadata.name} />:{' '}
                    <Text value={t.status?.conditions?.find((c) => c.type === 'Valid')?.message ?? 'no message'} />
                  </li>
                ))}
              </ul>
            )}
          </>
        );
      }}
    </Section>
  );
}

export function ComponentHealth() {
  const { k8s } = useServices();
  const { state, reload } = useLoad(useCallback(async (signal) => (await k8s.listSystemDeployments(signal)).items ?? [], [k8s]));
  if (state.status === 'error' && state.error instanceof PermissionError) {
    return (
      <section aria-label="Component readiness">
        <h2>Component readiness</h2>
        <p role="note">You can’t read Deployments in kaddie-system, so component readiness is not shown.</p>
        <Forbidden error={state.error} />
      </section>
    );
  }
  return (
    <Section title="Component readiness" state={state} retry={reload}>
      {(items) =>
        items.length === 0 ? (
          <p className="muted">No Deployments in kaddie-system.</p>
        ) : (
          <ul>
            {items.map((d) => (
              <li key={d.metadata.name}>
                <Text value={d.metadata.name} />: {d.status?.readyReplicas ?? 0} of {d.spec?.replicas ?? 0} ready
              </li>
            ))}
          </ul>
        )
      }
    </Section>
  );
}
