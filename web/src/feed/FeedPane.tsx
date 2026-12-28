/* The Feed tab of the drawer. The namespaces are the ones picked on the Cluster page; there is no second picker
   here. */
import { useLayoutEffect, useRef, useState, type MouseEvent } from 'react';
import { useLocation } from 'react-router-dom';

import { Text } from '../components/Text/Text';
import { useServices } from '../services';
import { NotAllowed, useMayAct } from '../sessions/mayAct';
import { Failure, Stale } from '../sessions/parts';
import { useNamespaces } from '../shell/useNamespaces';
import { placeOf } from '../shell/view';
import { useStore } from '../state/store';
import { isNarrow } from '../state/ui';
import { useFeedActions } from './actions';
import { Card, cardId } from './Card';
import { FEED_FILTERS, feedView, type FeedFilter, type FeedItem, type FeedView } from './feed';
import { useFeed } from './useFeed';

/** The words of a list: "a", "a and b", "a, b and c". */
const listed = (words: readonly string[]): string => (words.length < 2 ? (words[0] ?? '') : `${words.slice(0, -1).join(', ')} and ${words[words.length - 1]}`);

export function FeedPane() {
  const feed = useFeed();
  const { feed: memory, ui } = useServices();
  const actions = useFeedActions();
  const { ns: namespaces, setNs } = useNamespaces();
  const filter = useStore(memory.ui, (s) => s.filter);
  const pick = useStore(memory.ui, (s) => s.pick);
  const land = useStore(memory.ui, (s) => s.land);
  const onCluster = placeOf(useLocation().pathname).view === 'cluster';
  const view = feedView(feed.items, namespaces, filter, feed.now);
  const may = useMayAct();
  // Said once, above the cards, however many changes wait: each Dismiss points at it.
  const cant = may.denied && [...view.waiting, ...view.days.flatMap((d) => d.items)].some((i) => i.kind === 'review' || i.kind === 'access') ? may.whyId : null;

  const stream = useRef<HTMLDivElement>(null);
  // The Feed keeps its place while Ask Kaddie is in front. A new namespace choice starts at the top.
  useLayoutEffect(() => {
    const key = namespaces.join();
    if (memory.place.namespaces !== null && memory.place.namespaces !== key) memory.place.top = 0;
    memory.place.namespaces = key;
    if (stream.current) stream.current.scrollTop = memory.place.top;
  }, [namespaces, feed.draw, memory]);

  const [lit, setLit] = useState<string | null>(null);
  useLayoutEffect(() => {
    if (!land || !feed.draw) return;
    const card = document.getElementById(cardId(land));
    if (card && typeof card.scrollIntoView === 'function') card.scrollIntoView({ block: 'center' });
    setLit(land);
    memory.ui.set((s) => ({ ...s, land: null }));
  }, [land, feed.draw, memory]);

  // On a narrow screen the drawer lies over the page, so following an object's name has to get it out of the way.
  const follow = (e: MouseEvent) => {
    if (isNarrow() && (e.target as Element).closest('a.obj')) ui.set((s) => ({ ...s, drawer: null }));
  };

  const choose = (next: FeedFilter) => {
    memory.ui.set((s) => ({ ...s, filter: next }));
    memory.place.top = 0;
    if (stream.current) stream.current.scrollTop = 0;
  };

  const group = (title: string, items: readonly FeedItem[]) =>
    items.length > 0 && (
      <section key={title}>
        <h2>{title}</h2>
        <ul className="cards">
          {items.map((item) => (
            <Card key={item.key} item={item} feed={feed} actions={actions} picked={pick === item.key} lit={lit === item.key} onCluster={onCluster} cant={cant} />
          ))}
        </ul>
      </section>
    );

  return (
    <div className="feed">
      <header>
        <div className="tabs" role="group" aria-label="Show">
          {FEED_FILTERS.map((f) => (
            <button key={f.id} type="button" data-do={`filter:${f.id}`} aria-pressed={filter === f.id} onClick={() => choose(f.id)}>
              {f.label}
              <span>{feed.ready ? view.counts[f.id] : ''}</span>
            </button>
          ))}
        </div>
      </header>
      <div className="stream" id="stream" data-keep ref={stream} onScroll={(e) => (memory.place.top = e.currentTarget.scrollTop)} onClick={follow}>
        {view.scope && <Scope scope={view.scope} clear={() => setNs([])} />}
        {feed.failures.map((f) => (
          <Failure key={f.what} error={f.error} what={f.what} retry={f.retry} />
        ))}
        {feed.stale && <Stale readAt={feed.stale.readAt} retry={feed.stale.retry} />}
        {feed.slow.length > 0 && <p className="soft">Still reading {listed(feed.slow)}…</p>}
        {feed.loading && !feed.draw && (
          <ul className="cards" aria-hidden="true">
            <li className="hold" />
            <li className="hold" />
            <li className="hold" />
          </ul>
        )}
        {feed.draw && (
          <>
            {cant !== null && <NotAllowed id={cant} />}
            {group('Waiting for you', view.waiting)}
            {view.days.map((d) => group(d.day, d.items))}
            {feed.kubeAbsent && filter !== 'changes' && <p className="soft">Warnings from Kubernetes aren’t shown here: this version of Kaddie can’t collect them yet.</p>}
            {/* With a source missing, the page can't say that this is everything. */}
            {feed.ready && feed.failures.length === 0 && <p className="end">{view.end}</p>}
          </>
        )}
      </div>
    </div>
  );
}

function Scope({ scope, clear }: { scope: NonNullable<FeedView['scope']>; clear: () => void }) {
  return (
    <p className="scope">
      <span>
        Only{' '}
        {'count' in scope
          ? scope.count
          : scope.names.map((name, i) => (
              <span key={name}>
                {i > 0 && (i === scope.names.length - 1 ? ' and ' : ', ')}
                <code>
                  <Text value={name} />
                </code>
              </span>
            ))}
        {scope.nowhere && ', and what belongs to no namespace'}
      </span>
      <button type="button" data-do="nsclear" onClick={clear}>
        Show all namespaces
      </button>
    </p>
  );
}
