/* The reads of the Cluster page, all through /api/k8s as the signed-in person. The kube proxy passes on the
   query string and the Accept header (pkg/ui/proxy/kube.go), so the API server's metadata-only and Table
   forms work with no backend change. Answers come back unparsed: cluster/parse.ts is the boundary.
   Secrets are refused here as well as by the proxy. */
import type { ApiClient } from './client';
import { objectApiPath } from './resources';
import { ApiError } from './errors';
import { arr, obj, str } from './decode';

/** `meta`: PartialObjectMetadataList. `table`: the server's printed columns, each row with its metadata. */
export type ListForm = 'meta' | 'table' | 'full';

const ACCEPT: Record<ListForm, string> = {
  meta: 'application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1,application/json',
  table: 'application/json;as=Table;g=meta.k8s.io;v=v1,application/json',
  full: 'application/json',
};

export const PAGE_LIMIT = 500;

export interface ListTarget {
  group: string;
  version: string;
  resource: string;
  /** Empty for a list across the cluster. */
  namespace: string;
}

const METRICS = { group: 'metrics.k8s.io', version: 'v1beta1', resource: 'pods' };

export const clusterApi = (api: ApiClient) => {
  const list = async (
    target: ListTarget,
    form: ListForm,
    onPage: (body: unknown) => void,
    signal: AbortSignal,
  ): Promise<void> => {
    if (target.group === '' && target.resource === 'secrets') throw new ApiError(403, 'Forbidden', 'secrets are never read');
    let token: string | undefined;
    do {
      const body = await api.get<unknown>(objectApiPath(target), {
        query: { limit: PAGE_LIMIT, continue: token, includeObject: form === 'table' ? 'Metadata' : undefined },
        headers: { Accept: ACCEPT[form] },
        signal,
      });
      onPage(body);
      token = str(obj(obj(body).metadata).continue) || undefined;
    } while (token);
  };
  return {
    list,
    podMetrics: async (namespace: string, signal: AbortSignal): Promise<unknown[]> =>
      arr(obj(await api.get<unknown>(objectApiPath({ ...METRICS, namespace }), { signal })).items),
  };
};
export type ClusterApi = ReturnType<typeof clusterApi>;
