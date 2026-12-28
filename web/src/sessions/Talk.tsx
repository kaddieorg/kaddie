import { useMemo } from 'react';

import { Icon } from '../ui/Icon';
import type { BlockActions, Focus } from './ChangeBlockItem';
import { conversation } from './conversation';
import { EntryItem, type Opened } from './Entries';
import { Failure, useWaiting } from './parts';
import { LostSession } from './serverStates';
import { useMe } from './useChange';
import type { useSession } from './useSession';
import type { Stick } from './useStick';

export type Session = ReturnType<typeof useSession>;

export interface TalkProps {
  /** Which list this is: the drawer's or the Sessions page's. */
  list: 'msgs' | 'smsgs';
  /** Null before the first message: there is no session yet. */
  sid: string | null;
  session: Session;
  stick: Stick;
  opened: Opened;
  actions: BlockActions;
  focus: Focus | null;
}

/** The conversation of one session: the same on the Sessions page and in the Ask Kaddie tab. */
export function Talk({ list, sid, session, stick, opened, actions, focus }: TalkProps) {
  const me = useMe();
  const { records, summary } = session;
  const entries = useMemo(() => conversation({ records, summary, me }), [records, summary, me]);
  const waiting = useWaiting(!!sid && session.loading && records.length === 0);

  return (
    <ul
      ref={stick.ref}
      id={list}
      className="talk"
      aria-live="polite"
      {...(list === 'smsgs' ? { tabIndex: 0, 'aria-label': 'Messages' } : {})}
      onScroll={stick.onScroll}
      onClickCapture={stick.onClickCapture}
    >
      {!sid ? (
        <li className="hello">
          <h2>Ask, or say what to build</h2>
          <p>Kaddie reads the cluster and drafts changes. You decide what gets applied.</p>
        </li>
      ) : session.lost ? (
        <LostSession why={session.lost} />
      ) : session.error ? (
        <li>
          <Failure error={session.error} what="this session" retry={session.reload} />
        </li>
      ) : (
        <>
          {waiting.loading && (
            <li aria-hidden="true">
              <div className="hold" />
            </li>
          )}
          {waiting.slow && <li className="soft">Still reading the conversation…</li>}
          {entries.map((entry) => (
            <EntryItem key={`${sid}:${entry.kind}:${entry.seq}`} entry={entry} sid={sid} opened={opened} actions={actions} focus={focus} />
          ))}
          {session.follow.state === 'stopped' && (
            <li>
              <Failure error={session.follow.error} what="new messages" retry={session.reload} />
            </li>
          )}
        </>
      )}
    </ul>
  );
}

/** Back to the newest, shown while the person is reading further up. */
export function Newest({ stick }: { stick: Stick }) {
  return (
    <button id="tolast" type="button" className="btn small" data-do="tolast" hidden={!stick.away} onClick={stick.toEnd}>
      <Icon name="down" />
      Newest
    </button>
  );
}
