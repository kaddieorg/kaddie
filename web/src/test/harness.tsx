import { render } from '@testing-library/react';
import type { ReactElement } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { vi } from 'vitest';

import { App } from '../App';
import type { ObjectRefData, SessionSummary, WireRecord } from '../api/types';
import { createServices, ServicesProvider, type Services } from '../services';

export interface Call {
  method: string;
  path: string;
  search: URLSearchParams;
  headers: Record<string, string>;
  body: unknown;
  signal: AbortSignal | undefined;
  params: string[];
}

type Result = Response | object | undefined | Promise<Response | object | undefined>;
type Handler = (c: Call) => Result;

export const json = (body: unknown, status = 200, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } });

export const apiError = (status: number, code: string, message: string) => json({ error: { code, message } }, status);

export const kubeForbidden = (verb: string, resource: string, group: string, namespace = '') =>
  json(
    {
      kind: 'Status',
      apiVersion: 'v1',
      status: 'Failure',
      reason: 'Forbidden',
      code: 403,
      message: `${resource}.${group} is forbidden: User "alice" cannot ${verb} resource "${resource}" in API group "${group}"${
        namespace ? ` in the namespace "${namespace}"` : ' at the cluster scope'
      }`,
      details: { group, kind: resource },
    },
    403,
  );

export const kubeNotFound = (what: string) =>
  json({ kind: 'Status', apiVersion: 'v1', status: 'Failure', reason: 'NotFound', code: 404, message: `${what} not found` }, 404);

export class FakeBackend {
  calls: Call[] = [];
  private routes: { method: string; path: string | RegExp; handler: Handler }[] = [];

  on(method: string, path: string | RegExp, handler: Handler | object): this {
    this.routes.push({ method, path, handler: typeof handler === 'function' ? (handler as Handler) : () => handler });
    return this;
  }

  fetch = async (input: string, init?: RequestInit): Promise<Response> => {
    const url = new URL(input, 'http://localhost');
    const headers: Record<string, string> = {};
    for (const [k, v] of Object.entries((init?.headers ?? {}) as Record<string, string>)) headers[k.toLowerCase()] = v;
    const call: Call = {
      method: (init?.method ?? 'GET').toUpperCase(),
      path: url.pathname,
      search: url.searchParams,
      headers,
      body: typeof init?.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined,
      signal: init?.signal ?? undefined,
      params: [],
    };
    this.calls.push(call);
    for (const r of [...this.routes].reverse()) {
      if (r.method !== call.method) continue;
      const m = typeof r.path === 'string' ? (r.path === call.path ? [] : null) : r.path.exec(call.path);
      if (!m) continue;
      call.params = typeof r.path === 'string' ? [] : m.slice(1).map(decodeURIComponent);
      const out = await r.handler(call);
      if (out instanceof Response) return out;
      return out === undefined ? new Response(null, { status: 204 }) : json(out);
    }
    return apiError(404, 'NotFound', `no fake route for ${call.method} ${call.path}`);
  };

  callsTo(method: string, path: string | RegExp): Call[] {
    return this.calls.filter((c) => c.method === method && (typeof path === 'string' ? c.path === path : path.test(c.path)));
  }
}

export const SRECONFIG_PATH = '/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default';
export const SSAR_PATH = '/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews';
export const proposalPath = (name: string) => `/api/proposals/${name}`;

export function sreConfig(mode: 'Enabled' | 'ExecutionPaused' | 'Halted', extra: { reason?: string; changedBy?: string; triggersPaused?: boolean } = {}) {
  return { apiVersion: 'kaddie.org/v1alpha1', kind: 'SREConfig', metadata: { name: 'default' }, spec: { mode, ...extra } };
}

export function defaultBackend(): FakeBackend {
  return new FakeBackend()
    .on('GET', '/api/config', {
      issuer: 'https://issuer.test',
      clientID: 'kaddie-ui',
      scopes: ['openid', 'email', 'groups'],
      authorizationEndpoint: 'https://issuer.test/authorize',
      endSession: true,
      inboxRefreshSeconds: 30,
      maxConcurrentPreviews: 8,
      clientErrorReporting: false,
      proposalExpirySeconds: 0,
      agentReadOwnership: 'Chart',
      version: 'test',
    })
    .on('GET', '/api/whoami', { username: 'alice', uid: 'u1', groups: ['ops'] })
    .on('GET', SRECONFIG_PATH, sreConfig('Enabled'))
    .on('POST', SSAR_PATH, { status: { allowed: true } })
    .on('GET', '/api/k8s/api/v1/namespaces', { items: [{ metadata: { name: 'payments' } }, { metadata: { name: 'storefront' } }] })
    .on('GET', '/api/sessions', { sessions: [] });
}

export interface RenderOptions {
  path?: string;
  backend?: FakeBackend;
  signedIn?: boolean;
  /** The window's width, which decides whether the drawer starts open. Default 1440. */
  width?: number;
}

export function renderApp(opts: RenderOptions = {}) {
  const backend = opts.backend ?? defaultBackend();
  const navigate = vi.fn();
  const services = createServices({ storage: window.sessionStorage, fetchFn: backend.fetch, navigate, origin: () => 'http://localhost', width: opts.width ?? 1440 });
  if (opts.signedIn !== false) services.tokens.set({ idToken: 'kube-token-123', expiresAtMs: Date.now() + 3_600_000 });
  const ui = renderWithServices(<App />, services, opts.path ?? '/');
  return { ...ui, services, backend, navigate };
}

export function renderWithServices(el: ReactElement, services: Services, path = '/') {
  return render(
    <ServicesProvider services={services}>
      <MemoryRouter initialEntries={[path]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        {el}
      </MemoryRouter>
    </ServicesProvider>,
  );
}

export const SESSION_ID = 'ses_01HABC';
const T0 = Date.parse('2026-12-06T10:00:00Z');
export const ts = (n: number) => new Date(T0 + n * 1000).toISOString();

export function summary(over: Partial<SessionSummary> = {}): SessionSummary {
  return {
    v: 1,
    id: SESSION_ID,
    createdAt: ts(0),
    lastActivityAt: ts(100),
    source: 'Human',
    requestedBy: 'alice',
    title: 'Why is payments crashlooping?',
    counts: { runs: 1, proposals: 0, records: 0, bytes: 0 },
    participants: ['alice'],
    namespaces: ['prod'],
    clusterWide: false,
    objects: [],
    objectsTruncated: false,
    followUpPending: false,
    proposals: [],
    lastSeq: 0,
    lastInputSeq: 2,
    integrity: 'Ok',
    ...over,
  };
}

export function rec(seq: number, type: string, data: unknown, over: Partial<WireRecord> = {}): WireRecord {
  return {
    v: 1,
    seq,
    ts: ts(seq),
    session: SESSION_ID,
    run: '',
    actor: 'kaddie-agent',
    type,
    hash: `h${seq}`,
    prev: `h${seq - 1}`,
    data,
    ...over,
  };
}

export const RUN = 'run_01';

export function basicRecords(): WireRecord[] {
  return [
    rec(1, 'session_started', { source: 'Human', requestedBy: 'alice', title: 'Why is payments crashlooping?' }, { actor: 'kaddie-sessions' }),
    rec(2, 'message', { text: 'Why is payments crashlooping?' }, { actor: 'human:alice' }),
    rec(3, 'run_queued', { attempt: 1, queuedBy: 'Human', reason: 'Message', inputThroughSeq: 2 }, { run: RUN, actor: 'kaddie-sessions' }),
    rec(4, 'run_claimed', { attempt: 1, leaseSeconds: 60, leaseTokenHash: 'x' }, { run: RUN, actor: 'kaddie-sessions' }),
    rec(5, 'llm_turn', { model: 'mock', promptVersion: 'v1', promptHash: 'ph', inputTokens: 1200, outputTokens: 80, assistantText: 'Looking at the pod.', toolCalls: [{ id: 'c1', name: 'get_resource', arguments: { kind: 'Pod' } }] }, { run: RUN }),
    rec(6, 'tool_call', { callId: 'c1', tool: 'get_resource', arguments: { kind: 'Pod', name: 'web-1' }, namespaces: ['prod'], clusterWide: false, objects: [{ apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'web-1' }] }, { run: RUN }),
    rec(7, 'tool_result', { callId: 'c1', tool: 'get_resource', outcome: 'Ok', bytes: 321, content: 'pod yaml here' }, { run: RUN }),
    rec(8, 'run_ended', { outcome: 'Completed', reason: 'Message', attempt: 1, summary: 'It was a bad image tag.' }, { run: RUN, actor: 'kaddie-agent' }),
  ];
}

export interface SessionRoutes {
  summary: SessionSummary;
  records: WireRecord[];
}

export function serveSession(b: FakeBackend, s: SessionRoutes) {
  b.on('GET', new RegExp(`^/api/sessions/${s.summary.id}$`), (c) => {
    const from = Number(c.search.get('fromSeq') ?? 0);
    const limit = Number(c.search.get('limit') ?? 1000);
    const rest = s.records.filter((r) => r.seq > from);
    const page = rest.slice(0, limit);
    return {
      summary: { ...s.summary, lastSeq: s.records[s.records.length - 1]?.seq ?? 0 },
      records: page,
      nextSeq: page[page.length - 1]?.seq ?? from,
      more: rest.length > page.length,
    };
  });
}

export function sseStream(signal?: AbortSignal) {
  const enc = new TextEncoder();
  let ctrl!: ReadableStreamDefaultController<Uint8Array>;
  let cancelled = false;
  let done = false;
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      ctrl = c;
    },
    cancel() {
      cancelled = true;
    },
  });
  signal?.addEventListener('abort', () => {
    if (!done) ctrl.error(new DOMException('aborted', 'AbortError'));
    done = true;
  });
  const send = (s: string) => {
    if (!done) ctrl.enqueue(enc.encode(s));
  };
  return {
    response: new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }),
    send,
    record: (r: WireRecord) => send(`id: ${r.seq}\nevent: record\ndata: ${JSON.stringify(r)}\n\n`),
    summary: (s: SessionSummary) => send(`event: summary\ndata: ${JSON.stringify(s)}\n\n`),
    end: (reason: string) => {
      send(`event: end\ndata: ${JSON.stringify({ reason })}\n\n`);
      if (!done) ctrl.close();
      done = true;
    },
    close: () => {
      if (!done) ctrl.close();
      done = true;
    },
    cancelled: () => cancelled,
  };
}

export const obj = (kind: string, namespace: string, name: string, apiGroup = ''): ObjectRefData => ({ apiGroup, kind, namespace, name });
