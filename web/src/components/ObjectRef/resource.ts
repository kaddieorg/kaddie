import { objectKey, routes, type AppRoute } from '../../routes';

export interface ObjectRefFields {
  /** The API group; empty or absent for the core group. */
  apiGroup?: string;
  kind: string;
  /** Empty or absent for a cluster-scoped object. */
  namespace?: string;
  name: string;
}

/** Where an object's name leads: the Cluster page, showing only what that object depends on. */
export function objectRoute(f: ObjectRefFields, ns: readonly string[] = []): AppRoute {
  return routes.cluster({ ns, object: objectKey({ group: f.apiGroup ?? '', kind: f.kind, namespace: f.namespace ?? '', name: f.name }) });
}

/** `namespace/name`, or the name alone for a cluster-scoped object. */
export function objectLabel(f: ObjectRefFields): string {
  return f.namespace ? `${f.namespace}/${f.name}` : f.name;
}
