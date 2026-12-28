import { useCallback } from 'react';

import { useServices } from '../services';
import type { DrawerTab } from '../state/ui';

const focusSoon = (id: string) => requestAnimationFrame(() => document.getElementById(id)?.focus());

/**
 * Opens the drawer on a tab, switches tabs, or closes it. Focus goes where the work is, and back to
 * the button that opened it. Which tab is open is kept in the browser (state/ui.ts); nothing is read.
 */
export function useDrawer(): { open: (tab: DrawerTab) => void; close: () => void } {
  const { ui, feed } = useServices();
  const open = useCallback(
    (tab: DrawerTab) => {
      ui.set((s) => ({ ...s, drawer: tab }));
      focusSoon(tab === 'ask' ? 'msg' : 'tab-feed');
    },
    [ui],
  );
  const close = useCallback(() => {
    const was = ui.get().drawer;
    ui.set((s) => ({ ...s, drawer: null }));
    // Closing the drawer lets go of the card picked in the Feed, so nothing stays ringed with the Feed out of sight.
    feed.ui.set((s) => (s.pick ? { ...s, pick: null } : s));
    if (was) focusSoon(`${was}btn`);
  }, [ui, feed]);
  return { open, close };
}
