import type { ApiClient } from './client';
import { ApiError, PermissionError } from './errors';
import type { GetSessionResponse, ListTriggerInstancesResponse, ListSessionsResponse, PostMessageResponse, StartSessionResponse } from './types';

const seg = encodeURIComponent;

/** The filters GET /api/sessions takes (pkg/sessions). */
export const SESSION_FILTER_KEYS = ['source', 'trigger', 'triggerInstance', 'requestedBy', 'namespace', 'object', 'proposal', 'from', 'to'] as const;
export type SessionFilterKey = (typeof SESSION_FILTER_KEYS)[number];
export type SessionFilters = Partial<Record<SessionFilterKey, string>>;

async function asViewer<T>(verb: 'list' | 'get' | 'create' | 'delete', call: Promise<T>): Promise<T> {
  try {
    return await call;
  } catch (e) {
    if (e instanceof ApiError && e.status === 403 && e.code === 'Forbidden') {
      throw new PermissionError(e.message, verb, 'sresessions.kaddie.org', '');
    }
    throw e;
  }
}

export const sessionsApi = (api: ApiClient) => ({
  list: (filters: SessionFilters, pageToken?: string, signal?: AbortSignal) =>
    asViewer(
      'list',
      api.get<ListSessionsResponse>('/api/sessions', {
        query: { ...filters, pageSize: 50, pageToken },
        ...(signal ? { signal } : {}),
      }),
    ),

  get: (id: string, fromSeq: number, limit: number, signal?: AbortSignal) =>
    asViewer(
      'get',
      api.get<GetSessionResponse>(`/api/sessions/${seg(id)}`, {
        query: { fromSeq, limit },
        ...(signal ? { signal } : {}),
      }),
    ),

  triggerInstances: (trigger: string, opts: { mode?: string; pageToken?: string } = {}, signal?: AbortSignal) =>
    asViewer(
      'get',
      api.get<ListTriggerInstancesResponse>(`/api/triggers/${seg(trigger)}/instances`, {
        query: { mode: opts.mode, pageSize: 50, pageToken: opts.pageToken },
        ...(signal ? { signal } : {}),
      }),
    ),

  start: (message: string, clientRequestId: string) =>
    asViewer('create', api.post<StartSessionResponse>('/api/sessions', { message, clientRequestId })),

  /** DELETE /api/sessions/{id}: removes the session for everyone. */
  remove: (id: string) => asViewer('delete', api.request<void>('DELETE', `/api/sessions/${seg(id)}`)),

  post: (id: string, text: string, clientRequestId: string) =>
    asViewer('create', api.post<PostMessageResponse>(`/api/sessions/${seg(id)}/messages`, { text, clientRequestId })),
});
export type SessionsApi = ReturnType<typeof sessionsApi>;
