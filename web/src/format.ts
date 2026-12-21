export function formatTime(ts: string): string {
  const d = new Date(ts);
  return Number.isNaN(d.getTime()) ? ts : d.toLocaleString();
}

export const formatInt = (n: number): string => n.toLocaleString('en-US');

export function utf8Length(s: string): number {
  let n = 0;
  for (const ch of s) {
    const cp = ch.codePointAt(0) ?? 0;
    n += cp < 0x80 ? 1 : cp < 0x800 ? 2 : cp < 0x10000 ? 3 : 4;
  }
  return n;
}

export const DAY_MS = 86_400_000;

/** How long ago `iso` was, to the largest whole unit: 5s, 3m, 2h, 4d. Null when it is not a time. */
export function formatAge(iso: string | undefined, now: number): string | null {
  const t = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(t)) return null;
  const s = Math.max(0, Math.round((now - t) / 1000));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < DAY_MS / 1000) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / (DAY_MS / 1000))}d`;
}
