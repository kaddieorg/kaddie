import { useEffect, useReducer, useRef, useState, useSyncExternalStore } from 'react';

import { ApiError } from '../api/errors';

/* One thing the app reads from the server and keeps: a list, an object, a config.
   The rules every read on every page follows:
     - A refresh is silent. The last value stays on screen until the new one replaces it; a read never
       goes back to "loading" once it has a value.
     - A failed refresh keeps the value and records the error and when the value was read, so the
       region can say "Couldn't refresh. Showing what was read at {time}." with Retry.
     - It reads only while something on screen uses it, polls only while the tab is visible, and
       reads at once when the tab becomes visible again. */

export const toApiError = (e: unknown): ApiError => (e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed'));

export interface ReadState<T> {
  /** The last value read. Undefined until the first read succeeds. */
  value: T | undefined;
  /** Why the newest read failed. Null once a read succeeds again. */
  error: ApiError | null;
  /** When `value` was read, in epoch milliseconds. */
  readAt: number | null;
  /** When the first read began, while there is still no value and no error. */
  waitingSince: number | null;
}

export interface ResourceOptions {
  /** Milliseconds between reads while in use and visible. Omit for a value that is read once and on demand. */
  pollMs?: () => number;
  /** A value once read stays: a new subscriber does not read it again. `refresh` still does. */
  keep?: boolean;
  now?: () => number;
}

export class Resource<T> {
  private state: ReadState<T> = { value: undefined, error: null, readAt: null, waitingSince: null };
  private readonly listeners = new Set<() => void>();
  private inFlight: AbortController | null = null;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private readonly now: () => number;

  constructor(
    private readonly read: (signal: AbortSignal) => Promise<T>,
    private readonly opts: ResourceOptions = {},
  ) {
    this.now = opts.now ?? Date.now;
  }

  get = (): ReadState<T> => this.state;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    if (this.listeners.size === 1) this.start();
    return () => {
      this.listeners.delete(listener);
      if (this.listeners.size === 0) this.stop();
    };
  };

  /** Reads now. The value on screen stays until the answer arrives. */
  refresh = (): Promise<void> => {
    this.inFlight?.abort();
    clearTimeout(this.timer);
    const ctl = new AbortController();
    this.inFlight = ctl;
    if (this.state.value === undefined && this.state.waitingSince === null) {
      this.put({ ...this.state, error: null, waitingSince: this.now() });
    }
    return this.read(ctl.signal).then(
      (value) => {
        if (ctl.signal.aborted) return;
        this.put({ value, error: null, readAt: this.now(), waitingSince: null });
        this.settle(ctl);
      },
      (e: unknown) => {
        if (ctl.signal.aborted) return;
        this.put({ ...this.state, error: toApiError(e), waitingSince: null });
        this.settle(ctl);
      },
    );
  };

  /** Replaces the value without a read, after a write whose answer is the new value. */
  set(value: T): void {
    this.put({ value, error: null, readAt: this.now(), waitingSince: null });
  }

  private settle(ctl: AbortController): void {
    if (this.inFlight === ctl) this.inFlight = null;
    this.schedule();
  }

  private put(next: ReadState<T>): void {
    this.state = next;
    for (const l of [...this.listeners]) l();
  }

  /**
   * Waits until there is a value or an error, for a caller that wants the answer and not a new read. It starts a
   * read only when nothing is using the resource, so it never cuts short one that another part of the app waits for.
   */
  answered(signal: AbortSignal): Promise<void> {
    if (this.state.value !== undefined || (this.listeners.size > 0 && this.state.error)) return Promise.resolve();
    return new Promise((resolve, reject) => {
      let off: (() => void) | null = null;
      const done = () => {
        off?.();
        signal.removeEventListener('abort', cancel);
      };
      const cancel = () => {
        done();
        reject(signal.reason);
      };
      signal.addEventListener('abort', cancel);
      off = this.subscribe(() => {
        if (this.state.value === undefined && !this.state.error) return;
        done();
        resolve();
      });
    });
  }

  private start(): void {
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', this.onVisibility);
    if (!this.opts.keep || this.state.value === undefined) void this.refresh();
  }

  private stop(): void {
    if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', this.onVisibility);
    clearTimeout(this.timer);
    this.inFlight?.abort();
    this.inFlight = null;
    if (this.state.waitingSince !== null) this.state = { ...this.state, waitingSince: null };
  }

  private schedule(): void {
    clearTimeout(this.timer);
    const ms = this.opts.pollMs?.();
    if (!ms || this.listeners.size === 0 || hidden()) return;
    this.timer = setTimeout(() => void this.refresh(), ms);
  }

  private onVisibility = (): void => {
    if (hidden()) clearTimeout(this.timer);
    else if (this.opts.pollMs && !this.inFlight) void this.refresh();
  };
}

const hidden = (): boolean => typeof document !== 'undefined' && document.visibilityState === 'hidden';

/** Resources that differ by a key (one per session, per object), made on first use and kept. */
export function resourceFamily<K extends string, T>(make: (key: K) => Resource<T>): (key: K) => Resource<T> {
  const made = new Map<K, Resource<T>>();
  return (key) => {
    let r = made.get(key);
    if (!r) {
      r = make(key);
      made.set(key, r);
    }
    return r;
  };
}

/** No loading indicator for the first 200 ms of a read. */
export const LOADING_DELAY_MS = 200;
/** After this long, the region says what is still being read. */
export const SLOW_AFTER_MS = 10_000;

export interface ReadView<T> extends ReadState<T> {
  /** True from 200 ms into a first read until it answers: the time to show a placeholder. */
  loading: boolean;
  /** True from 10 s into a first read: the time to add "Still reading …". */
  slow: boolean;
  refresh: () => Promise<void>;
}

const NOTHING: ReadState<never> = { value: undefined, error: null, readAt: null, waitingSince: null };
const nothing = () => NOTHING;
const unsubscribed = () => () => undefined;
const noRead = () => Promise.resolve();

/** A null resource is one that is not wanted yet: it reads nothing and has no value. */
export function useResource<T>(resource: Resource<T> | null): ReadView<T> {
  const state: ReadState<T> = useSyncExternalStore(resource?.subscribe ?? unsubscribed, resource?.get ?? nothing);
  const [age, setAge] = useState<'new' | 'loading' | 'slow'>('new');
  const since = state.waitingSince;
  useEffect(() => {
    if (since === null) {
      setAge('new');
      return;
    }
    const elapsed = Date.now() - since;
    setAge(elapsed >= SLOW_AFTER_MS ? 'slow' : elapsed >= LOADING_DELAY_MS ? 'loading' : 'new');
    const timers = [
      setTimeout(() => setAge((a) => (a === 'new' ? 'loading' : a)), Math.max(0, LOADING_DELAY_MS - elapsed)),
      setTimeout(() => setAge('slow'), Math.max(0, SLOW_AFTER_MS - elapsed)),
    ];
    return () => timers.forEach(clearTimeout);
  }, [since]);
  const waiting = since !== null;
  return { ...state, loading: waiting && age !== 'new', slow: waiting && age === 'slow', refresh: resource?.refresh ?? noRead };
}

/** Several resources at once, for a row per item. Each is read and polled as `useResource` does. */
export function useResources<T>(resources: readonly (Resource<T> | null)[]): (ReadState<T> | null)[] {
  const [, changed] = useReducer((n: number) => n + 1, 0);
  const latest = useRef(resources);
  latest.current = resources;
  const key = resources.map((r) => (r ? idOf(r) : 0)).join();
  useEffect(() => {
    const offs = latest.current.map((r) => r?.subscribe(changed));
    changed();
    return () => offs.forEach((off) => off?.());
  }, [key]);
  return resources.map((r) => r?.get() ?? null);
}

const ids = new WeakMap<object, number>();
let lastId = 0;
const idOf = (o: object): number => {
  let id = ids.get(o);
  if (!id) ids.set(o, (id = ++lastId));
  return id;
};
