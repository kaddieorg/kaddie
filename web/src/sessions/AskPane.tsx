import { useEffect } from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom';

import { Text } from '../components/Text/Text';
import { OBJECT_PARAM, parseObjectKey, routes } from '../routes';
import { useData, useServices, useUiStore } from '../services';
import { placeOf } from '../shell/view';
import { FeedPin } from '../feed/FeedPin';
import { useAskHandover } from '../feed/useAskHandover';
import { useStore } from '../state/store';
import { useResource } from '../state/resource';
import { useUi } from '../state/ui';
import { Icon } from '../ui/Icon';
import { Composer, useFill } from './Composer';
import { useOpened } from './Entries';
import { IntegrityBanner } from './serverStates';
import { Talk } from './Talk';
import { useSend } from './useSend';
import { useSession } from './useSession';
import { useStick } from './useStick';

/** What the next message is asked from, when no session is open. */
function Context() {
  const [search] = useSearchParams();
  const { view } = placeOf(useLocation().pathname);
  const cluster = (useResource(useData().config).value as { clusterName?: string } | undefined)?.clusterName;
  if (view === 'settings') return <>Looking at settings</>;
  const object = parseObjectKey(search.get(OBJECT_PARAM));
  const here = object ? `${object.kind} ${object.namespace ? `${object.namespace}/` : ''}${object.name}` : cluster;
  if (!here) return null;
  return (
    <>
      Looking at{' '}
      <code>
        <Text value={here} />
      </code>
    </>
  );
}

/** The Ask Kaddie tab of the drawer: the same conversation the Sessions page draws, in a narrower column. */
export function AskPane() {
  const ui = useUiStore();
  const navigate = useNavigate();
  const sid = useUi(ui, (s) => s.askSession);
  const session = useSession(sid);
  const opened = useOpened();
  const stick = useStick(sid);
  const sender = useSend();
  const fill = useFill('ask');
  const data = useData();
  const { feed } = useServices();
  const pinned = useStore(feed.ui, (s) => s.pin !== null);
  const focus = useAskHandover(sid, stick, sender);
  const title = sid ? session.summary?.title : undefined;
  const broken = session.summary?.integrity === 'IntegrityFailed';
  const off = !!session.lost || broken;

  const open = (next: string | null) => ui.set((s) => ({ ...s, askSession: next }));
  const newChat = () => {
    feed.ui.set((s) => ({ ...s, pin: null }));
    open(null);
  };
  const drafted = session.summary?.counts.proposals ?? 0;
  useEffect(() => {
    if (drafted > 0) void data.proposals.refresh();
  }, [drafted, data]);

  return (
    <>
      <header>
        <p id="ctx" title={title ?? ''}>
          {pinned ? 'Asked from this card in the Feed' : !sid ? <Context /> : title !== undefined && <Text value={title} />}
        </p>
        <button id="opensess" type="button" className="btn small" data-do="opensess" hidden={!sid || !!session.lost} onClick={() => sid && navigate(routes.session(sid))}>
          <Icon name="expand" />
          <span>Open in Sessions</span>
        </button>
        <button id="newchat" type="button" className="btn small" data-do="newchat" hidden={!sid} onClick={newChat}>
          <Icon name="plus" />
          <span>New</span>
        </button>
        {broken && <IntegrityBanner />}
      </header>
      {/* The Feed card a question was asked from. */}
      <div id="pin">
        <FeedPin />
      </div>
      <Talk
        list="msgs"
        sid={sid}
        session={session}
        stick={stick}
        opened={opened}
        focus={focus}
        actions={{
          fill,
          startNew: (text) => {
            newChat();
            fill(text);
          },
          send: (text) => {
            stick.release();
            void sender.send(sid, text);
          },
          sending: sender.sending,
          toEnd: stick.toEnd,
          off,
        }}
      />
      <Composer
        box="ask"
        session={sid}
        placeholder="Ask, or describe a change"
        sender={sender}
        off={off}
        onSent={(to) => {
          if (to !== sid) open(to);
          stick.toEnd();
        }}
      />
    </>
  );
}
