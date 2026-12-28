import { cleanup, configure } from '@testing-library/react';
import { afterEach, beforeEach, vi } from 'vitest';

const inBrowser = typeof window !== 'undefined';

// The first test of a file also loads the page's lazy chunk, which can take over the default second on a busy machine.
configure({ asyncUtilTimeout: 4000 });

beforeEach(() => {
  if (!inBrowser) return;
  window.sessionStorage.clear();
  window.localStorage.clear();
  if (!navigator.clipboard) {
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockResolvedValue(undefined) }, configurable: true });
  }
  vi.mocked(navigator.clipboard.writeText).mockClear();
  if (!Element.prototype.scrollIntoView) Element.prototype.scrollIntoView = () => undefined;
  // jsdom has no layout, so nothing is ever resized: an observer that never fires is the honest stand-in.
  if (typeof window.ResizeObserver === 'undefined') {
    window.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
});

afterEach(() => {
  if (inBrowser) cleanup();
  vi.useRealTimers();
});
