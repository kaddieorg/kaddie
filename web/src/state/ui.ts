import type { SettingsPage } from '../routes';
import { createStore, useStore, type Store } from './store';

/* What the person has open, kept in the browser and nowhere else. No server stores any of it.
   The drawer's tab, the namespace choice and the page to come back to survive a reload and a new
   sign-in (sessionStorage), so a 401 in the middle of work returns the person to what they had. */

export type DrawerTab = 'feed' | 'ask';

export interface Toast {
  text: string;
  /** One button on the toast: its label and what it does. */
  action?: { label: string; run: () => void };
  /** Changes with every toast, so the same words said twice still show twice. */
  n: number;
}

export interface UiState {
  /** Which tab of the drawer is in front. Null is closed. The Sessions page shows no drawer but keeps this. */
  drawer: DrawerTab | null;
  /** The namespaces picked, A to Z. Empty means all. One choice for the Cluster page, Sessions and the Feed. */
  ns: readonly string[];
  /** The conversation open in the Ask Kaddie tab of the drawer. Null is a new one. */
  askSession: string | null;
  /** What is typed and not sent, per message box: the drawer's and the Sessions page's. Kept so a sign-in in the middle loses nothing. */
  drafts: { readonly ask: string; readonly sessions: string };
  /** The Settings page the gear comes back to. */
  settingsPage: SettingsPage;
  /** The session the Sessions button comes back to. */
  lastSession: string | null;
  toast: Toast | null;
}

/** From this width the drawer sits beside the page and starts open on the Feed. Narrower, it lies over the page and starts closed. */
export const DRAWER_BESIDE_PX = 1100;
export const isNarrow = (): boolean => window.innerWidth < DRAWER_BESIDE_PX;

const KEY = 'kaddie.ui';
type Kept = Pick<UiState, 'drawer' | 'ns' | 'settingsPage' | 'lastSession' | 'askSession' | 'drafts'>;

function restore(storage: Storage | null): Partial<Kept> {
  try {
    const v: unknown = JSON.parse(storage?.getItem(KEY) ?? 'null');
    if (typeof v !== 'object' || v === null) return {};
    const k = v as Record<string, unknown>;
    const out: Partial<Kept> = {};
    if (k.drawer === 'feed' || k.drawer === 'ask' || k.drawer === null) out.drawer = k.drawer;
    if (Array.isArray(k.ns)) out.ns = k.ns.filter((n): n is string => typeof n === 'string').sort();
    if (typeof k.settingsPage === 'string') out.settingsPage = k.settingsPage as SettingsPage;
    if (typeof k.lastSession === 'string') out.lastSession = k.lastSession;
    if (typeof k.askSession === 'string') out.askSession = k.askSession;
    const d = k.drafts as Record<string, unknown> | null | undefined;
    if (d && typeof d.ask === 'string' && typeof d.sessions === 'string') out.drafts = { ask: d.ask, sessions: d.sessions };
    return out;
  } catch {
    return {};
  }
}

const fresh = (width: number): UiState => ({
  drawer: width >= DRAWER_BESIDE_PX ? 'feed' : null,
  ns: [],
  askSession: null,
  drafts: { ask: '', sessions: '' },
  settingsPage: 'general',
  lastSession: null,
  toast: null,
});

export function createUiStore(storage: Storage | null, width: number): Store<UiState> {
  const store = createStore<UiState>({ ...fresh(width), ...restore(storage) });
  store.subscribe(() => {
    const { drawer, ns, settingsPage, lastSession, askSession, drafts } = store.get();
    try {
      storage?.setItem(KEY, JSON.stringify({ drawer, ns, settingsPage, lastSession, askSession, drafts } satisfies Kept));
    } catch {
      // A full or refused store only costs the restore after a reload.
    }
  });
  return store;
}

/** Signing out forgets what was open and what was typed, so the next person at this browser starts clean. An expired sign-in does not. */
export function forgetUi(store: Store<UiState>, storage: Storage | null, width: number): void {
  store.set(() => fresh(width));
  storage?.removeItem(KEY);
}

let toasts = 0;
/** Says one line at the bottom of the window for six seconds. */
export function say(store: Store<UiState>, text: string, action?: Toast['action']): void {
  store.set((s) => ({ ...s, toast: { text, n: ++toasts, ...(action ? { action } : {}) } }));
}

export const useUi = <U>(store: Store<UiState>, select: (s: UiState) => U): U => useStore(store, select);
