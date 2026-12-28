import { useEffect, useRef, useState, type KeyboardEvent } from 'react';

import { PermissionError } from '../api/errors';
import { useOpenChangesByNamespace } from '../feed/count';
import { useData } from '../services';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { useNamespaces } from './useNamespaces';

/**
 * The namespace picker in the band. A button that opens a list you can search. You can pick more
 * than one. What you pick filters the Cluster page and the Feed together.
 */
export function NamespacePicker() {
  const { ns: picked, setNs } = useNamespaces();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const box = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLUListElement>(null);

  const close = (refocus: boolean) => {
    setOpen(false);
    if (refocus) button.current?.focus();
  };
  // A click outside closes it, and so does tabbing out.
  useEffect(() => {
    if (!open) return;
    const away = (e: MouseEvent) => {
      if (!box.current?.contains(e.target as Node)) setOpen(false);
    };
    const esc = (e: globalThis.KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.stopPropagation();
      setOpen(false);
      button.current?.focus();
    };
    document.addEventListener('click', away);
    window.addEventListener('keydown', esc, true);
    return () => {
      document.removeEventListener('click', away);
      window.removeEventListener('keydown', esc, true);
    };
  }, [open]);
  useEffect(() => {
    if (open) input.current?.focus();
  }, [open]);

  const toggle = (n: string) => setNs(picked.includes(n) ? picked.filter((x) => x !== n) : [...picked, n]);
  const drop = (n: string) => {
    toggle(n);
    button.current?.focus();
  };

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open) return;
    const stops = [input.current, ...(list.current?.querySelectorAll('input') ?? [])].filter((x): x is HTMLInputElement => x !== null);
    const at = stops.indexOf(e.target as HTMLInputElement);
    if (e.key === 'Tab') {
      setTimeout(() => {
        if (!box.current?.contains(document.activeElement)) setOpen(false);
      });
    } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      stops[Math.max(0, Math.min(stops.length - 1, at + (e.key === 'ArrowDown' ? 1 : -1)))]?.focus();
    } else if (e.key === 'Enter' && at > 0) {
      e.preventDefault();
      stops[at]?.click();
    } else if (e.key === 'Enter' && at === 0) {
      e.preventDefault();
      if (query.trim() && stops[1]) {
        stops[1].click();
        input.current?.select();
      }
    }
  };

  return (
    <div className="spaces" role="group" aria-label="Namespaces, for the Cluster page and the Feed">
      <div className="nsbox" ref={box} onKeyDown={onKeyDown}>
        <button
          id="nsbtn"
          ref={button}
          type="button"
          className="nsbtn"
          data-do="nsopen"
          aria-expanded={open}
          onClick={() => {
            setQuery('');
            setOpen(!open);
          }}
        >
          {picked.length ? 'Namespaces' : 'All namespaces'}
          <Icon name="down" className="chev" />
        </button>
        {open ? (
          <div className="nspop">
            <label className="nsfind">
              <Icon name="search" />
              <input
                id="nsq"
                ref={input}
                type="text"
                placeholder="Find a namespace"
                aria-label="Find a namespace"
                autoComplete="off"
                spellCheck={false}
                value={query}
                onChange={(e) => {
                  setQuery(e.target.value);
                  if (list.current) list.current.scrollTop = 0;
                }}
              />
            </label>
            <NamespaceList listRef={list} picked={picked} query={query} onToggle={toggle} />
          </div>
        ) : null}
      </div>
      {picked.map((n) => (
        <button key={n} type="button" className="picked" data-do={`nsdrop:${n}`} aria-label={`Remove ${n}`} onClick={() => drop(n)}>
          {n}
          <Icon name="close" />
        </button>
      ))}
      {picked.length > 1 ? (
        <button
          type="button"
          className="clear"
          data-do="nsclear"
          onClick={() => {
            setNs([]);
            close(true);
          }}
        >
          Clear
        </button>
      ) : null}
    </div>
  );
}

function NamespaceList({
  listRef,
  picked,
  query,
  onToggle,
}: {
  listRef: React.RefObject<HTMLUListElement>;
  picked: readonly string[];
  query: string;
  onToggle: (n: string) => void;
}) {
  const read = useResource(useData().namespaces);
  const open = useOpenChangesByNamespace();
  /* What is picked stays listed even when the read did not return it, so it can always be unpicked. */
  const all = [...new Set([...(read.value ?? []), ...picked])].sort();
  const q = query.trim().toLowerCase();
  const rows = all.filter((n) => n.includes(q));
  const denied = read.error instanceof PermissionError;

  return (
    <ul id="nslist" className="nslist" ref={listRef}>
      {rows.map((n) => {
        const count = open[n] ?? 0;
        const words = count ? plural(count, 'open change') : '';
        return (
          <li key={n}>
            <label>
              <input
                type="checkbox"
                data-do={`ns:${n}`}
                checked={picked.includes(n)}
                aria-label={words ? `${n}, ${words}` : n}
                onChange={() => onToggle(n)}
              />
              <code>{n}</code>
              {count ? (
                <span className="nsn" title={words}>
                  {count}
                </span>
              ) : null}
            </label>
          </li>
        );
      })}
      {rows.length === 0 && q ? <li className="none">No namespace is called “{query.trim()}”.</li> : null}
      {rows.length === 0 && !q && read.loading ? <li className="none">Reading namespaces…</li> : null}
      {rows.length === 0 && !q && read.value && !read.error ? <li className="none">There are no namespaces you can list.</li> : null}
      {denied ? <li className="none">You can’t list namespaces in this cluster. Ask for the right to list namespaces.</li> : null}
      {read.error && !denied ? (
        <li className="none">
          Couldn’t read the namespaces.{' '}
          <button type="button" className="obj" onClick={() => void read.refresh()}>
            Retry
          </button>
        </li>
      ) : null}
    </ul>
  );
}
