/* Settings, Read access: every kind the cluster serves, whether Kaddie can read it, and the button that asks for
   that to change. The page writes nothing. */
import { useMemo } from 'react';

import { useAccess } from '../api/access';
import { PermissionError } from '../api/errors';
import type { AccessCheck } from '../api/k8s';
import { DocsLink } from '../components/AppLink';
import { Text } from '../components/Text';
import type { Discovery, ReadRole } from '../data';
import { markWords, type Mark } from '../data/ownership';
import { useFeedActions } from '../feed/actions';
import { useData, useServices } from '../services';
import { isOpenChange } from '../sessions/change';
import { Btn, failureText } from '../sessions/parts';
import { useResource, type ReadView } from '../state/resource';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { ChangeDeck } from './ChangeDeck';
import { CAN_ROLE, Gate, PageHeader, Read, useReadAgainWhenApplied } from './parts';
import { byGroup, filterKinds, kindKey, kindRows, scopeAsk, type KindRow, type ScopeTab } from './scope';

/** What the person has set on the page. It is kept while they look at another Settings page. */
export interface ScopeView {
  query: string;
  tab: ScopeTab;
  /** The groups folded away, by name. */
  shut: readonly string[];
}

export const SCOPE_VIEW: ScopeView = { query: '', tab: 'all', shut: [] };

/** What sending a change to a pull request writes. */
const CAN_SEND: AccessCheck = { verb: 'update', group: 'kaddie.org', resource: 'sreproposals', subresource: 'status', namespace: 'kaddie-system' };

export interface ScopePageProps {
  view: ScopeView;
  onView: (view: ScopeView) => void;
}

/** The two reads the rows need, as one. */
function both(types: ReadView<Discovery>, role: ReadView<ReadRole | null>): ReadView<{ types: Discovery; role: ReadRole | null }> {
  const value = types.value !== undefined && role.value !== undefined ? { types: types.value, role: role.value } : undefined;
  return {
    value,
    error: types.error ?? role.error,
    readAt: value ? Math.min(types.readAt ?? 0, role.readAt ?? 0) : null,
    waitingSince: null,
    loading: types.loading || role.loading,
    slow: types.slow || role.slow,
    refresh: () => Promise.all([types.refresh(), role.refresh()]).then(() => undefined),
  };
}

export function ScopePage({ view, onView }: ScopePageProps) {
  const data = useData();
  const types = useResource(data.apiTypes);
  const role = useResource(data.readRole);
  const proposals = useResource(data.proposals).value;
  const expiry = useResource(data.config).value?.proposalExpirySeconds ?? 0;
  const mark = role.value?.mark ?? null;
  const access = useAccess(mark ? CAN_SEND : CAN_ROLE);
  useReadAgainWhenApplied('scope', () => void role.refresh());

  const rows = useMemo(
    () => (types.value && role.value ? kindRows(types.value.types, role.value.rules, (proposals ?? []).filter((v) => isOpenChange(v.proposal, expiry, Date.now()))) : null),
    [types.value, role.value, proposals, expiry],
  );
  const can = rows?.filter((r) => r.read).length ?? 0;
  const counted = (n: number) => (rows ? ` ${n}` : '');
  const tabs: [ScopeTab, string][] = [
    ['all', `All${counted(rows?.length ?? 0)}`],
    ['yes', `Can read${counted(can)}`],
    ['no', `Can’t read${counted((rows?.length ?? 0) - can)}`],
  ];
  // A viewer who may not read the role, or a cluster without it, gets one line in place of the list and its filters.
  const refused = role.value === undefined && role.error instanceof PermissionError ? failureText(role.error, '') : null;
  const instead = role.value === null ? 'There is no ClusterRole kaddie-agent-read, so there is no read access to show.' : refused;

  return (
    <>
      <PageHeader title="Read access">The kinds of object Kaddie can read, in every namespace.</PageHeader>
      {mark && (
        <p className="soft">
          The role kaddie-agent-read is deployed from git by <Text value={markWords(mark)} />. A change of access is a pull request to the chart’s values.
        </p>
      )}
      <ChangeDeck page="scope" />
      {instead ? (
        <p className="soft">{instead}</p>
      ) : (
        <>
          <div className="filters">
            <label className="vh" htmlFor="scopeq">
              Filter kinds
            </label>
            {/* Typing opens every group, so that a match is never hidden. */}
            <input id="scopeq" className="inp" value={view.query} placeholder="Filter kinds" autoComplete="off" onChange={(e) => onView({ ...view, query: e.target.value, shut: [] })} />
            <div className="seg" role="group" aria-label="Show">
              {tabs.map(([tab, label]) => (
                <button key={tab} type="button" data-do={`scopef:${tab}`} aria-pressed={view.tab === tab} onClick={() => onView({ ...view, tab })}>
                  {label}
                </button>
              ))}
            </div>
          </div>
          <Read of={both(types, role)} what="the kinds and Kaddie’s read access" rows={8}>
            {({ types: found }) => (
              <>
                {rows && <Kinds rows={rows} mark={mark} view={view} onView={onView} />}
                {found.failed.length > 0 && <Unread groups={found.failed} retry={() => void types.refresh()} />}
              </>
            )}
          </Read>
          <Gate
            access={access}
            what={mark ? 'send a change of access to a pull request (update sreproposals/status)' : 'apply a change to this role (update the ClusterRole kaddie-agent-read)'}
          />
          <p className="soft">
            {mark
              ? 'Kaddie drafts the change and you send it to a pull request, in the session the button opens. The access changes when it is merged and synced.'
              : 'Kaddie drafts the change and you apply it, in the session the button opens. When a session needs a kind it can’t read, Kaddie drafts the request by itself, and it shows up at the top of this page and in the Feed.'}
          </p>
        </>
      )}
    </>
  );
}

function Unread({ groups, retry }: { groups: readonly string[]; retry: () => void }) {
  return (
    <div className="failure">
      <p>
        <Text value={`Couldn’t read the kinds of ${groups.join(', ')}, so they are not listed.`} />
      </p>
      <Btn act="retry" onClick={retry}>
        Retry
      </Btn>
    </div>
  );
}

function Kinds({ rows, mark, view, onView }: { rows: readonly KindRow[]; mark: Mark | null } & ScopePageProps) {
  const groups = byGroup(filterKinds(rows, view.query, view.tab));
  if (!groups.length) {
    if (view.query.trim()) {
      return (
        <p className="none">
          No kind matches “<Text value={view.query} />”. Clear the filter to see them all.
        </p>
      );
    }
    return <p className="none">{view.tab === 'yes' ? 'Kaddie can’t read any kind.' : 'Kaddie can read every kind.'}</p>;
  }
  const fold = (name: string) => onView({ ...view, shut: view.shut.includes(name) ? view.shut.filter((g) => g !== name) : [...view.shut, name] });
  return (
    <div className="kgroups">
      {groups.map((group) => {
        const shut = view.shut.includes(group.name);
        return (
          <section key={group.name} className="kgroup">
            {/* An h3 for its look. It comes straight under the page's title, so it is read as the next level. */}
            <h3 aria-level={2}>
              <button type="button" className="ghead" data-do={`kgroup:${group.name}`} aria-expanded={!shut} onClick={() => fold(group.name)}>
                <Icon name="down" className="chev" />
                <code>
                  <Text value={group.name} />
                </code>
                <span>{plural(group.rows.length, 'kind')}</span>
              </button>
            </h3>
            {!shut && (
              <ul className="rows kinds">
                {group.rows.map((r) => (
                  <Row key={kindKey(r.group, r.resource)} row={r} mark={mark} />
                ))}
              </ul>
            )}
          </section>
        );
      })}
    </div>
  );
}

function Row({ row, mark }: { row: KindRow; mark: Mark | null }) {
  const { ui } = useServices();
  const { compose, showChange } = useFeedActions();
  const verb = row.read ? 'change' : 'grant';
  return (
    <li>
      <span className="it">
        <b>
          <Text value={row.kind} />
        </b>
        <span className="meta">
          <code>
            <Text value={row.resource} />
          </code>
        </span>
        {row.byHand && (
          <span className="hand">
            {`Kaddie can’t ${verb} this. To ${verb} it yourself, `}
            <DocsLink onClick={() => say(ui, 'The docs page for this isn’t written yet.')}>see the docs</DocsLink>.
          </span>
        )}
      </span>
      <span className={`reads ${row.read ? 'yes' : 'no'}`}>
        <Icon name={row.read ? 'check' : 'close'} />
        {row.read ? 'Can read' : 'Can’t read'}
      </span>
      <span className="act">
        {row.byHand ? null : row.request ? (
          <button type="button" className="btn pri small" data-do={`prop:${row.request.name}`} onClick={() => showChange(row.request!.sessionId, row.request!.name)}>
            Review change
          </button>
        ) : (
          <button type="button" className="btn small" data-do={`scopeask:${kindKey(row.group, row.resource)}`} onClick={() => compose(scopeAsk(row, mark))}>
            {row.read ? 'Remove access' : 'Grant access'}
          </button>
        )}
      </span>
    </li>
  );
}
