import { createContext, useContext, type ReactNode } from 'react';

import { ApiClient, type FetchFn } from './api/client';
import { clusterApi } from './api/cluster';
import { eventsApi } from './api/events';
import { execApi, type ExecApi } from './api/exec';
import { k8sApi, type K8sApi } from './api/k8s';
import { repositoriesApi } from './api/repositories';
import { resourcesApi, type ResourcesApi } from './api/resources';
import { sessionsApi, type SessionsApi } from './api/sessions';
import { toolsApi } from './api/tools';
import { AuthController } from './auth/controller';
import { createClusterMemory, type ClusterMemory } from './cluster/memory';
import { TokenStore } from './auth/tokens';
import { createData, type Data } from './data';
import { createFeedMemory, type FeedMemory } from './feed/memory';
import type { Store } from './state/store';
import { createUiStore, forgetUi, type UiState } from './state/ui';

export interface Services {
  tokens: TokenStore;
  auth: AuthController;
  api: ApiClient;
  sessions: SessionsApi;
  k8s: K8sApi;
  exec: ExecApi;
  resources: ResourcesApi;
  /** Every read the app shares between pages. */
  data: Data;
  /** What the person has open: the drawer, the namespace choice, the toast. */
  ui: Store<UiState>;
  /** What the person has done in the Feed: the tab, the picked and pinned card, the scroll place. */
  feed: FeedMemory;
  /** The Cluster page as the person left it. */
  clusterPage: ClusterMemory;
}

export interface ServiceOptions {
  storage?: Storage | null;
  fetchFn?: FetchFn;
  navigate?: (url: string) => void;
  origin?: () => string;
  now?: () => number;
  /** The window's width when the app starts: it decides whether the drawer starts open. */
  width?: number;
}

export function createServices(opts: ServiceOptions = {}): Services {
  const storage = opts.storage === undefined ? window.sessionStorage : opts.storage;
  const tokens = new TokenStore(storage);
  const api = new ApiClient(tokens, opts.fetchFn);
  const auth = new AuthController({
    tokens,
    storage,
    ...(opts.fetchFn ? { fetchFn: opts.fetchFn } : {}),
    ...(opts.navigate ? { navigate: opts.navigate } : {}),
    ...(opts.origin ? { origin: opts.origin } : {}),
    ...(opts.now ? { now: opts.now } : {}),
  });
  const k8s = k8sApi(api);
  const exec = execApi(api);
  const sessions = sessionsApi(api);
  const resources = resourcesApi(api, k8s);
  const width = opts.width ?? window.innerWidth;
  const ui = createUiStore(storage, width);
  const feed = createFeedMemory();
  const clusterPage = createClusterMemory();
  tokens.subscribe(() => {
    if (tokens.signedOutReason() !== 'signed-out') return;
    forgetUi(ui, storage, width);
    feed.forget();
    clusterPage.forget();
  });
  return {
    tokens,
    auth,
    api,
    sessions,
    k8s,
    exec,
    resources,
    data: createData({ auth, k8s, exec, sessions, resources, events: eventsApi(api), cluster: clusterApi(api), tools: toolsApi(api), repositories: repositoriesApi(api) }),
    ui,
    feed,
    clusterPage,
  };
}

const ServicesContext = createContext<Services | null>(null);

export function ServicesProvider({ services, children }: { services: Services; children: ReactNode }) {
  return <ServicesContext.Provider value={services}>{children}</ServicesContext.Provider>;
}

export function useServices(): Services {
  const s = useContext(ServicesContext);
  if (!s) throw new Error('useServices outside ServicesProvider');
  return s;
}

export const useApi = () => useServices().api;
export function useSessionsApi(): SessionsApi {
  return useServices().sessions;
}
export function useExecApi(): ExecApi {
  return useServices().exec;
}
export function useResourcesApi(): ResourcesApi {
  return useServices().resources;
}
export const useData = (): Data => useServices().data;
export const useUiStore = (): Store<UiState> => useServices().ui;
