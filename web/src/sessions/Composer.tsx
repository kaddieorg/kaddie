import { useRef, type FormEvent, type KeyboardEvent } from 'react';

import { useUiStore } from '../services';
import { useUi } from '../state/ui';
import { Icon } from '../ui/Icon';
import { Spin } from './parts';
import { TOO_LONG, tooLong } from './serverStates';
import type { Sender } from './useSend';

export type Box = 'sessions' | 'ask';

const ID = { sessions: 'smsg', ask: 'msg' } as const;

/** Puts text in a message box for the person to send, with the caret at its end. */
export function useFill(box: Box): (text: string) => void {
  const ui = useUiStore();
  return (text) => {
    ui.set((s) => ({ ...s, drafts: { ...s.drafts, [box]: text } }));
    requestAnimationFrame(() => focusBox(box, text.length));
  };
}

export function focusBox(box: Box, caret?: number): void {
  const el = document.getElementById(ID[box]) as HTMLTextAreaElement | null;
  el?.focus();
  if (caret === undefined || !el) return;
  el.setSelectionRange(caret, caret);
  // A request longer than the box shows its end, where the caret is.
  el.scrollTop = el.scrollHeight;
}

/**
 * The message box. Enter sends; Shift and Enter start a new line. A message can be sent while Kaddie
 * works. What is typed is kept in the browser, so a new sign-in or a reload loses nothing.
 */
export function Composer({
  box,
  session,
  placeholder,
  sender,
  onSent,
  off = false,
}: {
  box: Box;
  /** Null sends the first message of a new session. */
  session: string | null;
  placeholder: string;
  sender: Sender;
  onSent: (sessionId: string) => void;
  /** Posting is off for this session. What is typed stays. */
  off?: boolean;
}) {
  const ui = useUiStore();
  const draft = useUi(ui, (s) => s.drafts[box]);
  const input = useRef<HTMLTextAreaElement>(null);
  const long = tooLong(draft.trim());

  const submit = async (e?: FormEvent) => {
    e?.preventDefault();
    const typed = ui.get().drafts[box];
    if (!typed.trim()) return input.current?.focus();
    if (off || tooLong(typed.trim())) return;
    const id = await sender.send(session, typed.trim());
    if (id === null) return;
    // What was typed while it was on its way stays.
    if (ui.get().drafts[box] === typed) ui.set((s) => ({ ...s, drafts: { ...s.drafts, [box]: '' } }));
    onSent(id);
  };

  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key !== 'Enter' || e.shiftKey || e.nativeEvent.isComposing) return;
    e.preventDefault();
    void submit();
  };

  const controls = (
    <>
      <textarea
        ref={input}
        id={ID[box]}
        rows={2}
        aria-label="Message to Kaddie"
        placeholder={placeholder}
        value={draft}
        onChange={(e) => ui.set((s) => ({ ...s, drafts: { ...s.drafts, [box]: e.target.value } }))}
        onKeyDown={onKeyDown}
      />
      <button className="btn pri icon" aria-label="Send" disabled={sender.sending || off || long} aria-busy={sender.sending || undefined}>
        {sender.sending ? <Spin /> : <Icon name="send" />}
      </button>
    </>
  );
  const why = long ? TOO_LONG : sender.error?.session === session ? sender.error.text : null;
  const failed = why && (
    <p className="sendfail" role="alert">
      {why}
    </p>
  );

  if (box === 'ask') {
    return (
      <form onSubmit={submit}>
        {controls}
        {failed}
      </form>
    );
  }
  return (
    <form id="sform" onSubmit={submit}>
      <div className="box">{controls}</div>
      {failed}
      <p className="hint">Enter sends. Shift and Enter start a new line.</p>
    </form>
  );
}
