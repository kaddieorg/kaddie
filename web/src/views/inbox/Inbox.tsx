import { useEffect, useMemo, useRef, useState } from 'react';

import { haltedReason, useSreMode } from '../../components/ModeBanner';
import { Text } from '../../components/Text';
import { useAuth } from '../../auth/AuthProvider';
import {
  findingCount,
  inboxTitle,
  mySessions,
  newFindings,
  recentHighRisk,
  stoppedRuns,
  waitingProposals,
} from './model';
import { notifyNew, notifyPermission, requestNotifyPermission, type NotifyPermission } from './notify';
import { FindingsList, HighRiskCount, HighRiskList, Section, SessionItems, WaitingList } from './Sections';
import { useInbox } from './useInbox';

function SystemBanner() {
  const { state } = useSreMode();
  if (state.status === 'loading') return null;
  const ready = state.status === 'ready' ? state : null;
  if (ready && ready.mode === 'Enabled' && !ready.triggersPaused) return null;
  return (
    <section className="inbox-section" aria-labelledby="inbox-system">
      <h2 id="inbox-system">System</h2>
      <div className={`banner ${!ready || ready.mode === 'Halted' ? 'banner-halted' : 'banner-paused'}`} role="status">
        {ready ? (
          <>
            <p>
              Mode: <strong>{ready.mode}</strong>
              {ready.reason ? (
                <>
                  . Reason: <Text value={ready.reason} />
                </>
              ) : null}
              {ready.changedBy ? (
                <>
                  . Changed by <Text value={ready.changedBy} />
                </>
              ) : null}
            </p>
            <p>{ready.triggersPaused ? 'Triggers are paused: nothing automatic will fire.' : 'Triggers are not paused.'}</p>
          </>
        ) : (
          <p>{haltedReason(state)}</p>
        )}
      </div>
    </section>
  );
}

function useNewItemNotifications(waiting: string[] | null, findings: string[] | null, enabled: boolean) {
  const seen = useRef<{ waiting: Set<string>; findings: Set<string> } | null>(null);
  useEffect(() => {
    if (!waiting || !findings) return;
    if (!seen.current) {
      seen.current = { waiting: new Set(waiting), findings: new Set(findings) };
      return;
    }
    const newW = waiting.filter((k) => !seen.current!.waiting.has(k)).length;
    const newF = findings.filter((k) => !seen.current!.findings.has(k)).length;
    for (const k of waiting) seen.current.waiting.add(k);
    for (const k of findings) seen.current.findings.add(k);
    if (enabled && (newW > 0 || newF > 0)) notifyNew(newW, newF);
  }, [waiting, findings, enabled]);
}

function NotificationsControl({ permission, onAsk }: { permission: NotifyPermission; onAsk: () => void }) {
  if (permission === 'unsupported') return <p>This browser does not support notifications.</p>;
  if (permission === 'granted') return <p>Notifications are on. They show counts only, are made by your browser, and nothing is sent anywhere.</p>;
  if (permission === 'denied') return <p>Notifications are blocked in your browser settings.</p>;
  return (
    <p>
      <button type="button" onClick={onAsk}>
        Enable notifications
      </button>{' '}
      A local browser notification shows the count of new proposals and findings; nothing is sent anywhere.
    </p>
  );
}

export function Inbox() {
  const { whoami } = useAuth();
  const data = useInbox();
  const [permission, setPermission] = useState<NotifyPermission>(notifyPermission);
  const { now } = data;

  const waiting = useMemo(
    () => (data.proposals.status === 'ready' ? waitingProposals(data.proposals.value.items, data.expirySeconds, now) : null),
    [data.proposals, data.expirySeconds, now],
  );
  const recent = useMemo(() => (data.proposals.status === 'ready' ? recentHighRisk(data.proposals.value.items, now) : null), [data.proposals, now]);
  const groups = useMemo(
    () => (data.triggerSessions.status === 'ready' ? newFindings(data.triggerSessions.value.items, data.scheduled, now) : null),
    [data.triggerSessions, data.scheduled, now],
  );

  const waitingKeys = useMemo(() => waiting?.map((r) => `${r.view.proposal.metadata.uid}/${r.name}`) ?? null, [waiting]);
  const findingKeys = useMemo(
    () => groups?.flatMap((g) => g.sessions.map((s) => `${s.id}/${s.lastRun?.id ?? ''}`)) ?? null,
    [groups],
  );
  useNewItemNotifications(waitingKeys, findingKeys, permission === 'granted');

  const count = (waiting?.length ?? 0) + (groups ? findingCount(groups) : 0);
  useEffect(() => {
    document.title = inboxTitle(count);
  }, [count]);

  const proposalsPartial = data.proposals.status === 'ready' && data.proposals.value.partial;

  return (
    <div className="view">
      <h1>Inbox</h1>
      <SystemBanner />
      <NotificationsControl
        permission={permission}
        onAsk={() => void requestNotifyPermission().then(setPermission)}
      />

      <Section
        id="waiting"
        title="Proposals waiting for you"
        what="proposals"
        load={data.proposals}
        aside={() => <HighRiskCount n={waiting?.filter((r) => r.highRisk).length ?? 0} label="High-risk proposals waiting" partial={proposalsPartial} />}
      >
        {() => <WaitingList rows={waiting ?? []} now={now} />}
      </Section>

      <Section id="findings" title="New findings" what="sessions" load={data.triggerSessions}>
        {() => (
          <>
            <p>Findings from the last 24 hours.</p>
            <FindingsList groups={groups ?? []} />
          </>
        )}
      </Section>

      <Section id="mine" title="Your sessions" what="sessions" load={data.mine}>
        {(s) => <SessionItems sessions={mySessions(s.items, whoami?.username ?? '')} empty="You have not started any sessions." />}
      </Section>

      <Section
        id="highrisk"
        title="High-risk proposals, last 24 hours"
        what="proposals"
        load={data.proposals}
        aside={() => <HighRiskCount n={recent?.length ?? 0} label="High-risk proposals in the last 24 hours" partial={proposalsPartial} />}
      >
        {() => <HighRiskList rows={recent ?? []} now={now} />}
      </Section>

      <Section id="stopped" title="Stopped runs" what="sessions" load={data.all}>
        {(s) => <SessionItems sessions={stoppedRuns(s.items, now)} empty="No runs were stopped in the last 24 hours." stopped />}
      </Section>
    </div>
  );
}
