import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { useLocation, useNavigate, useParams, useSearchParams } from 'react-router-dom';

import type { SessionSummary } from '../api/types';
import { Text } from '../components/Text/Text';
import { CHANGE_PARAM, routes } from '../routes';
import { useData, useUiStore } from '../services';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { Composer, focusBox, useFill } from './Composer';
import { DetailsPanel } from './DetailsPanel';
import { useOpened, TriggerName } from './Entries';
import { sessionHeader, type ListFilter } from './list';
import { Rail } from './Rail';
import { IntegrityBanner } from './serverStates';
import { Newest, Talk } from './Talk';
import { useMe } from './useChange';
import { useSend } from './useSend';
import { useSession } from './useSession';
import { useSessionList } from './useSessionList';
import { useStick } from './useStick';

/** Details start open only where the conversation keeps its full width beside them. */
const DETAILS_BESIDE_PX = 1280;

function useWindowWidth(): number {
  const [width, setWidth] = useState(window.innerWidth);
  useEffect(() => {
    const read = () => setWidth(window.innerWidth);
    window.addEventListener('resize', read);
    return () => window.removeEventListener('resize', read);
  }, []);
  return width;
}

function Header({ summary, id, shown, toggle }: { summary: SessionSummary | null; id: string | null; shown: boolean; toggle: () => void }) {
  const me = useMe();
  const head = summary && sessionHeader(summary, me, Date.now());
  return (
    <>
      <div className="sh">
        {!id ? (
          <h1>New session</h1>
        ) : (
          head && (
            <>
              <h1>
                <Text value={head.title} />
              </h1>
              <p>
                {head.startedBy.kind === 'trigger' ? (
                  <>
                    Started by the trigger <TriggerName name={head.startedBy.trigger} />
                  </>
                ) : (
                  <>
                    Started by <Text value={head.startedBy.name} />
                  </>
                )}
                {head.created && `, ${head.created.text}`}
              </p>
            </>
          )
        )}
      </div>
      {summary && (
        <button type="button" className="btn small" data-do="det" aria-expanded={shown} aria-controls="sdet" onClick={toggle}>
          Details
        </button>
      )}
    </>
  );
}

export function SessionsPage() {
  const id = useParams().id ?? null;
  const [search] = useSearchParams();
  const change = search.get(CHANGE_PARAM);
  const location = useLocation();
  const navigate = useNavigate();
  const data = useData();
  const ui = useUiStore();

  /* A new session has been asked for: on a phone the conversation then covers the list. */
  const [fresh, setFresh] = useState(false);
  /* Details as the person left them. Null follows the window's width. */
  const [details, setDetails] = useState<boolean | null>(null);
  const [filter, setFilter] = useState<ListFilter>('all');
  const [query, setQuery] = useState('');
  const width = useWindowWidth();

  const list = useSessionList(filter);
  const session = useSession(id);
  // A session that is gone or closed to this person leaves nothing of itself on the page, the list's copy included.
  const summary = session.lost ? null : (session.summary ?? list.read.value?.sessions.find((s) => s.id === id) ?? null);
  const broken = summary?.integrity === 'IntegrityFailed';
  const off = !!session.lost || broken;
  const detShown = !!summary && (details ?? width >= DETAILS_BESIDE_PX);

  const opened = useOpened();
  const stick = useStick(id);
  const sender = useSend();
  const fill = useFill('sessions');

  // The list drops the row of a session that is gone, without waiting for its next read.
  const removeRow = useRef(list.remove);
  removeRow.current = list.remove;
  useEffect(() => {
    if (id && session.lost) removeRow.current(id);
  }, [id, session.lost]);

  // Arriving on a change, the list stays where the change is, not at its end.
  const { release } = stick;
  useLayoutEffect(() => {
    if (change) release();
  }, [id, change, location.key, release]);

  const title = id && summary ? summary.title : 'Sessions';
  useEffect(() => {
    document.title = `${title} · Kaddie`;
  }, [title]);

  // A change the open session has just drafted is one more to review.
  const drafted = session.summary?.counts.proposals ?? 0;
  useEffect(() => {
    if (drafted > 0) void data.proposals.refresh();
  }, [drafted, data]);

  const newSession = () => {
    setFresh(true);
    navigate(routes.sessions());
    requestAnimationFrame(() => focusBox('sessions'));
  };
  const open = (sid: string) => {
    setFresh(true);
    navigate(routes.session(sid));
  };
  const back = () => {
    setFresh(false);
    navigate(routes.sessions());
  };
  const sent = (sid: string) => {
    if (sid !== id) {
      navigate(routes.session(sid));
      list.refresh();
    }
    stick.toEnd();
  };
  const deleted = (gone: SessionSummary) => {
    list.remove(gone.id);
    setFresh(false);
    navigate(routes.sessions());
    say(ui, `Deleted: ${gone.title}`);
    requestAnimationFrame(() => document.querySelector<HTMLElement>('#rail [data-do="newsess"]')?.focus());
  };

  return (
    <main id="sessview">
      <div id="sbox" className={[id || fresh ? 'open' : '', detShown ? 'det' : ''].filter(Boolean).join(' ')}>
        <Rail list={list} live={session.summary} current={id} filter={filter} setFilter={setFilter} query={query} setQuery={setQuery} newSession={newSession} open={open} />
        <section id="conv" aria-label="Conversation">
          <header id="shead">
            <button type="button" className="btn quiet small icon back" data-do="sessback" aria-label="Back to the list of sessions" onClick={back}>
              <Icon name="back" />
            </button>
            <Header summary={id ? summary : null} id={id} shown={detShown} toggle={() => setDetails(!detShown)} />
          </header>
          <div className="sscroll">
            {broken && <IntegrityBanner />}
            <Talk
              list="smsgs"
              sid={id}
              session={session}
              stick={stick}
              opened={opened}
              focus={change ? { name: change, key: location.key } : null}
              actions={{
                fill,
                startNew: (text) => {
                  newSession();
                  fill(text);
                },
                send: (text) => {
                  stick.release();
                  void sender.send(id, text);
                },
                sending: sender.sending,
                toEnd: stick.toEnd,
                off,
              }}
            />
            <Newest stick={stick} />
          </div>
          <Composer box="sessions" session={id} placeholder={id ? 'Reply to Kaddie' : 'Ask, or describe a change'} sender={sender} onSent={sent} off={off} />
        </section>
        <aside id="sdet" aria-label="Details of this session" hidden={!detShown}>
          {detShown && summary && <DetailsPanel summary={summary} records={session.records} close={() => setDetails(false)} onDeleted={deleted} />}
        </aside>
      </div>
    </main>
  );
}
