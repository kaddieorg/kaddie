import { useData } from '../services';
import { useResource, type ReadView } from '../state/resource';
import type { SessionPages } from '../data/sessionList';
import type { ListFilter } from './list';
import { useMe } from './useChange';

export interface SessionListRead {
  read: ReadView<SessionPages>;
  loadMore: () => void;
  remove: (id: string) => void;
  refresh: () => void;
}

/** The pages of the list under one filter. "Yours" waits for the name of the person signed in. */
export function useSessionList(filter: ListFilter): SessionListRead {
  const data = useData();
  const me = useMe();
  const list = filter !== 'mine' ? data.sessionList(filter, '') : me ? data.sessionList(filter, me) : null;
  const read = useResource(list?.pages ?? null);
  return { read, loadMore: () => list?.loadMore(), remove: (id) => list?.remove(id), refresh: () => void list?.pages.refresh() };
}
