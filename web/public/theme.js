/* Applies the stored theme before first paint. The Content Security Policy forbids an inline script,
   so this is a file of its own, loaded from <head>. src/prefs/theme.ts writes the value. */
try {
  var t = window.localStorage.getItem('kaddie-theme');
  if (t === 'light' || t === 'dark') document.documentElement.dataset.theme = t;
} catch {
  /* No storage: the device's setting decides. */
}
