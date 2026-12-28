/* The Logs and YAML reader: a dialog on the right of the window. It reads the pod's log and the object with the
   viewer's own token when it opens; nothing it shows is kept after it closes. Log lines and YAML reach the page
   only as text. */
import { useEffect, useMemo, useRef, useState, type MouseEvent, type ReactNode } from 'react';
import { createPortal } from 'react-dom';

import { PermissionError, type ApiError } from '../../api/errors';
import { MAX_TAIL_LINES, type ResourceAddress, type ResourcesApi } from '../../api/resources';
import { Text } from '../../components/Text/Text';
import type { ObjectKey } from '../../routes';
import { useResourcesApi } from '../../services';
import { Resource, useResource, type ReadView } from '../../state/resource';
import { Icon } from '../../ui/Icon';
import type { ClusterModel } from '../model';
import { askLogLine, failedLine, forbiddenLine, READER, stillReadingLine } from '../words';
import { addressOf, lineTone, logLines, noLogsLine, readerPods, readerSubject, usesSecret, yamlLines, type ReaderSubject } from './subject';

export type ReaderTab = 'logs' | 'yaml';

export interface Reading {
  what: ReaderTab;
  object: ObjectKey;
  /** A new number for every opening, so that nothing carries over from the last. */
  turn: number;
}

interface Props {
  reading: Reading | null;
  model: ClusterModel | null;
  onClose: () => void;
  onAsk: (message: string) => void;
}

export function Reader({ reading, model, onClose, onAsk }: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  const open = reading !== null && model !== null && readerSubject(model, reading.object) !== null;

  useEffect(() => {
    const d = dialog.current!;
    if (open && !d.open) {
      opener.current = document.activeElement as HTMLElement | null;
      d.showModal();
    } else if (!open && d.open) d.close();
  }, [open]);

  /* The card that held the button may have been drawn again while the reader was open. */
  const closed = () => {
    onClose();
    const from = opener.current;
    opener.current = null;
    if (!from || from.isConnected || !from.dataset.do) return;
    document.querySelector<HTMLElement>(`[data-do="${CSS.escape(from.dataset.do)}"]`)?.focus();
  };

  const onClick = (e: MouseEvent) => {
    if (e.target === dialog.current) dialog.current.close();
  };

  /* At the end of the body, so that it follows the drawer in reading order. */
  return createPortal(
    <dialog id="reader" ref={dialog} aria-label={READER.label} onClose={closed} onClick={onClick}>
      {open && <Opened key={reading.turn} reading={reading} model={model} onClose={() => dialog.current?.close()} onAsk={onAsk} />}
    </dialog>,
    document.body,
  );
}

function Opened({ reading, model, onClose, onAsk }: { reading: Reading; model: ClusterModel; onClose: () => void; onAsk: (message: string) => void }) {
  /* What was opened stays named if it leaves the cluster while it is being read. */
  const [subject] = useState<ReaderSubject>(() => readerSubject(model, reading.object)!);
  const object = model.objects.get(subject.object.key) ?? subject.object;
  const pods = readerPods(model, object, Date.now());
  const [tab, setTab] = useState(reading.what);
  const [picked, setPicked] = useState(() => subject.pod ?? (pods.find((p) => p.notReady) ?? pods[0])?.object.key ?? null);
  const [container, setContainer] = useState<string | null>(null);
  const [filter, setFilter] = useState('');
  const pod = (pods.find((p) => p.object.key === picked) ?? pods[0])?.object ?? null;

  const resources = useResourcesApi();
  const log = useLog(resources, tab === 'logs' && pod ? addressOf(model, pod) : null, container);
  const yaml = useYaml(resources, tab === 'yaml' ? addressOf(model, object) : null);

  const q = filter.toLowerCase();
  const shown = log.lines?.filter((line) => line.toLowerCase().includes(q));
  const tabs = [
    ['logs', READER.logs],
    ['yaml', READER.yaml],
  ] as const;

  return (
    <>
      <header>
        <h2>
          <Text value={object.name} />
        </h2>
        <div className="seg" role="group" aria-label={READER.what}>
          {tabs.map(([key, label]) => (
            <button key={key} type="button" data-do={`read:${key}`} aria-pressed={tab === key} onClick={() => setTab(key)}>
              {label}
            </button>
          ))}
        </div>
        <button type="button" className="btn quiet icon" data-do="closeread" aria-label={READER.close} onClick={onClose}>
          <Icon name="close" />
        </button>
      </header>
      {tab === 'logs' ? (
        <>
          <div className="bar">
            <label>
              {READER.pod}
              <select id="rpod" value={pod?.key ?? ''} onChange={(e) => (setPicked(e.target.value as ObjectKey), setContainer(null))}>
                {pods.map(({ object: p, status }) => (
                  <option key={p.key} value={p.key}>
                    {`${p.name} (${status})`}
                  </option>
                ))}
              </select>
            </label>
            {log.containers.length > 1 && (
              <label>
                {READER.container}
                <select id="rcontainer" value={log.container ?? ''} onChange={(e) => setContainer(e.target.value)}>
                  {log.containers.map((name) => (
                    <option key={name} value={name}>
                      {name}
                    </option>
                  ))}
                </select>
              </label>
            )}
            <label>
              {READER.filter}
              <input id="rq" value={filter} autoComplete="off" placeholder={READER.filterHint} onChange={(e) => setFilter(e.target.value)} />
            </label>
          </div>
          <Lines read={log.read} what="logs">
            {shown?.length ? (
              <>
                {log.lines!.length >= MAX_TAIL_LINES && <p className="none">{READER.capped}</p>}
                <pre>
                  {shown.map((line, i) => (
                    <span key={i} className={lineTone(line)}>
                      {line}
                      <button type="button" data-do={`askline:${i}`} onClick={() => onAsk(askLogLine(object.name, line))}>
                        {READER.ask}
                      </button>
                    </span>
                  ))}
                </pre>
              </>
            ) : (
              (shown || !pod) && <p className="none">{filter ? READER.noMatch : noLogsLine(model, object, pod)}</p>
            )}
          </Lines>
        </>
      ) : (
        <>
          <p className="note">{usesSecret(model, object) ? READER.secretNote : READER.liveNote}</p>
          <Lines read={yaml.read} what="the YAML">
            {yaml.lines && (
              <pre>
                {yaml.lines.map((line, i) => (
                  <span key={i}>{line}</span>
                ))}
              </pre>
            )}
          </Lines>
        </>
      )}
    </>
  );
}

/** The body of the reader: what was read, "Reading…" while it is on its way, or what could not be read. */
function Lines({ read, what, children }: { read: ReadView<unknown>; what: string; children: ReactNode }) {
  const error = read.value === undefined ? read.error : null;
  return (
    <div className="lines">
      {error ? (
        <Failed error={error} what={what} retry={read.refresh} />
      ) : read.value === undefined && read.loading ? (
        <p className="none" role="status">
          {read.slow ? stillReadingLine(what) : READER.reading}
        </p>
      ) : (
        children
      )}
    </div>
  );
}

function Failed({ error, what, retry }: { error: ApiError; what: string; retry: () => Promise<void> }) {
  if (error instanceof PermissionError) {
    return (
      <p className="none" role="status">
        <Text value={forbiddenLine(error.verb, error.resource, error.namespace)} />
      </p>
    );
  }
  return (
    <p className="none" role="status">
      {failedLine(what)}{' '}
      <button type="button" className="btn small" data-do="retry" onClick={() => void retry()}>
        Retry
      </button>
    </p>
  );
}

/** Kubernetes answers 400 for the log of a container that has not started. */
const notStarted = (e: unknown) => e instanceof Error && /is waiting to start/.test(e.message);

function useLog(resources: ResourcesApi, address: ResourceAddress | null, picked: string | null) {
  const at = address ? `${address.namespace}/${address.name}` : '';
  // eslint-disable-next-line react-hooks/exhaustive-deps -- `at` stands for the address, which is a new object on every draw.
  const podRead = useMemo(() => address && new Resource((signal) => resources.get(address, signal)), [resources, at]);
  const pod = useResource(podRead);
  const spec = pod.value?.spec?.containers;
  const containers = Array.isArray(spec) ? spec.map((c) => String((c as { name?: unknown }).name ?? '')) : [];
  const usual = pod.value?.metadata?.annotations as Record<string, string> | undefined;
  const container = picked ?? usual?.['kubectl.kubernetes.io/default-container'] ?? containers[0] ?? null;
  const ready = pod.value !== undefined;
  const logRead = useMemo(
    () =>
      address && ready
        ? new Resource(async (signal) => {
            try {
              const res = await resources.logs(address, { ...(containers.length > 1 && container ? { container } : {}), tailLines: MAX_TAIL_LINES, previous: false, follow: false }, signal);
              return logLines(await res.text());
            } catch (e) {
              if (notStarted(e)) return [];
              throw e;
            }
          })
        : null,
    // eslint-disable-next-line react-hooks/exhaustive-deps -- as above.
    [resources, at, ready, container],
  );
  const logs = useResource(logRead);
  /* Until the pod is read, its read is the one that is waited for, or that failed. */
  const read: ReadView<unknown> = ready ? logs : pod;
  return { read, lines: logs.value, containers, container };
}

function useYaml(resources: ResourcesApi, address: ResourceAddress | null) {
  const at = address ? `${address.group}/${address.resource}/${address.namespace}/${address.name}` : '';
  // eslint-disable-next-line react-hooks/exhaustive-deps -- `at` stands for the address.
  const source = useMemo(() => address && new Resource(async (signal) => yamlLines(await resources.get(address, signal))), [resources, at]);
  const read = useResource(source);
  return { read, lines: read.value };
}
