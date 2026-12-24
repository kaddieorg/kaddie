import type { SessionSummary, WireRecord } from '../../api/types';
import { CopyLink } from '../../components/CopyLink';
import { obj, str, num } from '../../components/records/decode';
import { Text } from '../../components/Text';
import { formatInt, formatTime } from '../../format';
import { routes } from '../../routes';
import { RecurrenceStrip } from '../recurrence/RecurrenceStrip';
import { latestInput } from './model';

export function ClusterWideNote({ clusterWide, namespaces }: { clusterWide: boolean; namespaces: string[] }) {
  if (clusterWide) {
    return (
      <p className="scope-note">
        <strong>Cluster-wide.</strong> The agent listed namespaced resources across all namespaces, or a read couldn&apos;t be tied to a
        namespace. To read this session you need <code>get</code> on <code>pods/log</code> cluster-wide, and in every namespace listed.
      </p>
    );
  }
  return (
    <p className="scope-note">
      {namespaces.length === 0
        ? 'The agent read no namespaced resources, so no pod-log permission is needed to read this session.'
        : 'To read this session you need get on pods/log in each namespace listed.'}
    </p>
  );
}

export function SessionHeader({ summary, records }: { summary: SessionSummary; records: readonly WireRecord[] }) {
  const input = latestInput(records, summary.lastInputSeq);
  const inputData = obj(input?.data);
  return (
    <header className="session-header">
      <h1>
        <Text value={summary.title || summary.id} />
      </h1>
      <p className="session-actions">
        <CopyLink to={routes.session(summary.id)} />
      </p>
      <dl className="facts">
        <dt>Session</dt>
        <dd>
          <Text value={summary.id} />
        </dd>
        <dt>Last activity</dt>
        <dd>
          <time dateTime={summary.lastActivityAt} title={summary.lastActivityAt}>
            {formatTime(summary.lastActivityAt)}
          </time>
        </dd>
        <dt>Started by</dt>
        <dd>
          <Text value={summary.requestedBy} /> (<Text value={summary.source} />)
          {summary.trigger ? (
            <>
              ; trigger <Text value={summary.trigger} />
              {summary.triggerInstance ? (
                <>
                  , instance <Text value={summary.triggerInstance} />
                </>
              ) : null}
              {summary.fire ? <>, fire {summary.fire}</> : null}
            </>
          ) : null}
        </dd>
        {input ? (
          <>
            <dt>Latest input</dt>
            <dd>
              {input.type === 'signal' ? 'signal' : 'message'} from <Text value={input.actor} /> at{' '}
              <time dateTime={input.ts} title={input.ts}>
                {formatTime(input.ts)}
              </time>
              {input.type === 'signal' && str(inputData.trigger) ? (
                <>
                  ; trigger <Text value={str(inputData.trigger)} />
                  {str(inputData.triggerInstance) ? (
                    <>
                      , instance <Text value={str(inputData.triggerInstance)} />
                    </>
                  ) : null}
                  {num(inputData.fire) > 0 ? <>, fire {num(inputData.fire)}</> : null}
                </>
              ) : null}
            </dd>
          </>
        ) : null}
        <dt>Participants</dt>
        <dd>
          {summary.participants.length > 0 ? <Text value={summary.participants.join(', ')} /> : 'none yet'}
        </dd>
        <dt>Namespaces touched</dt>
        <dd>
          {summary.namespaces.length > 0 ? <Text value={summary.namespaces.join(', ')} /> : 'none'}
          {summary.clusterWide ? <strong> · cluster-wide</strong> : null}
        </dd>
        <dt>Size</dt>
        <dd>
          {formatInt(summary.counts.records)} records, {formatInt(summary.counts.runs)} runs, {formatInt(summary.counts.proposals)} proposals
        </dd>
      </dl>
      <ClusterWideNote clusterWide={summary.clusterWide} namespaces={summary.namespaces} />
      <RecurrenceStrip summary={summary} records={records} />
    </header>
  );
}
