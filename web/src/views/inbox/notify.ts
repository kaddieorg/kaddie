/**
 * Local browser notifications (ui §6.1). Nothing is sent anywhere. The text is
 * built only from counts and fixed words: notification text is drawn by the
 * operating system, outside the Text component's escaping, so no field the
 * model or a session could have written ever reaches it.
 */
export type NotifyPermission = 'unsupported' | NotificationPermission;

export function notifyPermission(): NotifyPermission {
  return typeof Notification === 'undefined' ? 'unsupported' : Notification.permission;
}

export async function requestNotifyPermission(): Promise<NotifyPermission> {
  if (typeof Notification === 'undefined') return 'unsupported';
  try {
    return await Notification.requestPermission();
  } catch {
    return Notification.permission;
  }
}

export function notifyNew(proposals: number, findings: number): void {
  if (notifyPermission() !== 'granted') return;
  const parts: string[] = [];
  if (proposals > 0) parts.push(`${proposals} new ${proposals === 1 ? 'proposal' : 'proposals'} waiting for you`);
  if (findings > 0) parts.push(`${findings} new ${findings === 1 ? 'finding' : 'findings'}`);
  if (parts.length === 0) return;
  try {
    new Notification('Kaddie', { body: parts.join(', '), tag: 'kaddie-inbox' });
  } catch {
    // A browser that refuses a page-created notification just shows none.
  }
}
