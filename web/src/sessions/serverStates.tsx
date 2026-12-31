/* What the page says for a message that was not sent, a session that can't be shown and a change that can't be acted
   on. Each is drawn one way, however the server reports it. The stream dropping has nothing here: useSession
   reconnects from the last record without a word. */
import { isApiError } from '../api/errors';
import type { Refusal } from '../api/exec';
import { Text } from '../components/Text/Text';
import { Icon } from '../ui/Icon';
import type { Lost } from './useSession';

/* ---------- A message that was not sent ---------- */

const MAX_MESSAGE_BYTES = 16 << 10;
export const TOO_LONG = 'This message is too long to send. The limit is 16 kB.';
export const tooLong = (text: string): boolean => new TextEncoder().encode(text).length > MAX_MESSAGE_BYTES;

/** The line under the message box for a send the server refused, or that did not reach it. */
export function sendFailure(error: unknown, now: number): string {
  if (!isApiError(error)) return 'The message couldn’t be sent.';
  if (error.code === 'Halted') return 'Kaddie is stopped by the kill switch. Nothing was sent.';
  if (error.status === 413 && error.code === 'TooLarge') return TOO_LONG;
  const limit = error.status === 429 ? /the limit is (\d+) in /.exec(error.message)?.[1] : undefined;
  if (limit && error.retryAfterSeconds !== undefined) {
    // Up to the next whole minute, so that the time said is never too early.
    const at = new Date(Math.ceil((now + error.retryAfterSeconds * 1000) / 60_000) * 60_000);
    return `You have started ${limit} sessions this hour. Try again at ${at.getHours()}:${String(at.getMinutes()).padStart(2, '0')}.`;
  }
  return error.message || 'The message couldn’t be sent.';
}

/* ---------- A session ---------- */

/** In place of the conversation of a session that is gone, or that may no longer be read. */
export function LostSession({ why }: { why: Lost }) {
  return (
    <li className="evt">
      <Icon name={why === 'deleted' ? 'close' : 'eye'} />
      <span role="status">{why === 'deleted' ? 'This session no longer exists.' : 'You can’t see this session. It touched a namespace whose pod logs you may not read.'}</span>
    </li>
  );
}

/** Above a conversation whose records failed their check. */
export function IntegrityBanner() {
  return (
    <p className="integrity" role="alert">
      <Icon name="bad" />
      <span>This session’s records failed their integrity check. You can read them, but you can’t post to this session.</span>
    </p>
  );
}

/* ---------- A change ---------- */

/** A change that is no longer stored. */
export function GoneChange({ name, lead, tail }: { name: string; lead: string; tail: string }) {
  return (
    <li className="evt" data-prop={name}>
      <Icon name="edit" />
      <span>
        {lead}
        <code>
          <Text value={name} />
        </code>
        {tail}
      </span>
    </li>
  );
}

/** Why a change can't be acted on, where Apply was. */
export function CannotAct({ refusals, id }: { refusals: readonly Refusal[]; id?: string }) {
  return (
    <div className="cant" role="status" id={id}>
      {refusals.map((r, i) => (
        <p key={i} className={r.reason === 'Halted' ? 'bad' : 'warn'}>
          <Icon name={r.reason === 'ExecutionPaused' ? 'clock' : 'bad'} />
          <span>
            <Text value={r.explanation} />
          </span>
        </p>
      ))}
    </div>
  );
}

/** The reasons under which the server refuses Dismiss as well as Apply (pkg/ui/exec dismissRefusals). */
export const refusesDismiss = (refusals: readonly Refusal[]): boolean => refusals.some((r) => ['Halted', 'NotOpen', 'Expired'].includes(r.reason));

/** After a press that found the change no longer what was on screen. The table above is read again. */
export function Moved({ children = 'The cluster changed since this was tested. Nothing was sent. Check the table, then apply again.' }: { children?: string }) {
  return (
    <p className="moved" role="status">
      {children}
    </p>
  );
}
