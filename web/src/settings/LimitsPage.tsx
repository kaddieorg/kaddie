/* Settings, Limits: what bounds agent runs and storage, and the button that asks for one to change. The page writes
   nothing. */
import { PermissionError } from '../api/errors';
import { Text } from '../components/Text';
import { markOf, markWords, type Mark } from '../data/ownership';
import { useFeedActions } from '../feed/actions';
import { useData } from '../services';
import { focusBox } from '../sessions/Composer';
import { Failure, failureText, Stale } from '../sessions/parts';
import { useResource, type ReadView } from '../state/resource';
import { ChangeDeck } from './ChangeDeck';
import { LIMIT_GROUPS, LIMIT_IN_GIT, limitAsk, limitText, valueAt, type Limit, type LimitGroup, type LimitSource, type LimitValue } from './limits';
import { PageHeader, useReadAgainWhenApplied } from './parts';

/** One place limits are read from. */
interface Numbers {
  of: ReadView<unknown>;
  what: string;
  /** What to say when the object is not there. */
  absent: string;
  value: (limit: Limit) => LimitValue;
  /** Who deploys the object from git. */
  mark: Mark | null;
  /** Drawn in place of the value alone, as "37 of 1,000". */
  text?: (limit: Limit) => string;
}

export function LimitsPage() {
  const data = useData();
  const sessions = useResource(data.systemConfig('kaddie-sessions'));
  const agent = useResource(data.systemConfig('kaddie-agent'));
  const quota = useResource(data.proposalQuota);
  const expiry = useResource(data.config).value?.proposalExpirySeconds;
  useReadAgainWhenApplied('limits', () => {
    void sessions.refresh();
    void agent.refresh();
    void quota.refresh();
  });

  const configMap = (of: typeof sessions, name: string): Numbers => ({
    of,
    what: `the limits in ${name}`,
    absent: `There is no ConfigMap ${name} in kaddie-system, so its limits can’t be shown.`,
    value: (limit) => (of.value ? valueAt(of.value.values, limit.path) : null),
    mark: of.value?.mark ?? null,
  });
  const count = (key: 'hard' | 'used'): number | null => {
    const n = quota.value?.status?.[key]?.['count/sreproposals.kaddie.org'];
    return n === undefined ? null : Number(n);
  };
  const sources: Record<LimitSource, Numbers> = {
    'kaddie-sessions': configMap(sessions, 'kaddie-sessions'),
    'kaddie-agent': configMap(agent, 'kaddie-agent'),
    quota: {
      of: quota,
      what: 'how many changes are kept',
      absent: 'There is no ResourceQuota kaddie-proposals in kaddie-system, so there is no count to show.',
      value: () => count('hard'),
      mark: quota.value ? markOf(quota.value, { group: '', kind: 'ResourceQuota' }) : null,
      text: (limit) => `${count('used')?.toLocaleString('en-US') ?? '0'} of ${limitText(limit, count('hard'))}`,
    },
  };
  const mark = Object.values(sources).find((s) => s.mark)?.mark;
  /* kaddie-ui reads the expiry itself and tells every signed-in person, so it shows without the ConfigMap. */
  const unread = !sessions.value && (!!sessions.error || sessions.value === null);
  const fallback = (limit: Limit): LimitValue | undefined => (limit.key === 'expiry' && unread ? expiry : undefined);

  /* Refused both ConfigMaps, as an operator is today: that is said once, and a section left with nothing is not drawn. */
  const refused = !sessions.value && !agent.value && sessions.error instanceof PermissionError && agent.error instanceof PermissionError ? sessions.error : null;

  return (
    <>
      <PageHeader title="Limits">Bounds agent runs and storage needs. Ask Kaddie, and it drafts the change for you to {mark ? 'send to a pull request' : 'apply'}.</PageHeader>
      <ChangeDeck page="limits" />
      {refused && <p className="soft">{failureText(refused, '')}</p>}
      {LIMIT_GROUPS.map((group) => (
        <Group key={group.name} group={group} sources={sources} fallback={fallback} refused={!!refused} />
      ))}
      {mark ? (
        <p className="soft">
          Kaddie’s chart is deployed from git by <Text value={markWords(mark)} />. A change here is a pull request to the chart’s values. It takes effect when it is merged and synced,
          and restarts the part of Kaddie that reads the limit.
        </p>
      ) : (
        <p className="soft">
          A change here restarts the part of Kaddie that reads the limit. The next <code>helm upgrade</code> puts back the value from your chart’s values, so change it there too if
          it should last.
        </p>
      )}
    </>
  );
}

interface GroupProps {
  group: LimitGroup;
  sources: Record<LimitSource, Numbers>;
  fallback: (limit: Limit) => LimitValue | undefined;
  /** The page has already said why the ConfigMaps gave nothing. */
  refused: boolean;
}

function Group({ group, sources, fallback, refused }: GroupProps) {
  const rows = group.limits.filter((l) => !!sources[l.source].of.value || fallback(l) !== undefined);
  if (refused && !rows.length && group.limits.every((l) => l.source !== 'quota')) return null;
  return (
    <section aria-label={group.name}>
      <h2>{group.name}</h2>
      <p className="lead">{group.sub}</p>
      {rows.length > 0 && (
        <ul className="rows limits">
          {rows.map((limit) => {
            const from = sources[limit.source];
            const value = fallback(limit) ?? from.value(limit);
            return <Row key={limit.key} limit={limit} value={value} text={from.text?.(limit) ?? limitText(limit, value)} inGit={!!from.mark} />;
          })}
        </ul>
      )}
      {[...new Set(group.limits.map((l) => l.source))].map((source) => (
        <Missing
          key={source}
          from={sources[source]}
          rows={group.limits.filter((l) => l.source === source && !rows.includes(l)).length}
          // Why a read gave nothing is said once, in the first section that needs it, with its one Retry.
          says={!(refused && source !== 'quota') && LIMIT_GROUPS.find((g) => g.limits.some((l) => l.source === source)) === group}
        />
      ))}
    </section>
  );
}

function Row({ limit, value, text, inGit }: { limit: Limit; value: LimitValue; text: string; inGit: boolean }) {
  const { compose } = useFeedActions();
  const ask = () => {
    const request = limitAsk(limit, value);
    if (!inGit) return compose(request);
    compose(request + LIMIT_IN_GIT);
    // The new value is typed before the last sentence.
    requestAnimationFrame(() => focusBox('ask', request.length));
  };
  return (
    <li>
      <span className="it">
        <b>{limit.label}</b>
        {limit.sub && <span className="meta">{limit.sub}</span>}
      </span>
      <span className="num">
        <Text value={text} />
      </span>
      <button type="button" className="btn small" data-do={`limit:${limit.key}`} aria-label={`Change: ${limit.label}`} onClick={ask}>
        Change
      </button>
    </li>
  );
}

/** What stands where a source's numbers would: still being read, refused, not there or failed. */
function Missing({ from, rows, says }: { from: Numbers; rows: number; says: boolean }) {
  const { of } = from;
  const retry = () => void of.refresh();
  if (of.value === undefined && !of.error) {
    return (
      <>
        {of.loading && (
          <div className="holds" aria-hidden="true">
            {Array.from({ length: rows }, (_, i) => (
              <div key={i} className="hold" />
            ))}
          </div>
        )}
        {says && of.slow && <p className="soft">Still reading {from.what}…</p>}
      </>
    );
  }
  if (!says) return null;
  if (of.value === null) return <p className="soft">{from.absent}</p>;
  if (of.value !== undefined) return of.error && of.readAt !== null ? <Stale readAt={of.readAt} retry={retry} /> : null;
  if (of.error instanceof PermissionError) return <p className="soft">{failureText(of.error, '')}</p>;
  return of.error ? <Failure error={of.error} what={from.what} retry={retry} /> : null;
}
