import { createContext, useContext, type ReactNode } from 'react';

import { ApiClient, type FetchFn } from './api/client';
import { execApi, type ExecApi } from './api/exec';
import { k8sApi, type K8sApi } from './api/k8s';
import { policyApi, type PolicyApi } from './api/policy';
import { resourcesApi, type ResourcesApi } from './api/resources';
import { sessionsApi, type SessionsApi } from './api/sessions';
import { AuthController } from './auth/controller';
import { TokenStore } from './auth/tokens';

export interface Services {
  tokens: TokenStore;
  auth: AuthController;
  api: ApiClient;
  sessions: SessionsApi;
  k8s: K8sApi;
  exec: ExecApi;
  resources: ResourcesApi;
  policy: PolicyApi;
}

export interface ServiceOptions {
  storage?: Storage | null;
  fetchFn?: FetchFn;
  navigate?: (url: string) => void;
  origin?: () => string;
  now?: () => number;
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
  return { tokens, auth, api, sessions: sessionsApi(api), k8s, exec: execApi(api), resources: resourcesApi(api, k8s), policy: policyApi(api) };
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
export function useK8sApi(): K8sApi {
  return useServices().k8s;
}
export function useExecApi(): ExecApi {
  return useServices().exec;
}
export function useResourcesApi(): ResourcesApi {
  return useServices().resources;
}
export function usePolicyApi(): PolicyApi {
  return useServices().policy;
}
