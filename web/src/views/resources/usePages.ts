import { useCallback, useEffect, useRef, useState } from 'react';

import { ApiError } from '../../api/errors';

export interface Page<T> {
  items: T[];
  next?: string | undefined;
}

export interface Pages<T> {
  items: T[];
  loading: boolean;
  error: ApiError | null;
  hasMore: boolean;
  more: () => void;
  reload: () => void;
}

/** One list read page by page with a continue token, restarting when `fetchPage` changes. */
export function usePages<T>(fetchPage: (token: string | undefined, signal: AbortSignal) => Promise<Page<T>>): Pages<T> {
  const [items, setItems] = useState<T[]>([]);
  const [next, setNext] = useState<string | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<ApiError | null>(null);
  const [n, setN] = useState(0);
  const [wanted, setWanted] = useState<{ token: string | undefined; n: number } | null>(null);
  const abort = useRef<AbortController | null>(null);

  useEffect(() => {
    setItems([]);
    setNext(undefined);
    setWanted({ token: undefined, n });
  }, [fetchPage, n]);

  useEffect(() => {
    if (!wanted) return;
    const ctl = new AbortController();
    abort.current = ctl;
    setLoading(true);
    setError(null);
    fetchPage(wanted.token, ctl.signal).then(
      (p) => {
        if (ctl.signal.aborted) return;
        setItems((prev) => (wanted.token === undefined ? p.items : [...prev, ...p.items]));
        setNext(p.next || undefined);
        setLoading(false);
      },
      (e: unknown) => {
        if (ctl.signal.aborted) return;
        setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed'));
        setLoading(false);
      },
    );
    return () => ctl.abort();
  }, [wanted, fetchPage]);

  const more = useCallback(() => {
    if (next) setWanted((w) => ({ token: next, n: w?.n ?? 0 }));
  }, [next]);
  const reload = useCallback(() => setN((x) => x + 1), []);
  return { items, loading, error, hasMore: next !== undefined, more, reload };
}
