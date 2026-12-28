import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../api/errors';
import { Resource } from './resource';

const setVisibility = (state: 'visible' | 'hidden') => {
  Object.defineProperty(document, 'visibilityState', { value: state, configurable: true });
  document.dispatchEvent(new Event('visibilitychange'));
};

describe('Resource', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    setVisibility('visible');
  });
  afterEach(() => setVisibility('visible'));

  it('reads nothing until something uses it, and stops polling when nothing does', async () => {
    const read = vi.fn().mockResolvedValue('a');
    const r = new Resource(read, { pollMs: () => 1000 });
    await vi.advanceTimersByTimeAsync(5000);
    expect(read).not.toHaveBeenCalled();
    const stop = r.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(0);
    expect(read).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1000);
    expect(read).toHaveBeenCalledTimes(2);
    stop();
    await vi.advanceTimersByTimeAsync(5000);
    expect(read).toHaveBeenCalledTimes(2);
  });

  it('a refresh is silent: the value stays while the next read is in flight', async () => {
    let answer!: (v: string) => void;
    const read = vi
      .fn()
      .mockResolvedValueOnce('first')
      .mockImplementationOnce(() => new Promise<string>((resolve) => (answer = resolve)));
    const r = new Resource<string>(read);
    r.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(0);
    expect(r.get()).toMatchObject({ value: 'first', error: null, waitingSince: null });
    const second = r.refresh();
    expect(r.get()).toMatchObject({ value: 'first', waitingSince: null });
    answer('second');
    await second;
    expect(r.get().value).toBe('second');
  });

  it('a failed refresh keeps the last value and says when it was read', async () => {
    let now = 1000;
    const read = vi.fn().mockResolvedValueOnce('kept').mockRejectedValueOnce(new ApiError(503, 'Unavailable', 'try later'));
    const r = new Resource<string>(read, { now: () => now });
    r.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(0);
    now = 9000;
    await r.refresh();
    expect(r.get()).toMatchObject({ value: 'kept', readAt: 1000 });
    expect(r.get().error?.code).toBe('Unavailable');
    read.mockResolvedValueOnce('fresh');
    await r.refresh();
    expect(r.get()).toMatchObject({ value: 'fresh', error: null, readAt: 9000 });
  });

  it('a first read that fails has an error and no value, and is no longer waiting', async () => {
    const r = new Resource<string>(vi.fn().mockRejectedValue(new Error('boom')));
    r.subscribe(() => undefined);
    expect(r.get().waitingSince).not.toBeNull();
    await vi.advanceTimersByTimeAsync(0);
    expect(r.get()).toMatchObject({ value: undefined, waitingSince: null });
    expect(r.get().error?.status).toBe(0);
  });

  it('pauses polling while the tab is hidden and reads at once when it is visible again', async () => {
    const read = vi.fn().mockResolvedValue('a');
    const r = new Resource(read, { pollMs: () => 1000 });
    r.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(0);
    expect(read).toHaveBeenCalledTimes(1);
    setVisibility('hidden');
    await vi.advanceTimersByTimeAsync(10_000);
    expect(read).toHaveBeenCalledTimes(1);
    setVisibility('visible');
    await vi.advanceTimersByTimeAsync(0);
    expect(read).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1000);
    expect(read).toHaveBeenCalledTimes(3);
  });

  it('a caller that wants only the answer waits for the read in flight and does not cut it short', async () => {
    let answer!: (v: string) => void;
    const read = vi.fn().mockImplementation(() => new Promise<string>((resolve) => (answer = resolve)));
    const r = new Resource<string>(read);
    const got = vi.fn();
    void r.answered(new AbortController().signal).then(got);
    r.subscribe(() => undefined);
    void r.answered(new AbortController().signal).then(got);
    expect(read).toHaveBeenCalledTimes(1);
    answer('a');
    await vi.advanceTimersByTimeAsync(0);
    expect(got).toHaveBeenCalledTimes(2);
    await r.answered(new AbortController().signal);
    expect(read).toHaveBeenCalledTimes(1);
  });

  it('an answer that arrives after a newer read began is dropped', async () => {
    const answers: ((v: string) => void)[] = [];
    const r = new Resource<string>(() => new Promise<string>((resolve) => answers.push(resolve)));
    r.subscribe(() => undefined);
    const newer = r.refresh();
    answers[1]!('new');
    await newer;
    answers[0]!('old');
    await vi.advanceTimersByTimeAsync(0);
    expect(r.get().value).toBe('new');
  });
});
