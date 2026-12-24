import type { SessionsApi } from './api/sessions';
import type { SessionSummary } from './api/types';
import { DAY_MS } from './format';
import type { SessionFilters } from './routes';

export const DEFAULT_WINDOW_DAYS = 30;
/** Pages of 50 sessions one view reads before it says the list is partial. */
export const MAX_SESSION_PAGES = 10;
/** Reads in flight at once in one view. */
export const FETCH_CONCURRENCY = 6;

const WINDOW_KEYS = ['namespace', 'object', 'trigger', 'from', 'to'] as const;
/** The filters the server applies to a session window; changing any of them rereads it. */
export type WindowFilters = Pick<SessionFilters, (typeof WINDOW_KEYS)[number]>;

/** The window filters of a larger filter set, without the unset ones. */
export function pickWindow(f: WindowFilters): WindowFilters {
  const out: WindowFilters = {};
  for (const k of WINDOW_KEYS) if (f[k]) out[k] = f[k];
  return out;
}

/** The filters a window is listed with: its own, and the last DEFAULT_WINDOW_DAYS days when `from` is unset. */
export function windowFilters(f: WindowFilters, now: number): SessionFilters {
  return { ...pickWindow(f), from: f.from || new Date(now - DEFAULT_WINDOW_DAYS * DAY_MS).toISOString() };
}

export interface Listed {
  sessions: SessionSummary[];
  /** True when the pages ran out before the server did. */
  partial: boolean;
}

/** Pages ListSessions for one filter set, stopping at maxPages. Nothing is kept past the call. */
export async function listWindow(
  api: SessionsApi,
  filters: SessionFilters,
  opts: { maxPages?: number; signal?: AbortSignal; onPage?: (sessions: SessionSummary[]) => void } = {},
): Promise<Listed> {
  const maxPages = opts.maxPages ?? MAX_SESSION_PAGES;
  const sessions: SessionSummary[] = [];
  let token: string | undefined;
  for (let page = 0; page < maxPages; page++) {
    const r = await api.list(filters, token, opts.signal);
    sessions.push(...r.sessions);
    opts.onPage?.(sessions);
    token = r.nextPageToken || undefined;
    if (!token) return { sessions, partial: false };
  }
  return { sessions, partial: true };
}

/** Runs `work` over `items` with at most `size` in flight; `stop` ends the run early. */
export async function pool<T>(items: readonly T[], size: number, work: (item: T) => Promise<void>, stop: () => boolean = () => false): Promise<void> {
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(size, items.length) }, async () => {
      while (next < items.length && !stop()) await work(items[next++]!);
    }),
  );
}
