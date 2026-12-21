import { useId, useRef, useState, type FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';

import { ApiError } from '../../api/errors';
import type { ResourceType } from '../../api/resources';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Text } from '../../components/Text';
import { routes } from '../../routes';
import { useResourcesApi } from '../../services';
import { parseSearch, resolveSearch } from './model';

const HELP = 'Write "kind namespace/name" or "kind/name", for example "pod prod/web-1" or "node/worker-1".';

/** Finds an object by kind and name, resolving the kind through discovery. */
export function ResourceSearch() {
  const resources = useResourcesApi();
  const navigate = useNavigate();
  const id = useId();
  const [text, setText] = useState('');
  const [problem, setProblem] = useState('');
  const [error, setError] = useState<ApiError | null>(null);
  const [busy, setBusy] = useState(false);
  const types = useRef<ResourceType[] | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setProblem('');
    setError(null);
    const q = parseSearch(text);
    if (!q) {
      setProblem(HELP);
      return;
    }
    setBusy(true);
    try {
      types.current ??= await resources.types();
      const r = resolveSearch(q, types.current);
      if (!r.ok) setProblem(r.reason);
      else navigate(routes.resource(r.target));
    } catch (err) {
      setError(err instanceof ApiError ? err : new ApiError(0, 'Unknown', 'discovery failed'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form role="search" aria-label="Find an object" className="resource-search" onSubmit={(e) => void submit(e)}>
      <label htmlFor={`${id}-q`}>Find an object</label>
      <input id={`${id}-q`} type="search" value={text} placeholder="pod prod/web-1" onChange={(e) => setText(e.target.value)} />
      <button type="submit" disabled={busy || text.trim() === ''}>
        Go
      </button>
      {problem ? (
        <p role="note" className="muted">
          <Text value={problem} />
        </p>
      ) : null}
      {error ? <ErrorNotice error={error} doing="read the cluster's kinds" /> : null}
    </form>
  );
}
