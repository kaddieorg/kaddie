import { createContext, useContext, useEffect, useMemo, useSyncExternalStore, type ReactNode } from 'react';

import { ApiError } from '../../api/errors';
import type { ExecApi } from '../../api/exec';
import type { LiveProposal } from '../../api/k8s';
import { useExecApi } from '../../services';
import type { Reason } from '../HighRiskFlag';
import { riskReasons } from '../../views/proposals/model';

export type LiveState =
  | { status: 'loading' }
  | { status: 'live'; proposal: LiveProposal; risk: { highRisk: boolean; reasons: Reason[] } }
  | { status: 'gone' }
  | { status: 'forbidden'; error: ApiError }
  | { status: 'error'; error: ApiError };

const LOADING: LiveState = { status: 'loading' };
const REFRESH_MS = 30_000;

class LiveProposalStore {
  private readonly states = new Map<string, LiveState>();
  private readonly inflight = new Set<string>();
  private readonly listeners = new Set<() => void>();

  constructor(private readonly exec: ExecApi) {}

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  };

  get(name: string): LiveState {
    return this.states.get(name) ?? LOADING;
  }

  ensure(name: string): void {
    if (!this.states.has(name)) void this.load(name);
  }

  async load(name: string): Promise<void> {
    if (this.inflight.has(name)) return;
    this.inflight.add(name);
    let next: LiveState;
    try {
      const v = await this.exec.getProposal(name);
      next = { status: 'live', proposal: v.proposal, risk: { highRisk: v.highRisk, reasons: riskReasons(v) } };
    } catch (e) {
      const err = e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed');
      next = err.status === 404 ? { status: 'gone' } : err.status === 403 ? { status: 'forbidden', error: err } : { status: 'error', error: err };
    } finally {
      this.inflight.delete(name);
    }
    this.states.set(name, next);
    for (const fn of [...this.listeners]) fn();
  }

  refreshAll(): void {
    for (const name of this.states.keys()) void this.load(name);
  }
}

const Ctx = createContext<LiveProposalStore | null>(null);

export function LiveProposalsProvider({ children }: { children: ReactNode }) {
  const exec = useExecApi();
  const store = useMemo(() => new LiveProposalStore(exec), [exec]);
  useEffect(() => {
    const t = setInterval(() => store.refreshAll(), REFRESH_MS);
    return () => clearInterval(t);
  }, [store]);
  return <Ctx.Provider value={store}>{children}</Ctx.Provider>;
}

export function useLiveProposal(name: string): { state: LiveState; refresh: () => void } {
  const store = useContext(Ctx);
  if (!store) throw new Error('useLiveProposal outside LiveProposalsProvider');
  useEffect(() => store.ensure(name), [store, name]);
  const state = useSyncExternalStore(store.subscribe, () => store.get(name));
  return { state, refresh: () => void store.load(name) };
}
