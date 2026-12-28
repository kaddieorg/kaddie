import { useEffect, useRef, useState, type KeyboardEvent } from 'react';
import { useNavigate } from 'react-router-dom';

import logo from '../assets/kaddie-logo-horizontal-color-on-dark.svg';
import { findMatches, type FindMatch } from '../cluster/find';
import { routes, type AppRoute, type ObjectKey } from '../routes';
import { useData, useServices, useUiStore } from '../services';
import { useResource } from '../state/resource';
import { isNarrow, useUi } from '../state/ui';
import { Icon } from '../ui/Icon';
import type { IconName } from '../ui/icons';
import { plural } from '../ui/words';
import type { Place } from './view';

/** The top bar: logo, the two pages, the find box, the cluster's name and the gear. */
export function TopBar({ place, barRef }: { place: Place; barRef: React.RefObject<HTMLElement> }) {
  const ui = useUiStore();
  const ns = useUi(ui, (s) => s.ns);
  const lastSession = useUi(ui, (s) => s.lastSession);
  const settingsPage = useUi(ui, (s) => s.settingsPage);
  const clusterName = (useResource(useData().config).value as { clusterName?: string } | undefined)?.clusterName;
  return (
    <header id="top" ref={barRef}>
      <img className="logo" src={logo} alt="Kaddie" width={160} height={36} />
      <nav aria-label="Main">
        <NavButton id="nav-map" title="Cluster" icon="map" to={routes.cluster({ ns })} current={place.view === 'cluster'} act="go:cluster">
          <span data-short="Cluster">Cluster</span>
        </NavButton>
        {/* The Sessions button comes back to the session you had open. */}
        <NavButton
          id="nav-sessions"
          title="Sessions"
          icon="chats"
          to={lastSession ? routes.session(lastSession) : routes.sessions({ ns })}
          current={place.view === 'sessions'}
          act="sessions"
        >
          <span>Sessions</span>
        </NavButton>
      </nav>
      <FindBox />
      {clusterName ? (
        <span className="cluster">
          <b>{clusterName}</b>
        </span>
      ) : null}
      {/* Settings: the gear. It comes back to the Settings page you were on. */}
      <NavButton
        id="nav-settings"
        className="ticon"
        title="Settings"
        label="Settings"
        icon="settings"
        to={routes.settings(settingsPage)}
        current={place.view === 'settings'}
        act="settings"
      />
    </header>
  );
}

function NavButton(p: {
  id: string;
  title: string;
  icon: IconName;
  to: AppRoute;
  current: boolean;
  act: string;
  className?: string;
  label?: string;
  children?: React.ReactNode;
}) {
  const navigate = useNavigate();
  return (
    <button
      id={p.id}
      type="button"
      className={p.className}
      title={p.title}
      aria-label={p.label}
      aria-current={p.current ? 'page' : undefined}
      data-do={p.act}
      onClick={() => navigate(p.to)}
    >
      <Icon name={p.icon} />
      {p.children}
    </button>
  );
}

/** Find an object or a namespace by name. `/` focuses it from anywhere outside a text field. */
function FindBox() {
  const navigate = useNavigate();
  const { clusterPage, data, ui } = useServices();
  const input = useRef<HTMLInputElement>(null);
  const [query, setQuery] = useState('');
  const [shown, setShown] = useState(false);
  const [hit, setHit] = useState(0);
  const [phone, setPhone] = useState(() => window.innerWidth < 640);
  const q = query.trim();
  /* While something is typed, the box follows the cluster's reads, so matches appear as soon as they land. */
  useResource(q ? data.cluster.resource : null);
  const matches: FindMatch[] = q ? findMatches(q) : [];
  const at = Math.min(hit, Math.max(0, matches.length - 1));

  useEffect(() => {
    const slash = (e: globalThis.KeyboardEvent) => {
      const t = e.target as Element | null;
      if (e.key !== '/' || e.metaKey || e.ctrlKey || e.altKey || t?.closest?.('input,textarea,select,dialog')) return;
      e.preventDefault();
      input.current?.focus();
    };
    const resize = () => setPhone(window.innerWidth < 640);
    document.addEventListener('keydown', slash);
    window.addEventListener('resize', resize);
    return () => {
      document.removeEventListener('keydown', slash);
      window.removeEventListener('resize', resize);
    };
  }, []);

  const pick = (m: FindMatch) => {
    setQuery('');
    input.current?.blur();
    /* On a narrow screen the drawer lies over the page this leads to. */
    if (isNarrow()) ui.set((s) => ({ ...s, drawer: null }));
    /* The address names the object, so the view found can be bookmarked. A namespace is flown to and leaves the
       filter alone, unless the filter would hide it. */
    /* An object is flown to by the page, from the address, and ringed because the address says so. A namespace
       has no address of its own, so the engine is asked directly. */
    if (m.kind !== 'Namespace') navigate(routes.cluster({ ns: ui.get().ns, object: m.id as ObjectKey }), { state: { ring: true } });
    else {
      navigate(routes.cluster({ ns: ui.get().ns }));
      clusterPage.engine().fly({ namespace: m.id, ring: true });
    }
  };
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (matches.length) setHit((at + (e.key === 'ArrowDown' ? 1 : matches.length - 1)) % matches.length);
    } else if (e.key === 'Enter' && matches[at]) {
      pick(matches[at]);
    } else if (e.key === 'Escape') {
      setQuery('');
      input.current?.blur();
    }
  };

  const open = shown && q !== '';
  return (
    <div className="find">
      <Icon name="search" />
      <input
        id="find"
        ref={input}
        role="combobox"
        aria-expanded={open}
        aria-controls="found"
        aria-autocomplete="list"
        aria-activedescendant={open && matches.length ? `f${at}` : undefined}
        aria-label="Find an object or a namespace"
        placeholder={phone ? 'Find' : 'Find an object'}
        autoComplete="off"
        value={query}
        onChange={(e) => {
          setHit(0);
          setQuery(e.target.value);
        }}
        onFocus={() => setShown(true)}
        onBlur={() => setTimeout(() => setShown(false), 120)}
        onKeyDown={onKeyDown}
      />
      <kbd>/</kbd>
      <ul id="found" role="listbox" aria-label="Matches" hidden={!open}>
        {matches.map((m, n) => (
          <li
            key={m.id}
            role="option"
            id={`f${n}`}
            aria-selected={n === at}
            data-id={m.id}
            onPointerDown={(e) => {
              e.preventDefault();
              pick(m);
            }}
          >
            <code>{m.label}</code>
            <small>{m.kind}</small>
            {m.fed ? (
              <b className="fm" title={`${plural(m.fed, 'item')} in the Feed`}>
                {m.fed}
              </b>
            ) : null}
          </li>
        ))}
        {open && matches.length === 0 ? <li className="none">Nothing in this cluster has that name.</li> : null}
      </ul>
    </div>
  );
}
