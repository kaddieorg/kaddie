import type { TokenStore } from '../auth/tokens';
import { ApiError, errorFromResponse } from './errors';

export type FetchFn = (input: string, init?: RequestInit) => Promise<Response>;

export interface RequestOptions {
  body?: unknown;
  query?: Record<string, string | number | undefined>;
  signal?: AbortSignal;
  headers?: Record<string, string>;
}

const defaultFetch: FetchFn = (input, init) => fetch(input, init);

export class ApiClient {
  constructor(
    private readonly tokens: TokenStore,
    private readonly fetchFn: FetchFn = defaultFetch,
  ) {}

  async request<T>(method: string, path: string, opts: RequestOptions = {}): Promise<T> {
    const res = await this.send(method, path, opts, 'application/json');
    if (res.status === 204) return undefined as T;
    return (await res.json()) as T;
  }

  get<T>(path: string, opts?: RequestOptions): Promise<T> {
    return this.request<T>('GET', path, opts);
  }

  post<T>(path: string, body: unknown, opts?: RequestOptions): Promise<T> {
    return this.request<T>('POST', path, { ...opts, body });
  }

  put<T>(path: string, body: unknown, opts?: RequestOptions): Promise<T> {
    return this.request<T>('PUT', path, { ...opts, body });
  }

  patch<T>(path: string, body: unknown, contentType: string, opts?: RequestOptions): Promise<T> {
    return this.request<T>('PATCH', path, { ...opts, body, headers: { ...opts?.headers, 'Content-Type': contentType } });
  }

  stream(path: string, opts: RequestOptions = {}): Promise<Response> {
    return this.send('GET', path, opts, 'text/event-stream');
  }

  /**
   * A plain-text body, for the viewer's own pods/log read; the caller may read it as a stream.
   * JSON stays acceptable because the kube-apiserver answers every error but 403 as a Status
   * object and, given text/plain alone, replaces the real reason with 406 NotAcceptable.
   */
  text(path: string, opts: RequestOptions = {}): Promise<Response> {
    return this.send('GET', path, opts, 'text/plain, application/json;q=0.9');
  }

  private async send(method: string, path: string, opts: RequestOptions, accept: string): Promise<Response> {
    const token = this.tokens.idToken();
    if (!token) {
      this.tokens.requireSignIn();
      throw new ApiError(401, 'Unauthenticated', 'not signed in');
    }
    let url = path;
    if (opts.query) {
      const q = new URLSearchParams();
      for (const [k, v] of Object.entries(opts.query)) if (v !== undefined && v !== '') q.set(k, String(v));
      const s = q.toString();
      if (s) url += (url.includes('?') ? '&' : '?') + s;
    }
    const headers: Record<string, string> = { Accept: accept, Authorization: `Bearer ${token}`, ...opts.headers };
    const init: RequestInit = { method, headers, cache: 'no-store', credentials: 'omit' };
    if (opts.signal) init.signal = opts.signal;
    if (opts.body !== undefined) {
      headers['Content-Type'] ??= 'application/json';
      init.body = JSON.stringify(opts.body);
    }
    let res: Response;
    try {
      res = await this.fetchFn(url, init);
    } catch (e) {
      if (opts.signal?.aborted) throw e;
      throw new ApiError(0, 'NetworkError', 'the request could not be sent');
    }
    if (res.ok) return res;
    if (res.status === 401) this.tokens.requireSignIn();
    throw await errorFromResponse(res, method, path);
  }
}
