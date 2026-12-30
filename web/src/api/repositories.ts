/* Whether Kaddie can read the registered git repositories, for Settings, Repositories: GET /api/repositories. */
import type { ApiClient } from './client';
import { arr, obj, str } from './decode';

export interface RepositoryHealth {
  name: string;
  /** The credentials Secret has a key for the repository's host. */
  credential: boolean;
  tipReadable: boolean;
  /** The commit at the tip of the target branch. Empty when it can't be read. */
  tipSHA: string;
  /** Why the tip can't be read: a kaddie-tools reason code, and its sentence. */
  reason: string;
  message: string;
}

export interface RepositoriesHealth {
  /** The name of the git credentials Secret. */
  credentialsSecret: string;
  /** When kaddie-tools read the tips, in epoch milliseconds. */
  readAt: number;
  repositories: RepositoryHealth[];
}

export function repositoriesHealthOf(body: unknown): RepositoriesHealth {
  const o = obj(body);
  return {
    credentialsSecret: str(o.credentialsSecret),
    readAt: Date.parse(str(o.readAt)),
    repositories: arr(o.repositories)
      .map(obj)
      .map((r) => ({
        name: str(r.name),
        credential: r.credential === true,
        tipReadable: r.tipReadable === true,
        tipSHA: str(r.tipSHA),
        reason: str(r.reason),
        message: str(r.message),
      })),
  };
}

export const repositoriesApi = (api: ApiClient) => ({
  health: (signal?: AbortSignal): Promise<RepositoriesHealth> => api.get<unknown>('/api/repositories', signal ? { signal } : {}).then(repositoriesHealthOf),
});
export type RepositoriesApi = ReturnType<typeof repositoriesApi>;
