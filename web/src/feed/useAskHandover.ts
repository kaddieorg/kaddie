/* What a press in the Feed leaves for the Ask Kaddie tab, which is drawn only once it is in front: the change
   to bring into view, and the message to send at once. Each is taken once. */
import { useEffect, useLayoutEffect, useState } from 'react';

import { useServices, useUiStore } from '../services';
import type { Focus } from '../sessions/ChangeBlockItem';
import { tooLong } from '../sessions/serverStates';
import type { Sender } from '../sessions/useSend';
import type { Stick } from '../sessions/useStick';
import { useStore } from '../state/store';

export function useAskHandover(session: string | null, stick: Stick, sender: Sender): Focus | null {
  const { feed } = useServices();
  const ui = useUiStore();
  const show = useStore(feed.ui, (s) => s.show);
  const send = useStore(feed.ui, (s) => s.send);
  const [focus, setFocus] = useState<Focus | null>(null);
  const { release } = stick;
  const post = sender.send;

  // Arriving on a change, the list stays where the change is, not at its end.
  useLayoutEffect(() => {
    const next = feed.ui.get().show;
    if (!next || next.session !== session) return;
    setFocus({ name: next.change, key: next.key });
    release();
    feed.ui.set((s) => ({ ...s, show: null }));
  }, [show, session, feed, release]);

  useEffect(() => {
    const next = feed.ui.get().send;
    if (!next || next.session !== session) return;
    feed.ui.set((s) => ({ ...s, send: null }));
    release();
    /* A message that does not go stays in the box, where it can be sent again. */
    const keep = () => ui.set((s) => (s.drafts.ask ? s : { ...s, drafts: { ...s.drafts, ask: next.text } }));
    if (tooLong(next.text)) return keep();
    void post(session, next.text).then((id) => {
      if (id === null) keep();
      else if (session === null) ui.set((s) => ({ ...s, askSession: id }));
    });
  }, [send, session, feed, ui, release, post]);

  return focus;
}
