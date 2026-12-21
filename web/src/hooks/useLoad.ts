import { useCallback, useEffect, useState } from 'react';

import { ApiError } from '../api/errors';

export type Load<T> = { status: 'loading' } | { status: 'ready'; value: T } | { status: 'error'; error: ApiError };

export const toApiError = (e: unknown): ApiError => (e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed'));

export function useLoad<T>(read: (signal: AbortSignal) => Promise<T>): { state: Load<T>; reload: () => void } {
  const [state, setState] = useState<Load<T>>({ status: 'loading' });
  const [n, setN] = useState(0);
  useEffect(() => {
    const ctl = new AbortController();
    setState({ status: 'loading' });
    read(ctl.signal).then(
      (value) => !ctl.signal.aborted && setState({ status: 'ready', value }),
      (e: unknown) => !ctl.signal.aborted && setState({ status: 'error', error: toApiError(e) }),
    );
    return () => ctl.abort();
  }, [read, n]);
  const reload = useCallback(() => setN((x) => x + 1), []);
  return { state, reload };
}
