import { useEffect, useRef, type UIEvent } from 'react';

import type { SessionSummary } from '../api/types';
import { Text } from '../components/Text/Text';
import { useNamespaces } from '../shell/useNamespaces';
import { Icon } from '../ui/Icon';
import { LIST_FILTERS, sessionList, type ListFilter, type SessionRow } from './list';
import { Failure, Spin, Stale } from './parts';
import { useMe, useOpenChanges } from './useChange';
import type { SessionListRead } from './useSessionList';

/** How close to the end of the list, in pixels, the next page is read. */
const NEXT_PAGE_PX = 240;

function Row({ row, current, open }: { row: SessionRow; current: boolean; open: (id: string) => void }) {
  return (
    <li>
      <button type="button" className="srow" data-do={`sess:${row.id}`} aria-current={current} onClick={() => open(row.id)}>
        <b>
          <Text value={row.title} />
        </b>
        <span className="sm">
          {row.startedBy.kind === 'trigger' ? (
            <>
              <Icon name="bolt" />
              <span>Trigger</span>
            </>
          ) : (
            <span>
              <Text value={row.startedBy.name} />
            </span>
          )}
          <time dateTime={row.time.iso}>{row.time.text}</time>
        </span>
        {(row.run || row.toReview || row.pullRequest) && (
          <span className="ss">
            {(row.run === 'Queued' || row.run === 'Working') && (
              <span className="run">
                <Spin />
                {row.run}
              </span>
            )}
            {(row.run === 'Run failed' || row.run === 'Stopped') && (
              <span className="fail">
                <Icon name="bad" />
                {row.run}
              </span>
            )}
            {row.toReview && (
              <span className="wait">
                <Icon name="proposed" />
                {row.toReview}
              </span>
            )}
            {row.pullRequest && (
              <span className="wait">
                <Icon name="clock" />
                {row.pullRequest}
              </span>
            )}
          </span>
        )}
      </button>
    </li>
  );
}

export interface RailProps {
  list: SessionListRead;
  /** The open session, newer than the list's copy of it. */
  live: SessionSummary | null;
  current: string | null;
  filter: ListFilter;
  setFilter: (f: ListFilter) => void;
  query: string;
  setQuery: (q: string) => void;
  newSession: () => void;
  open: (id: string) => void;
}

export function Rail({ list, live, current, filter, setFilter, query, setQuery, newSession, open }: RailProps) {
  const me = useMe();
  const { ns, setNs } = useNamespaces();
  const openChanges = useOpenChanges();
  const box = useRef<HTMLDivElement>(null);
  const { value, error, readAt, loading, slow, refresh } = list.read;

  const loaded = value?.sessions ?? [];
  const sessions = live && value ? [live, ...loaded.filter((s) => s.id !== live.id)] : loaded;
  const model = sessionList({ sessions, more: !!value?.next, filter, namespaces: ns, query, me, openChanges, now: Date.now() });

  // The session just left is read again with the list: its row would else be as old as the last poll.
  const left = useRef(current);
  const reread = useRef(list.refresh);
  reread.current = list.refresh;
  useEffect(() => {
    if (left.current && left.current !== current) reread.current();
    left.current = current;
  }, [current]);

  const onScroll = (e: UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget;
    if (el.scrollHeight - el.scrollTop - el.clientHeight < NEXT_PAGE_PX) list.loadMore();
  };
  // Narrowed rows may not fill the list, which then cannot be scrolled to ask for more.
  useEffect(() => {
    const el = box.current;
    if (el && value?.next && el.clientHeight > 0 && el.scrollHeight <= el.clientHeight) list.loadMore();
  });

  return (
    <nav id="rail" aria-label="Sessions">
      <button type="button" className="btn pri" data-do="newsess" onClick={newSession}>
        <Icon name="plus" />
        New session
      </button>
      {/* GET /api/sessions has no ?q= filter, so the box narrows the pages already loaded. */}
      <label className="nsfind">
        <Icon name="search" />
        <input id="sq" type="text" placeholder="Find a session" aria-label="Find a session by its title" autoComplete="off" spellCheck={false} value={query} onChange={(e) => setQuery(e.target.value)} />
      </label>
      <div className="tabs" role="group" aria-label="Show">
        {LIST_FILTERS.map((f) => (
          <button
            key={f.id}
            type="button"
            data-do={`sf:${f.id}`}
            aria-pressed={filter === f.id}
            onClick={() => {
              setFilter(f.id);
              if (box.current) box.current.scrollTop = 0;
            }}
          >
            {f.label}
          </button>
        ))}
      </div>
      <div className="slist" id="slist" ref={box} onScroll={onScroll}>
        {model.scope && (
          <p className="scope">
            <span>
              {model.scope.kind === 'count' ? (
                model.scope.text
              ) : (
                <>
                  Only{' '}
                  {model.scope.names.map((n, i) => (
                    <span key={n}>
                      {i > 0 && ' and '}
                      <code>
                        <Text value={n} />
                      </code>
                    </span>
                  ))}
                </>
              )}
            </span>
            <button type="button" data-do="nsclear" onClick={() => setNs([])}>
              Show all
            </button>
          </p>
        )}
        {value === undefined ? (
          <>
            {error && <Failure error={error} what="the sessions" retry={refresh} />}
            {loading && (
              <ul aria-hidden="true">
                {Array.from({ length: 6 }, (_, i) => (
                  <li key={i}>
                    <div className="hold" />
                  </li>
                ))}
              </ul>
            )}
            {slow && <p className="none">Still reading sessions…</p>}
          </>
        ) : (
          <>
            {error && readAt !== null && <Stale readAt={readAt} retry={refresh} />}
            {model.groups.map((g) => (
              <section key={g.day}>
                <h2>{g.day}</h2>
                <ul>
                  {g.rows.map((row) => (
                    <Row key={row.id} row={row} current={row.id === current} open={open} />
                  ))}
                </ul>
              </section>
            ))}
            {model.empty && <p className="none">{model.empty}</p>}
            {model.end && <p className="end">{model.end}</p>}
          </>
        )}
      </div>
    </nav>
  );
}
