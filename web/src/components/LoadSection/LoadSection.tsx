import type { ReactNode } from 'react';

import type { Load } from '../../hooks/useLoad';
import { ErrorNotice } from '../ErrorNotice';

interface Props<T> {
  load: Load<T>;
  /** What the read was for: "read the dependents". */
  doing: string;
  loading?: string;
  onRetry?: () => void;
  children: (value: T) => ReactNode;
}

/** The three states of a read: a busy line, the error, or what the read returned. */
export function LoadSection<T>({ load, doing, loading = 'Loading…', onRetry, children }: Props<T>) {
  if (load.status === 'loading') return <p role="status" aria-busy="true">{loading}</p>;
  if (load.status === 'error') return <ErrorNotice error={load.error} doing={doing} {...(onRetry ? { onRetry } : {})} />;
  return <>{children(load.value)}</>;
}
