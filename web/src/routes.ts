declare const appRouteBrand: unique symbol;
export type AppRoute = string & { readonly [appRouteBrand]: true };

const route = (path: string): AppRoute => path as AppRoute;
const seg = (s: string) => encodeURIComponent(s);

function withQuery(path: string, params: Record<string, string | number | undefined>): AppRoute {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== '') q.set(k, String(v));
  }
  const s = q.toString();
  return route(s ? `${path}?${s}` : path);
}

declare const objectKeyBrand: unique symbol;
/**
 * One Kubernetes object, as the Cluster page and every link to it name it:
 * `group/Kind/namespace/name`. The group is empty for the core group and the
 * namespace is empty for a cluster-scoped object. None of the four parts can
 * hold a slash, so the key splits back without escaping.
 */
export type ObjectKey = string & { readonly [objectKeyBrand]: true };

export interface ObjectParts {
  group: string;
  kind: string;
  namespace: string;
  name: string;
}

export const objectKey = (o: ObjectParts): ObjectKey => `${o.group}/${o.kind}/${o.namespace}/${o.name}` as ObjectKey;

export function parseObjectKey(key: string | null | undefined): ObjectParts | null {
  const parts = (key ?? '').split('/');
  if (parts.length !== 4) return null;
  const [group = '', kind = '', namespace = '', name = ''] = parts;
  return kind && name ? { group, kind, namespace, name } : null;
}

export const SETTINGS_PAGES = ['general', 'triggers', 'scope', 'repos', 'tools', 'limits', 'system'] as const;
export type SettingsPage = (typeof SETTINGS_PAGES)[number];
export const isSettingsPage = (s: string | undefined): s is SettingsPage => SETTINGS_PAGES.includes(s as SettingsPage);

/** The query keys the Cluster page keeps in its address, so a view can be bookmarked. */
export const NS_PARAM = 'ns';
export const OBJECT_PARAM = 'object';
/** On a session: the change to bring into view. */
export const CHANGE_PARAM = 'change';
/** On Settings, Triggers: the trigger to show. */
export const TRIGGER_PARAM = 'trigger';

export const parseNamespaces = (search: URLSearchParams): string[] =>
  (search.get(NS_PARAM) ?? '')
    .split(',')
    .filter((n) => n !== '')
    .sort();

export const routes = {
  /** The Cluster page: the home page. `ns` is the namespace choice, `object` the object whose dependency graph is shown. */
  cluster: (q: { ns?: readonly string[]; object?: ObjectKey } = {}) =>
    withQuery('/cluster', { [NS_PARAM]: q.ns?.join(','), [OBJECT_PARAM]: q.object }),
  sessions: (q: { ns?: readonly string[] } = {}) => withQuery('/sessions', { [NS_PARAM]: q.ns?.join(',') }),
  session: (id: string, q: { change?: string } = {}) => withQuery(`/sessions/${seg(id)}`, { [CHANGE_PARAM]: q.change }),
  settings: (page: SettingsPage, q: { trigger?: string } = {}) => withQuery(`/settings/${page}`, { [TRIGGER_PARAM]: q.trigger }),
};

export const CALLBACK_PATH = '/auth/callback';

export function safeReturnTo(value: string | null | undefined): string {
  if (!value || !value.startsWith('/') || value.startsWith('//') || value.startsWith('/\\')) return '/';
  if (value === CALLBACK_PATH || value.startsWith(`${CALLBACK_PATH}?`)) return '/';
  return value;
}
