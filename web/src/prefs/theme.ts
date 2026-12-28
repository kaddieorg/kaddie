/* Light, dark, or the device's setting. Picked on Settings, General and kept in this browser under
   localStorage 'kaddie-theme'. No attribute on <html> means the device decides (prefers-color-scheme).
   public/theme.js applies the stored choice before first paint; this module is the only other reader
   and the only writer. It is the one file allowed to touch localStorage (see eslint.config.js): the
   value is a display preference, never a token. */
export type ThemeChoice = 'system' | 'light' | 'dark';

const KEY = 'kaddie-theme';

export function readTheme(): ThemeChoice {
  try {
    const t = window.localStorage.getItem(KEY);
    return t === 'light' || t === 'dark' ? t : 'system';
  } catch {
    return 'system';
  }
}

export function applyTheme(choice: ThemeChoice): void {
  const root = document.documentElement;
  if (choice === 'system') delete root.dataset.theme;
  else root.dataset.theme = choice;
}

export function saveTheme(choice: ThemeChoice): void {
  applyTheme(choice);
  try {
    window.localStorage.setItem(KEY, choice);
  } catch {
    // Private windows can refuse storage. The choice then lasts until the page is closed.
  }
}
