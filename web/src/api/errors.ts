export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly retryable: boolean;
  readonly retryAfterSeconds: number | undefined;

  constructor(status: number, code: string, message: string, retryable = false, retryAfterSeconds?: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.retryable = retryable;
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

export class PermissionError extends ApiError {
  readonly verb: string;
  readonly resource: string;
  readonly namespace: string;

  constructor(message: string, verb: string, resource: string, namespace: string) {
    super(403, 'Forbidden', message);
    this.name = 'PermissionError';
    this.verb = verb;
    this.resource = resource;
    this.namespace = namespace;
  }
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v);
const str = (v: unknown): string => (typeof v === 'string' ? v : '');

const VERB_BY_METHOD: Record<string, string> = { GET: 'get', POST: 'create', PUT: 'update', PATCH: 'patch', DELETE: 'delete' };

// The API server's Forbidden message reads: User "x" cannot get resource "pods/log"
// in API group "" in the namespace "prod" (or: at the cluster scope).
const FORBIDDEN = /cannot (\S+) resource "([^"]+)"(?: in API group "([^"]*)")?(?: in the namespace "([^"]*)")?/;

function permissionErrorFrom(body: unknown, method: string): PermissionError | null {
  if (!isObj(body) || body.kind !== 'Status' || body.reason !== 'Forbidden') return null;
  const message = str(body.message);
  const details = isObj(body.details) ? body.details : {};
  const m = FORBIDDEN.exec(message);
  const verb = m?.[1] ?? VERB_BY_METHOD[method.toUpperCase()] ?? 'access';
  let resource = m?.[2] ?? str(details.kind);
  const group = m?.[3] ?? str(details.group);
  if (resource === '') resource = 'the requested resource';
  if (group !== '' && !resource.includes('.') && !resource.includes(' ')) {
    const [base = resource, sub] = resource.split('/');
    resource = `${base}.${group}${sub ? `/${sub}` : ''}`;
  }
  return new PermissionError(message || 'forbidden', verb, resource, m?.[4] ?? '');
}

export async function errorFromResponse(res: Response, method: string, path: string): Promise<ApiError> {
  let body: unknown;
  try {
    body = await res.json();
  } catch {
    body = undefined;
  }
  if (res.status === 403 && path.startsWith('/api/k8s/')) {
    const perm = permissionErrorFrom(body, method);
    if (perm) return perm;
  }
  if (isObj(body) && isObj(body.error)) {
    const e = body.error;
    const after = Number(res.headers.get('Retry-After') || NaN);
    return new ApiError(res.status, str(e.code) || `HTTP${res.status}`, str(e.message), e.retryable === true, Number.isFinite(after) ? after : undefined);
  }
  if (isObj(body) && body.kind === 'Status') {
    return new ApiError(res.status, str(body.reason) || `HTTP${res.status}`, str(body.message));
  }
  return new ApiError(res.status, `HTTP${res.status}`, res.statusText);
}

export const isApiError = (e: unknown): e is ApiError => e instanceof ApiError;
