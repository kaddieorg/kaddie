/* How the Sessions page writes a time or a size. `now` is passed in. */

export type Day = 'Today' | 'Yesterday' | 'Earlier';

/** Which calendar day `at` falls on, seen from `now`, in the browser's time zone. */
export function dayOf(at: number, now: number): Day {
  const midnight = new Date(now);
  midnight.setHours(0, 0, 0, 0);
  if (at >= midnight.getTime()) return 'Today';
  return at >= midnight.getTime() - 864e5 ? 'Yesterday' : 'Earlier';
}

/** "Just now", "6 min ago", "2 hours ago", "14:05" yesterday, "Thu 17 Dec, 14:05" before that. */
export function when(at: number, now: number): string {
  const minutes = Math.round((now - at) / 6e4);
  if (minutes < 1) return 'Just now';
  if (minutes < 60) return `${minutes} min ago`;
  const d = new Date(at);
  const day = dayOf(at, now);
  if (day === 'Today') {
    const hours = Math.floor(minutes / 60);
    return `${hours} ${hours === 1 ? 'hour' : 'hours'} ago`;
  }
  const clock = `${d.getHours()}:${String(d.getMinutes()).padStart(2, '0')}`;
  return day === 'Yesterday' ? clock : `${d.toLocaleDateString('en-GB', { weekday: 'short', day: 'numeric', month: 'short' })}, ${clock}`;
}

/** The day and the time in full: the title of every time in a conversation. */
export const stamp = (at: number): string =>
  new Date(at).toLocaleString('en-GB', { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });

/** A time that stands on its own in a conversation: relative today, in full before that. */
export const whenIn = (at: number, now: number): string => (dayOf(at, now) === 'Today' ? when(at, now) : stamp(at));

export interface Moment {
  /** For the datetime attribute. */
  iso: string;
  title: string;
  text: string;
}

export function momentOf(ts: string | undefined, now: number): Moment | null {
  const at = ts ? Date.parse(ts) : NaN;
  if (Number.isNaN(at)) return null;
  return { iso: new Date(at).toISOString(), title: stamp(at), text: whenIn(at, now) };
}

/** A time to come: "14:05" today, in full on another day. */
export function dueOf(ts: string, now: number): Moment | null {
  const at = momentOf(ts, now);
  if (!at) return null;
  const d = new Date(ts);
  const today = d.toDateString() === new Date(now).toDateString();
  return { ...at, text: today ? `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}` : at.title };
}

/** A size in decimal units: "812 B", "3.4 kB", "64 kB". */
export const kb = (n: number): string => (n < 1000 ? `${n} B` : `${(n / 1000).toFixed(n < 1e4 ? 1 : 0)} kB`);
