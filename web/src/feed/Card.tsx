/* One Feed card: the colour strip, the headline, what it says on the left and the facts on the right, where it came
   from and what can be done. */
import { useId, useMemo, useState, type MouseEvent, type ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';

import { arr } from '../api/decode';
import type { Refusal, RepositoryRequest } from '../api/exec';
import type { LiveProposal, PRStatus } from '../api/k8s';
import { HostLink } from '../components/AppLink';
import { Text } from '../components/Text/Text';
import { routes } from '../routes';
import { useData, useExecApi, useServices } from '../services';
import { changeBlock, gitEdits, type OpenBlock } from '../sessions/change';
import { AccessTable, ChangeTable, Warned, type Folds } from '../sessions/ChangeTable';
import { dismissChange } from '../sessions/dismiss';
import { changeRequest, type LiveRead } from '../sessions/fields';
import { GitEdits } from '../sessions/GitEdits';
import { Btn, ObjectName } from '../sessions/parts';
import { pullRequestLink } from '../sessions/prLink';
import { CannotAct, refusesDismiss } from '../sessions/serverStates';
import { when } from '../sessions/time';
import { useLiveObjects, useMe } from '../sessions/useChange';
import { renderCommand } from '../settings/repositories';
import { useResource } from '../state/resource';
import { useStore } from '../state/store';
import { isNarrow } from '../state/ui';
import { Icon } from '../ui/Icon';
import type { FeedActions } from './actions';
import { canDismiss, faceOf, type ChangeItem, type FeedItem, type Signal } from './feed';
import type { Feed } from './useFeed';
import { brokenLine, lookedLine, pushFailedLine, times } from './words';

/** The id of a card's element: how the card pinned above a conversation finds it again. */
export const cardId = (key: string): string => `fi-${key.replace(/[/:]/g, '-')}`;

export interface CardProps {
  item: FeedItem;
  feed: Feed;
  actions: FeedActions;
  /** This card is picked: what it names is ringed on the Cluster page. */
  picked: boolean;
  /** This card was just asked for: it is lit once. */
  lit: boolean;
  /** The Cluster page is the page in front. */
  onCluster: boolean;
  /** The id of the Feed's line saying the person may not dismiss changes, when they may not. */
  cant: string | null;
}

export function Card(props: CardProps) {
  const { item } = props;
  if (item.kind === 'warning') return <WarningCard {...props} item={item} />;
  if (item.kind === 'broken') return <BrokenCard {...props} item={item} />;
  return item.stage === null ? <ChangeCard {...props} item={item} /> : <GitCard {...props} item={item} />;
}

/* ---------- The frame every card shares ---------- */

function Frame({ item, feed, actions, picked, lit, onCluster, left, right, origin, foot }: CardProps & { left: ReactNode; right?: ReactNode; origin: ReactNode; foot: ReactNode }) {
  const navigate = useNavigate();
  const { ui } = useServices();
  const face = faceOf(item);
  // Only a card that names an object can be picked: a change that would only create things names none yet.
  const can = item.marks.length > 0;
  const on = can && picked;
  const ago = when(item.at, feed.now);

  // A click on the body of a card picks it, unless it selected some text. One on a control has already done its own work by now.
  const click = (e: MouseEvent) => {
    const control = (e.target as Element).closest('a,button,input,label');
    if (control) {
      if (!control.matches(':disabled')) actions.movePick(item);
      return;
    }
    if (can && window.getSelection()?.isCollapsed !== false) actions.pick(item.key);
  };

  const toCluster = () => {
    if (isNarrow()) ui.set((s) => ({ ...s, drawer: null }));
    navigate(routes.cluster({ ns: ui.get().ns }));
  };

  return (
    // The same is done from the keyboard with the button in the card's headline.
    <li className={`card ${face.tone}${can ? ' can' : ''}${on ? ' picked' : ''}${lit ? ' flash' : ''}`} id={cardId(item.key)} data-type={item.kind} data-key={item.key} onClick={click}>
      <div className="strip">
        <Icon name={face.icon} />
        <b>{face.label}</b>
        <time dateTime={new Date(item.at).toISOString()}>{item.kind === 'broken' ? `Edited ${ago.toLowerCase()}` : ago}</time>
      </div>
      {on && (
        <p className="marked">
          <Icon name="map" />
          <span>Ringed on the Cluster page</span>
          {!onCluster && (
            <button type="button" data-do="go:cluster" onClick={toCluster}>
              Open the Cluster page
            </button>
          )}
          <button type="button" data-do={`sel:${item.key}`} onClick={() => actions.pick(item.key)}>
            Clear
          </button>
        </p>
      )}
      <div className="cbody">
        <div className="cleft">
          <h3>
            {can ? (
              <button
                type="button"
                className="hl"
                data-do={`sel:${item.key}`}
                aria-pressed={on}
                title={on ? 'Stop marking this on the Cluster page' : 'Mark what this names on the Cluster page'}
                onClick={() => actions.pick(item.key)}
              >
                <Text value={item.head} />
              </button>
            ) : (
              <Text value={item.head} />
            )}
          </h3>
          {left}
        </div>
        {right && <div className="cright">{right}</div>}
      </div>
      <div className="cfoot">
        <p>{origin}</p>
        {foot}
      </div>
    </li>
  );
}

function TriggerLink({ name, actions }: { name: string; actions: FeedActions }) {
  return (
    <button type="button" className="obj" data-do={`opentrig:${name}`} aria-label={`Open the trigger ${name}`} onClick={() => actions.openTrigger(name)}>
      <Text value={name} />
    </button>
  );
}

/* ---------- A change ---------- */

/** Rows the person has opened or closed on cards. Kept while the page is open, so a visit to Ask Kaddie does not close them. */
function useCardFolds(): Folds {
  const { feed } = useServices();
  const folds = useStore(feed.ui, (s) => s.folds);
  return {
    get: (key) => folds.get(key),
    set: (keys, open) => feed.ui.set((s) => ({ ...s, folds: new Map([...s.folds, ...keys.map((k) => [k, open] as const)]) })),
  };
}

interface Dismissing {
  send: (label: OpenBlock['dismissLabel']) => Promise<void>;
  writing: boolean;
  refused: readonly Refusal[];
  failure: string | null;
}

function useDismiss({ item, actions }: { item: ChangeItem; actions: FeedActions }): Dismissing {
  const data = useData();
  const exec = useExecApi();
  const { ui } = useServices();
  const [writing, setWriting] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const [refused, setRefused] = useState<readonly Refusal[]>([]);

  const send = async (label: OpenBlock['dismissLabel']) => {
    const uid = item.view.proposal.metadata.uid;
    if (!uid) return;
    setWriting(true);
    setFailure(null);
    setRefused([]);
    const done = await dismissChange({ exec, ui, name: item.name, uid, headline: item.head, label });
    if (done.kind === 'refused') setRefused(done.refusals);
    if (done.kind === 'failed') setFailure(done.message);
    if (done.kind === 'done' || (done.kind === 'failed' && done.gone)) actions.dropPick(item.key);
    if (done.kind !== 'failed' || done.gone) await data.proposals.refresh();
    setWriting(false);
  };
  return { send, writing, refused, failure };
}

function ChangeFoot({ item, actions, dismissing, first, children }: { item: ChangeItem; actions: FeedActions; dismissing: Dismissing; first?: ReactNode; children?: ReactNode }) {
  const { refused, failure } = dismissing;
  const redo = item.kind === 'failed';
  const words = { review: 'Review change', access: 'Review request', repo: 'Review request', pr: 'Open change', failed: 'Open change' }[item.kind];
  return (
    <>
      {refused.length > 0 && <CannotAct refusals={refused} />}
      <div className="acts">
        {redo && (
          <Btn act={`redo:${item.name}`} pri onClick={() => actions.redo(item)}>
            Ask Kaddie for a new change
          </Btn>
        )}
        {first}
        <Btn act={`prop:${item.name}`} pri={!redo && item.kind !== 'pr'} onClick={() => actions.review(item)}>
          {words}
        </Btn>
        {children}
      </div>
      {failure && (
        <p className="sendfail" role="alert">
          <Text value={failure} />
        </p>
      )}
    </>
  );
}

function Justification({ text }: { text: string }) {
  return text ? (
    <p className="words">
      <Text value={text} />
    </p>
  ) : null;
}

function Risk({ text }: { text: string | null }) {
  return text ? (
    <p className="risk">
      <Icon name="bad" />
      <span>
        <b>High risk.</b>{' '}
        <Text value={text} />
      </span>
    </p>
  ) : null;
}

function Covered({ warned, now, actions }: { warned: Signal | null; now: number; actions: FeedActions }) {
  if (!warned) return null;
  return (
    <Warned>
      {warned.source === 'shadow' ? (
        <>
          The trigger <TriggerLink name={warned.trigger} actions={actions} /> matched
        </>
      ) : (
        <>
          Kubernetes reported{' '}
          <b>
            <Text value={warned.reason} />
          </b>
        </>
      )}{' '}
      {times(warned.count)}, last {when(warned.last, now).toLowerCase()}
    </Warned>
  );
}

function ChangeCard(props: CardProps & { item: ChangeItem }) {
  const { item, feed, actions } = props;
  const me = useMe();
  const folds = useCardFolds();
  const dismissing = useDismiss(props);

  const p = item.view.proposal;
  const requests = arr(p.spec.api?.requests).map(changeRequest);
  const { live } = useLiveObjects(item.name, p.metadata.resourceVersion ?? '', requests, item.kind !== 'failed');
  // The Feed asks for no dry run: the conversation that drafted the change does, when it is reviewed.
  const block = changeBlock({ name: item.name, view: item.view, preview: null, ran: null, live, kindOf: feed.kindOf, siblings: feed.siblings, me, expirySeconds: feed.expirySeconds, now: feed.now });
  if (block.state !== 'open' && block.state !== 'closed') return null;

  const { repository } = item.view;
  return (
    <Frame
      {...props}
      left={
        <>
          {block.state === 'closed' && <p className="by">{block.by}</p>}
          <Justification text={block.justification} />
          <Covered warned={item.warned} now={feed.now} actions={actions} />
          {block.state === 'open' && <Risk text={block.risk} />}
        </>
      }
      right={block.access ? <AccessTable access={block.access} /> : repository ? <RepositoryTable request={repository} /> : <ChangeTable block={block} folds={folds} cut />}
      origin={<OriginLine item={item} actions={actions} />}
      foot={
        <ChangeFoot item={item} actions={actions} dismissing={dismissing}>
          {block.state === 'open' && (
            <Btn
              act={`dismiss:${item.name}`}
              quiet
              busy={dismissing.writing}
              disabled={refusesDismiss(dismissing.refused) || props.cant !== null}
              why={props.cant ?? undefined}
              onClick={() => void dismissing.send(block.dismissLabel)}
            >
              {block.dismissLabel}
            </Btn>
          )}
        </ChangeFoot>
      }
    />
  );
}

/** What a repository request asks for, in place of its patch. */
function RepositoryTable({ request }: { request: RepositoryRequest }) {
  const { name, deployPaths } = request;
  const paths = deployPaths.length ? (
    <ul className="dpaths">
      {deployPaths.map((d) => {
        const command = renderCommand(d);
        return (
          <li key={d.name}>
            <b>
              <Code value={d.name} />
            </b>
            <span className="soft">
              Folder <Code value={d.path} />
              {d.namespace && (
                <>
                  , namespace <Code value={d.namespace} />
                </>
              )}
            </span>
            {command ? (
              <code className="cmd">
                <Text value={command} />
              </code>
            ) : (
              <span className="soft">Plain YAML files, read as they are</span>
            )}
          </li>
        );
      })}
    </ul>
  ) : request.action === 'Add' ? (
    'None yet'
  ) : (
    'None'
  );
  return (
    <Rows
      rows={[
        ['Name', <Code key="n" value={name} />],
        ...(request.action === 'Add'
          ? ([
              ['Address', <Code key="a" value={request.url} />],
              ['Target branch', <Code key="b" value={request.targetBranch} />],
            ] satisfies Row[])
          : []),
        ['Deploy paths', paths],
      ]}
    />
  );
}

/* ---------- A change that goes through a pull request ---------- */

const LOADING = (): LiveRead => ({ state: 'loading' });

function GitCard(props: CardProps & { item: ChangeItem }) {
  const { item, feed, actions } = props;
  const me = useMe();
  const folds = useCardFolds();
  const dismissing = useDismiss(props);
  const pausedId = useId();

  const p = item.view.proposal;
  const { repository: repositoryName = '', edits: rawEdits } = p.spec.git ?? {};
  const run = useResource(useData().runState);
  const repository = run.value?.repositories.find((r) => r.name === repositoryName);
  const pr = p.status?.pr ?? {};
  const link = pullRequestLink(pr.url, repository?.url);
  const edits = useMemo(() => gitEdits(rawEdits), [rawEdits]);
  const blockOf = (live: (index: number) => LiveRead) =>
    changeBlock({ name: item.name, view: item.view, preview: null, ran: null, live, kindOf: feed.kindOf, siblings: feed.siblings, me, expirySeconds: feed.expirySeconds, now: feed.now });

  // A render holds up to 200 requests, so only the objects of the open rows are read.
  const rendered = arr(p.status?.render?.requests).map(changeRequest);
  const closed = blockOf(LOADING);
  const open = item.kind === 'review' && 'requests' in closed ? closed.requests.filter((r) => folds.get(`req:${item.name}:${r.index}`) ?? r.startsOpen).map((r) => r.index) : [];
  const { live } = useLiveObjects(
    item.name,
    p.metadata.resourceVersion ?? '',
    open.flatMap((i) => rendered[i] ?? []),
    item.kind === 'review',
  );
  const block = blockOf((index) => (open.includes(index) ? live(open.indexOf(index)) : LOADING()));
  if (block.state !== 'git') return null;

  const paused = run.value?.mode === 'ExecutionPaused';
  const { readType } = item.view;
  const branch = repository?.targetBranch;
  return (
    <Frame
      {...props}
      left={
        <>
          {item.kind === 'failed' && <NotOpened proposal={p} paths={edits.map((e) => e.path)} />}
          <Justification text={block.justification} />
          <Covered warned={item.warned} now={feed.now} actions={actions} />
          <Risk text={block.risk} />
          {item.kind === 'pr' && paused && <Warned>Changes are paused. Kaddie marks this pull request as failing until someone resumes.</Warned>}
        </>
      }
      right={
        item.kind === 'pr' ? (
          <>
            <PullRequestTable pr={pr} repository={repositoryName} branch={branch} />
            {pr.url && link === null && (run.value || run.error) && <Warned>This address isn’t on the host of the registered repository, so it isn’t a link.</Warned>}
          </>
        ) : (
          <>
            <p className="by">
              Pull request to <Code value={repositoryName} />
              {branch && (
                <>
                  , into <Code value={branch} />
                </>
              )}
            </p>
            {readType ? (
              <AccessTable access={{ resource: readType.resource, allows: 'get, list, watch', where: 'Every namespace' }} />
            ) : block.requests.length > 0 ? (
              <ChangeTable block={block} folds={folds} cut />
            ) : (
              <GitEdits name={item.name} edits={edits} folds={folds} cut />
            )}
          </>
        )
      }
      origin={<OriginLine item={item} actions={actions} />}
      foot={
        <ChangeFoot
          item={item}
          actions={actions}
          dismissing={dismissing}
          first={
            item.kind === 'pr' &&
            link && (
              <HostLink href={link} className="btn pri">
                View pull request
              </HostLink>
            )
          }
        >
          {canDismiss(item) && run.value?.mode !== 'Halted' && (
            <>
              <Btn
                act={`dismiss:${item.name}`}
                quiet
                busy={dismissing.writing}
                disabled={refusesDismiss(dismissing.refused) || props.cant !== null || paused}
                why={props.cant ?? (paused ? pausedId : undefined)}
                onClick={() => void dismissing.send('Dismiss')}
              >
                Dismiss
              </Btn>
              {paused && (
                <p className="soft" id={pausedId}>
                  Changes are paused, so this can’t be dismissed.
                </p>
              )}
            </>
          )}
        </ChangeFoot>
      }
    />
  );
}

/** Why no pull request was opened, and which check each edit failed. */
function NotOpened({ proposal, paths }: { proposal: LiveProposal; paths: readonly string[] }) {
  const { reason = '', details = [] } = proposal.status?.pushFailure ?? {};
  const lines = details.map(({ edit, check = '' }) => (edit === undefined ? check : `${paths[edit] ?? `edit ${edit + 1}`}: ${check}`));
  return (
    <>
      <p className="by">
        <Text value={pushFailedLine(reason)} />
      </p>
      {lines.length > 0 && (
        <pre>
          <Text value={lines.join('\n')} />
        </pre>
      )}
    </>
  );
}

function PullRequestTable({ pr, repository, branch }: { pr: PRStatus; repository: string; branch: string | undefined }) {
  const rows: Row[] = [];
  if (pr.number !== undefined) rows.push(['Pull request', `#${pr.number}`]);
  if (pr.url) rows.push(['Address', <Code key="u" value={pr.url} />]);
  rows.push(['Repository', <Code key="r" value={repository} />]);
  if (branch) rows.push(['Target branch', <Code key="t" value={branch} />]);
  if (pr.branch) rows.push(['Branch', <Code key="b" value={pr.branch} />]);
  return <Rows rows={rows} />;
}

function Code({ value }: { value: string }) {
  return (
    <code>
      <Text value={value} />
    </code>
  );
}

function OriginLine({ item, actions }: { item: ChangeItem; actions: FeedActions }) {
  const o = item.origin;
  if (o.from === 'reading') return null;
  if (o.from === 'unknown') return <>Started from a session you can’t open</>;
  if (o.from === 'trigger') {
    return (
      <>
        Started by the trigger <TriggerLink name={o.trigger} actions={actions} />
      </>
    );
  }
  return (
    <>
      <Text value={o.who} /> asked: “<Text value={o.title} />”
    </>
  );
}

/* ---------- A warning ---------- */

type Row = [string, ReactNode];

function Rows({ rows }: { rows: Row[] }) {
  return (
    <div className="req">
      <table>
        <tbody>
          {rows.map(([name, value]) => (
            <tr key={name}>
              <th scope="row">{name}</th>
              <td>{value}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function WarningCard(props: CardProps & { item: Extract<FeedItem, { kind: 'warning' }> }) {
  const { item, feed, actions } = props;
  const w = item.signal;
  const named = (
    <>
      <Text value={w.owner.kind} /> <ObjectName object={w.owner} />
    </>
  );
  const rows: Row[] =
    w.source === 'shadow'
      ? [
          ['Object', named],
          ['Trigger', <TriggerLink key="t" name={w.trigger} actions={actions} />],
          ['Count', times(w.count)],
        ]
      : [
          ['Owner', named],
          ...(w.about.name === w.owner.name
            ? []
            : ([
                [
                  'Seen on',
                  <>
                    <Text value={w.about.kind} />{' '}
                    <code>
                      <Text value={w.about.name} />
                    </code>
                  </>,
                ],
              ] as Row[])),
          [
            'Reason',
            <code key="r">
              <Text value={w.reason} />
            </code>,
          ],
          ['Count', times(w.count)],
          ['First seen', when(w.first, feed.now)],
        ];

  return (
    <Frame
      {...props}
      left={
        <>
          {w.source === 'shadow' ? (
            <p className="words">This trigger is in shadow mode, so it records matches and doesn’t start Kaddie by itself.</p>
          ) : (
            <pre>
              <Text value={w.message} />
            </pre>
          )}
          <p className="by">{lookedLine(item.looked, feed.now)}</p>
        </>
      }
      right={<Rows rows={rows} />}
      origin={
        w.source === 'shadow' ? (
          <>
            Spotted by the trigger <TriggerLink name={w.trigger} actions={actions} />
          </>
        ) : w.component ? (
          <>
            Reported by Kubernetes (<Text value={w.component} />)
          </>
        ) : (
          'Reported by Kubernetes'
        )
      }
      foot={
        <div className="acts">
          <Btn act={`askcard:${item.key}`} pri onClick={() => actions.ask(item)}>
            {item.looked?.completed ? 'Investigate again' : 'Investigate'}
          </Btn>
          {w.source === 'shadow' && (
            <Btn act={`opentrig:${w.trigger}`} onClick={() => actions.openTrigger(w.trigger)}>
              Open trigger
            </Btn>
          )}
        </div>
      }
    />
  );
}

/* ---------- A trigger that isn't working ---------- */

function BrokenCard(props: CardProps & { item: Extract<FeedItem, { kind: 'broken' }> }) {
  const { item, actions } = props;
  return (
    <Frame
      {...props}
      left={<p className="words">{brokenLine(item.reason)}</p>}
      right={
        <div className="req">
          <p className="reqhead">
            <b>What the check said</b>
          </p>
          <pre>
            <Text value={item.message} />
          </pre>
        </div>
      }
      origin="Reported by the trigger check"
      foot={
        <div className="acts">
          <Btn act={`opentrig:${item.trigger}`} pri onClick={() => actions.openTrigger(item.trigger)}>
            Fix trigger
          </Btn>
          <button type="button" className="btn icon" data-do={`askcard:${item.key}`} aria-label="Ask Kaddie about this" title="Ask Kaddie about this" onClick={() => actions.ask(item)}>
            <Icon name="chat" />
          </button>
        </div>
      }
    />
  );
}
