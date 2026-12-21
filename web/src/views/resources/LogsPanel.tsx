import { useEffect, useId, useState } from 'react';

import { ApiError } from '../../api/errors';
import { clampTail, MAX_TAIL_LINES, type KubeObject, type ResourceAddress } from '../../api/resources';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Text } from '../../components/Text';
import { useResourcesApi } from '../../services';

const MAX_KEPT_LINES = 5000;
const DEFAULT_TAIL = 200;

export function containersOf(pod: KubeObject): string[] {
  const names = (v: unknown): string[] =>
    Array.isArray(v) ? v.flatMap((c) => (typeof c === 'object' && c !== null && typeof (c as { name?: unknown }).name === 'string' ? [(c as { name: string }).name] : [])) : [];
  return [...names(pod.spec?.containers), ...names(pod.spec?.initContainers)];
}

const lastLines = (text: string): string => {
  const lines = text.split('\n');
  return lines.length <= MAX_KEPT_LINES ? text : lines.slice(-MAX_KEPT_LINES).join('\n');
};

/** The viewer's own pods/log: tail, container, previous and follow. No download, no aggregation across pods. */
export function LogsPanel({ target, pod }: { target: ResourceAddress; pod: KubeObject }) {
  const resources = useResourcesApi();
  const ids = useId();
  const containers = containersOf(pod);
  const [container, setContainer] = useState(containers[0] ?? '');
  const [tail, setTail] = useState(DEFAULT_TAIL);
  const [previous, setPrevious] = useState(false);
  const [follow, setFollow] = useState(false);
  const [text, setText] = useState('');
  const [error, setError] = useState<ApiError | null>(null);
  const [loading, setLoading] = useState(true);
  const [n, setN] = useState(0);
  const { group, version, resource, namespace, name } = target;

  useEffect(() => {
    const ctl = new AbortController();
    setText('');
    setError(null);
    setLoading(true);
    const run = async () => {
      const res = await resources.logs(
        { group, version, resource, namespace, name },
        { ...(container ? { container } : {}), tailLines: tail, previous, follow: follow && !previous },
        ctl.signal,
      );
      if (!res.body) {
        setText(await res.text());
        return;
      }
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let acc = '';
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        acc = lastLines(acc + dec.decode(value, { stream: true }));
        if (!ctl.signal.aborted) setText(acc);
        setLoading(false);
      }
      acc += dec.decode();
      if (!ctl.signal.aborted) setText(lastLines(acc));
    };
    run().then(
      () => !ctl.signal.aborted && setLoading(false),
      (e: unknown) => {
        if (ctl.signal.aborted) return;
        setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the log could not be read'));
        setLoading(false);
      },
    );
    return () => ctl.abort();
  }, [resources, group, version, resource, namespace, name, container, tail, previous, follow, n]);

  return (
    <section aria-label="Logs">
      <h2>Logs</h2>
      <div className="log-controls">
        {containers.length > 1 ? (
          <>
            <label htmlFor={`${ids}-container`}>Container</label>
            <select id={`${ids}-container`} value={container} onChange={(e) => setContainer(e.target.value)}>
              {containers.map((c) => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
            </select>
          </>
        ) : null}
        <label htmlFor={`${ids}-tail`}>Tail lines (at most {MAX_TAIL_LINES})</label>
        <input
          id={`${ids}-tail`}
          type="number"
          min={1}
          max={MAX_TAIL_LINES}
          value={tail}
          onChange={(e) => setTail(clampTail(Number(e.target.value)))}
        />
        <label>
          <input type="checkbox" checked={previous} onChange={(e) => setPrevious(e.target.checked)} /> Previous container
        </label>
        <label>
          <input type="checkbox" checked={follow && !previous} disabled={previous} onChange={(e) => setFollow(e.target.checked)} /> Follow
        </label>
        <button type="button" onClick={() => setN((x) => x + 1)}>
          Reload
        </button>
      </div>
      {error ? <ErrorNotice error={error} doing="read the log" onRetry={() => setN((x) => x + 1)} /> : null}
      {loading && !error ? <p aria-busy="true">Reading the log…</p> : null}
      {!error && !loading && text === '' ? <p className="muted">The log is empty.</p> : null}
      {text ? <Text value={text} block className="log-text" /> : null}
    </section>
  );
}
