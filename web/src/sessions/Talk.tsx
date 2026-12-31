import { useMemo } from 'react';

import { obj, str } from '../api/decode';
import type { WireRecord } from '../api/types';
import { useData } from '../services';
import { useResources } from '../state/resource';
import { Icon } from '../ui/Icon';
import type { BlockActions, Focus } from './ChangeBlockItem';
import { conversation, type Approved } from './conversation';
import { EntryItem, type Opened } from './Entries';
import { gitStage, isApproved } from './gitStage';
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

/** The changes these records drafted that were approved for a pull request. The same map until one of them changes. */
function useApproved(records: readonly WireRecord[]): ReadonlyMap<string, Approved> {
  const data = useData();
  const names = useMemo(() => [...new Set(records.flatMap((r) => (r.type === 'proposal_created' ? [str(obj(r.data).name)] : [])))], [records]);
  const approved = useResources(names.map(data.proposal)).flatMap((read, i): [string, Approved][] => {
    const p = read?.value?.proposal;
    // Neither an approval nor what follows it depends on the expiry.
    return p?.spec.type === 'Git' && isApproved(gitStage(p, 0, 0)) ? [[names[i]!, { uid: p.metadata.uid, at: p.status?.approval?.actedAt }]] : [];
  });
  const key = JSON.stringify(approved);
  return useMemo(() => new Map(JSON.parse(key) as [string, Approved][]), [key]);
}

/** The conversation of one session: the same on the Sessions page and in the Ask Kaddie tab. */
export function Talk({ list, sid, session, stick, opened, actions, focus }: TalkProps) {
  const me = useMe();
  const { records, summary } = session;
  const approved = useApproved(records);
  const entries = useMemo(() => conversation({ records, summary, me, approved }), [records, summary, me, approved]);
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
