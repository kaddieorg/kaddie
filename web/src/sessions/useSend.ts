import { useCallback, useRef, useState } from 'react';

import { useSessionsApi } from '../services';
import { sendFailure } from './serverStates';

export interface Sender {
  /** A message is on its way. */
  sending: boolean;
  /** The line for the newest send that failed, and the box it was sent from: null is a new session. */
  error: { session: string | null; text: string } | null;
  /**
   * Posts to the session, or starts one when `session` is null. Answers with the session's id,
   * or null when nothing was sent: the caller keeps what was typed.
   */
  send: (session: string | null, text: string) => Promise<string | null>;
}

export function useSend(): Sender {
  const sessions = useSessionsApi();
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<Sender['error']>(null);
  /* The same message sent again after a failure carries the same request id, so the server takes it once. */
  const last = useRef<{ key: string; id: string } | null>(null);
  const busy = useRef(false);

  const send = useCallback(
    async (session: string | null, text: string) => {
      if (busy.current) return null;
      const key = `${session ?? ''}\n${text}`;
      if (last.current?.key !== key) last.current = { key, id: crypto.randomUUID() };
      busy.current = true;
      setSending(true);
      setError(null);
      try {
        const id = session ?? (await sessions.start(text, last.current.id)).sessionId;
        if (session) await sessions.post(session, text, last.current.id);
        last.current = null;
        return id;
      } catch (e) {
        setError({ session, text: sendFailure(e, Date.now()) });
        return null;
      } finally {
        busy.current = false;
        setSending(false);
      }
    },
    [sessions],
  );
  return { sending, error, send };
}
