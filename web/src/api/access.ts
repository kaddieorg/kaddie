import { useEffect, useRef, useState } from 'react';

import type { AccessCheck } from './k8s';
import { isApiError, type ApiError } from './errors';
import { useServices } from '../services';
import type { TokenStore } from '../auth/tokens';

export type AccessState =
  | { status: 'checking' }
  | { status: 'allowed' }
  | { status: 'denied' }
  /** `failed` is why the review could not be made, when it was made. */
  | { status: 'unknown'; error: string; failed?: ApiError };

const TTL_MS = 60_000;

interface Entry {
  at: number;
  promise: Promise<boolean>;
}
interface Cache {
  owner: string | null;
  entries: Map<string, Entry>;
}
const caches = new WeakMap<TokenStore, Cache>();

function cacheFor(tokens: TokenStore): Cache {
  let c = caches.get(tokens);
  if (!c) {
    c = { owner: tokens.idToken(), entries: new Map() };
    caches.set(tokens, c);
  }
  if (c.owner !== tokens.idToken()) {
    c.owner = tokens.idToken();
    c.entries.clear();
  }
  return c;
}

const accessKey = (c: AccessCheck): string =>
  [c.verb, c.group ?? '', c.resource, c.subresource ?? '', c.namespace ?? '', c.name ?? ''].join('|');

/** `attempt` asks again after a failed review: a failure is never kept. */
export function useAccess(check: AccessCheck | null, attempt = 0): AccessState {
  const { tokens, k8s } = useServices();
  const key = check ? accessKey(check) : '';
  const checkRef = useRef(check);
  checkRef.current = check;
  const [state, setState] = useState<AccessState>({ status: 'checking' });
  useEffect(() => {
    const current = checkRef.current;
    if (!current) return;
    let live = true;
    setState({ status: 'checking' });
    const cache = cacheFor(tokens);
    let entry = cache.entries.get(key);
    if (!entry || Date.now() - entry.at > TTL_MS) {
      const promise = k8s.canI(current);
      entry = { at: Date.now(), promise };
      cache.entries.set(key, entry);
      promise.catch(() => cache.entries.delete(key));
    }
    entry.promise.then(
      (allowed) => live && setState({ status: allowed ? 'allowed' : 'denied' }),
      (e: unknown) =>
        live &&
        setState({ status: 'unknown', error: isApiError(e) ? `${e.code}: ${e.message}` : 'the review failed', ...(isApiError(e) ? { failed: e } : {}) }),
    );
    return () => {
      live = false;
    };
  }, [key, tokens, k8s, attempt]);
  return check ? state : { status: 'unknown', error: 'no check' };
}
