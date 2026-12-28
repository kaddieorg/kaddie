/* One press of Dismiss, or of "Stop here" on a change that has started. The change block and the Feed card
   send it the same way and say the same words. */
import { isApiError } from '../api/errors';
import type { ExecApi, Refusal } from '../api/exec';
import type { Store } from '../state/store';
import { say, type UiState } from '../state/ui';
import type { OpenBlock } from './change';

export type Dismissal =
  | { kind: 'done' }
  /** The server would not, for these reasons. */
  | { kind: 'refused'; refusals: Refusal[] }
  /** `gone`: the change is no longer stored. */
  | { kind: 'failed'; message: string; gone: boolean };

export async function dismissChange(input: {
  exec: ExecApi;
  ui: Store<UiState>;
  name: string;
  uid: string;
  headline: string;
  label: OpenBlock['dismissLabel'];
}): Promise<Dismissal> {
  try {
    const answer = await input.exec.dismiss(input.name, input.uid);
    if (answer.result === 'Refused') return { kind: 'refused', refusals: answer.refusals };
    if (answer.result === 'Dismissed') say(input.ui, `Dismissed: ${input.headline}`);
    return { kind: 'done' };
  } catch (e) {
    const api = isApiError(e) ? e : null;
    return { kind: 'failed', message: api?.message || `${input.label} failed.`, gone: api?.status === 404 };
  }
}
