/* One Feed card: the colour strip, the headline, what it says on the left and the facts on the right, where it came
   from and what can be done. */
import { useState, type MouseEvent, type ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';

import { arr } from '../api/decode';
import type { Refusal } from '../api/exec';
import { Text } from '../components/Text/Text';
import { routes } from '../routes';
import { useData, useExecApi, useServices } from '../services';
import { changeBlock } from '../sessions/change';
import { AccessTable, ChangeTable, type Folds } from '../sessions/ChangeTable';
import { dismissChange } from '../sessions/dismiss';
import { changeRequest } from '../sessions/fields';
import { Btn, ObjectName } from '../sessions/parts';
import { CannotAct, refusesDismiss } from '../sessions/serverStates';
import { when } from '../sessions/time';
import { useLiveObjects, useMe } from '../sessions/useChange';
import { useStore } from '../state/store';
import { isNarrow } from '../state/ui';
import { Icon } from '../ui/Icon';
import type { FeedActions } from './actions';
import { faceOf, type ChangeItem, type FeedItem } from './feed';
import type { Feed } from './useFeed';
import { brokenLine, lookedLine, times } from './words';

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
  return <ChangeCard {...props} item={item} />;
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

function ChangeCard(props: CardProps & { item: ChangeItem }) {
  const { item, feed, actions } = props;
  const data = useData();
  const exec = useExecApi();
  const { ui } = useServices();
  const me = useMe();
  const folds = useCardFolds();
  const [writing, setWriting] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const [refused, setRefused] = useState<readonly Refusal[]>([]);

  const p = item.view.proposal;
  const open = item.kind !== 'failed';
  const requests = arr(p.spec.api?.requests).map(changeRequest);
  const { live } = useLiveObjects(item.name, p.metadata.resourceVersion ?? '', requests, open);
  // The Feed asks for no dry run: the conversation that drafted the change does, when it is reviewed.
  const block = changeBlock({ name: item.name, view: item.view, preview: null, ran: null, live, kindOf: feed.kindOf, siblings: feed.siblings, me, expirySeconds: feed.expirySeconds, now: feed.now });
  if (block.state !== 'open' && block.state !== 'closed') return null;

  const dismiss = async () => {
    const uid = p.metadata.uid;
    if (!uid || block.state !== 'open') return;
    setWriting(true);
    setFailure(null);
    setRefused([]);
    const done = await dismissChange({ exec, ui, name: item.name, uid, headline: item.head, label: block.dismissLabel });
    if (done.kind === 'refused') setRefused(done.refusals);
    if (done.kind === 'failed') setFailure(done.message);
    if (done.kind === 'done' || (done.kind === 'failed' && done.gone)) actions.dropPick(item.key);
    if (done.kind !== 'failed' || done.gone) await data.proposals.refresh();
    setWriting(false);
  };

  const warned = item.kind === 'failed' ? null : item.warned;
  return (
    <Frame
      {...props}
      left={
        <>
          {block.state === 'closed' && <p className="by">{block.by}</p>}
          {block.justification && (
            <p className="words">
              <Text value={block.justification} />
            </p>
          )}
          {warned && (
            <p className="kube">
              <Icon name="bad" />
              <span>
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
                {times(warned.count)}, last {when(warned.last, feed.now).toLowerCase()}
              </span>
            </p>
          )}
          {block.state === 'open' && block.risk && (
            <p className="risk">
              <Icon name="bad" />
              <span>
                <b>High risk.</b>{' '}
                <Text value={block.risk} />
              </span>
            </p>
          )}
        </>
      }
      right={block.access ? <AccessTable access={block.access} /> : <ChangeTable block={block} folds={folds} cut />}
      origin={<OriginLine item={item} actions={actions} />}
      foot={
        <>
          {refused.length > 0 && <CannotAct refusals={refused} />}
          <div className="acts">
            {!open && (
              <Btn act={`redo:${item.name}`} pri onClick={() => actions.redo(item)}>
                Ask Kaddie for a new change
              </Btn>
            )}
            <Btn act={`prop:${item.name}`} pri={open} onClick={() => actions.review(item)}>
              {item.kind === 'access' ? 'Review request' : open ? 'Review change' : 'Open change'}
            </Btn>
            {block.state === 'open' && (
              <Btn act={`dismiss:${item.name}`} quiet busy={writing} disabled={refusesDismiss(refused) || props.cant !== null} why={props.cant ?? undefined} onClick={() => void dismiss()}>
                {block.dismissLabel}
              </Btn>
            )}
          </div>
          {failure && (
            <p className="sendfail" role="alert">
              <Text value={failure} />
            </p>
          )}
        </>
      }
    />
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

function Rows({ rows }: { rows: [string, ReactNode][] }) {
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
  const rows: [string, ReactNode][] =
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
              ] as [string, ReactNode][])),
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
