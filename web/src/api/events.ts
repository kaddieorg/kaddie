/* GET /api/events: Kubernetes warnings for the Feed. The Go server does not serve it yet, and a route that is not
   there answers 404.

   The answer is {items}, one item per owner of the objects the warnings name (200 crashing pods are one entry), from
   the namespaces where the person may list events. Normal events are left out. `count` adds up the counts of the
   owner's events, `firstTimestamp` is the earliest and `lastTimestamp` the newest of them. Everything else comes from
   the newest event. */
import { arr, obj, objectRefs, str } from './decode';
import type { ApiClient } from './client';
import { ApiError, PermissionError } from './errors';
import type { ObjectRefData } from './types';

export interface WarningEvent {
  owner: ObjectRefData;
  involvedObject: ObjectRefData;
  reason: string;
  message: string;
  count: number;
  firstTimestamp: string;
  lastTimestamp: string;
  reportingComponent: string;
}

/** Parses the answer at the boundary. An entry that names no owner or has no times cannot be drawn and is left out. */
export function parseEvents(body: unknown): WarningEvent[] {
  return arr(obj(body).items).flatMap((v) => {
    const e = obj(v);
    const [owner] = objectRefs([e.owner]);
    const lastTimestamp = str(e.lastTimestamp);
    if (!owner || Number.isNaN(Date.parse(lastTimestamp))) return [];
    const [involved] = objectRefs([e.involvedObject]);
    const first = str(e.firstTimestamp);
    return [
      {
        owner,
        involvedObject: involved ?? owner,
        reason: str(e.reason),
        message: str(e.message),
        count: typeof e.count === 'number' && e.count > 0 ? e.count : 1,
        firstTimestamp: Number.isNaN(Date.parse(first)) ? lastTimestamp : first,
        lastTimestamp,
        reportingComponent: str(e.reportingComponent),
      },
    ];
  });
}

export const eventsApi = (api: ApiClient) => ({
  list: (signal?: AbortSignal): Promise<WarningEvent[]> =>
    api.get<unknown>('/api/events', signal ? { signal } : {}).then(parseEvents, (e: unknown) => {
      if (e instanceof ApiError && e.status === 403 && !(e instanceof PermissionError)) throw new PermissionError(e.message, 'list', 'events', '');
      throw e;
    }),
});
export type EventsApi = ReturnType<typeof eventsApi>;
