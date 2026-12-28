import { useCallback, useEffect } from 'react';
import { useLocation, useSearchParams } from 'react-router-dom';

import { NS_PARAM, parseNamespaces } from '../routes';
import { useUiStore } from '../services';
import { useUi } from '../state/ui';
import { placeOf } from './view';

const same = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every((n, i) => n === b[i]);

/**
 * The namespaces picked: one choice for the whole app, filtering the Cluster page, Sessions and the
 * Feed together. Kept in the browser, and in the address of the Cluster page and Sessions (?ns=a,b)
 * so a view can be bookmarked. An address that names namespaces wins over what the browser kept.
 */
export function useNamespaces(): { ns: readonly string[]; setNs: (next: readonly string[]) => void } {
  const ui = useUiStore();
  const ns = useUi(ui, (s) => s.ns);
  const [search, setSearch] = useSearchParams();
  const { view } = placeOf(useLocation().pathname);
  const inAddress = view !== 'settings';
  const fromAddress = search.get(NS_PARAM);

  useEffect(() => {
    if (!inAddress) return;
    if (fromAddress !== null) {
      const want = parseNamespaces(search);
      if (!same(want, ui.get().ns)) ui.set((s) => ({ ...s, ns: want }));
    } else if (ui.get().ns.length > 0) {
      setSearch((q) => (q.set(NS_PARAM, ui.get().ns.join(',')), q), { replace: true });
    }
  }, [inAddress, fromAddress, search, setSearch, ui]);

  const setNs = useCallback(
    (next: readonly string[]) => {
      const sorted = [...next].sort();
      ui.set((s) => ({ ...s, ns: sorted }));
      if (inAddress) {
        setSearch(
          (q) => {
            if (sorted.length > 0) q.set(NS_PARAM, sorted.join(','));
            else q.delete(NS_PARAM);
            return q;
          },
          { replace: true },
        );
      }
    },
    [inAddress, setSearch, ui],
  );
  return { ns, setNs };
}
