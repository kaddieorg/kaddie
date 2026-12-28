/* What the Cluster page shows over its stage besides the cards: the placeholders and the progress line of the first
   read, a read that failed, a page with nothing on it, and a refresh that did not work. The column lines are the
   engine's (engine/notes.ts), which knows where the columns are. */
import { useEffect, useState } from 'react';

import { Text } from '../components/Text/Text';
import { Stale } from '../sessions/parts';
import { LOADING_DELAY_MS, SLOW_AFTER_MS, type ReadView } from '../state/resource';
import { COLUMNS } from './kinds';
import { emptyOf, progressLine, unread, type Empty } from './states';
import type { ClusterSnapshot, ClusterStore } from './store';
import type { KindId } from './types';
import { NOTHING_HERE, WORDS } from './words';

/** Placeholder rows drawn at most: more than fit a window. */
const ROWS = 8;
const TILES = [0, 1, 2];

/** How long the page has waited for its first layout: nothing to show, something to show, or slow. */
function useWait(waiting: boolean): 'new' | 'loading' | 'slow' {
  const [age, setAge] = useState<'new' | 'loading' | 'slow'>('new');
  useEffect(() => {
    if (!waiting) return setAge('new');
    const timers = [setTimeout(() => setAge('loading'), LOADING_DELAY_MS), setTimeout(() => setAge('slow'), SLOW_AFTER_MS)];
    return () => timers.forEach(clearTimeout);
  }, [waiting]);
  return age;
}

function FirstRead({ snapshot, picked, slow }: { snapshot: ClusterSnapshot | undefined; picked: readonly string[]; slow: boolean }) {
  const rows = picked.length ? picked : snapshot ? ['', ...snapshot.namespaces] : [];
  const line = progressLine(snapshot, slow);
  /* Said aloud once when it appears and once when it is slow, not at every page of a list. */
  const [said, setSaid] = useState('');
  useEffect(() => setSaid(progressLine(snapshot, slow)), [slow]); // eslint-disable-line react-hooks/exhaustive-deps
  return (
    <div className="skel">
      <div aria-hidden="true">
        <div className="sk-row sk-heads">
          <span />
          {COLUMNS.map((c) => (
            <span key={c.id} className={`clab g-${c.id}`}>
              <i />
              {c.label}
            </span>
          ))}
        </div>
        <div className="sk-rows">
          {rows.slice(0, ROWS).map((namespace) => (
            <div key={namespace} className="sk-row">
              <span className="sk-name">
                <Text value={namespace || WORDS.clusterWide} />
              </span>
              {COLUMNS.map((c) => (
                <span key={c.id} className="sk-cell">
                  {TILES.map((n) => (
                    <i key={n} />
                  ))}
                </span>
              ))}
            </div>
          ))}
        </div>
      </div>
      <p className="sk-line" aria-hidden="true">
        <Text value={line} />
      </p>
      <p className="vh" role="status">
        <Text value={said} />
      </p>
    </div>
  );
}

function Nothing({ empty, onShowAll, onRetry }: { empty: Empty; onShowAll: () => void; onRetry: (kinds: readonly KindId[] | 'all') => void }) {
  return (
    <div className="nothing" role="status">
      <p>
        <Text value={empty.text} />
      </p>
      {empty.notes.map(({ text, retry }) => (
        <p key={text}>
          <Text value={text} />{' '}
          {retry && (
            <button type="button" data-do="retry" onClick={() => onRetry(retry)}>
              Retry
            </button>
          )}
        </p>
      ))}
      {empty.showAll && (
        <button type="button" className="btn small" data-do="nsall" onClick={onShowAll}>
          {NOTHING_HERE.showAll}
        </button>
      )}
    </div>
  );
}

interface Props {
  read: ReadView<ClusterSnapshot>;
  store: ClusterStore;
  /** The namespaces picked. */
  picked: readonly string[];
  onShowAll: () => void;
}

export function ClusterStates({ read, store, picked, onShowAll }: Props) {
  const { value: snapshot, error, readAt } = read;
  const waiting = !error && (!snapshot || snapshot.phase === 'skeleton');
  const age = useWait(waiting);
  const retry = (kinds: readonly KindId[] | 'all') => void (kinds === 'all' ? read.refresh() : store.retry(...kinds));

  if (waiting) return age === 'new' ? null : <FirstRead snapshot={snapshot} picked={picked} slow={age === 'slow'} />;
  /* A first read that failed as a whole: nothing was placed. */
  if (!snapshot || snapshot.phase === 'skeleton') {
    return (
      <div className="nothing" role="status">
        <p>
          <Text value={unread(error!)} />{' '}
          <button type="button" data-do="retry" onClick={() => void read.refresh()}>
            Retry
          </button>
        </p>
      </div>
    );
  }
  const empty = emptyOf(snapshot, picked);
  const staleSince = error ? readAt : snapshot.staleAt;
  return (
    <>
      {empty && <Nothing empty={empty} onShowAll={onShowAll} onRetry={retry} />}
      {staleSince !== null && (
        <div className="behind">
          <Stale readAt={staleSince} retry={() => void read.refresh()} />
        </div>
      )}
    </>
  );
}
