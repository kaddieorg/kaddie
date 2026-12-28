import type { SessionsApi } from '../api/sessions';
import type { SessionSummary } from '../api/types';
import { serverFilters, type ListFilter } from '../sessions/list';
import { Resource } from '../state/resource';

export interface SessionPages {
  sessions: SessionSummary[];
  next: string | undefined;
}

/* The list of sessions under one filter: 50 a page, as many pages as have been scrolled to.
   There is no stream for the list, so a poll reads those pages again, in place. */
export class SessionList {
  readonly pages: Resource<SessionPages>;
  private wanted = 1;
  private loadingMore = false;

  constructor(
    private readonly api: SessionsApi,
    private readonly filter: ListFilter,
    private readonly me: string,
    pollMs: () => number,
  ) {
    this.pages = new Resource<SessionPages>((signal) => this.read(signal), { pollMs });
  }

  private async read(signal: AbortSignal): Promise<SessionPages> {
    const sessions: SessionSummary[] = [];
    let next: string | undefined;
    for (let page = 0; page < this.wanted; page++) {
      const r = await this.api.list(serverFilters(this.filter, this.me), next, signal);
      sessions.push(...r.sessions);
      next = r.nextPageToken || undefined;
      if (!next) break;
    }
    return { sessions, next };
  }

  /** Reads the page after the ones held. A failure shows as the list's own refresh failure. */
  loadMore = (): void => {
    if (this.loadingMore || !this.pages.get().value?.next) return;
    this.loadingMore = true;
    this.wanted += 1;
    void this.pages.refresh().finally(() => {
      this.loadingMore = false;
    });
  };

  /** Drops one session at once, after it was deleted. */
  remove = (id: string): void => {
    const value = this.pages.get().value;
    if (value) this.pages.set({ ...value, sessions: value.sessions.filter((s) => s.id !== id) });
    void this.pages.refresh();
  };
}
