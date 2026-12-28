/* The two numbers the frame takes from the Feed. */
import { useData, useServices } from '../services';
import { useResource } from '../state/resource';
import { useUi } from '../state/ui';
import { inNamespaces, openByNamespace } from './feed';
import { useFeed } from './useFeed';

/**
 * The number on Feed, on its button and on its tab (#n, #n2): every card the Feed holds for the namespaces
 * picked, the same number as on its All tab. Null, shown as nothing, until every source has answered once.
 */
export function useFeedCount(): number | null {
  const { ui } = useServices();
  const namespaces = useUi(ui, (s) => s.ns);
  const { items, ready } = useFeed();
  return ready ? items.filter((i) => inNamespaces(i, namespaces)).length : null;
}

/**
 * Per namespace, how many open changes touch it, for the namespace picker.
 */
export function useOpenChangesByNamespace(): Readonly<Record<string, number>> {
  const data = useData();
  const proposals = useResource(data.proposals).value;
  const expiry = useResource(data.config).value?.proposalExpirySeconds ?? 0;
  return openByNamespace(proposals ?? [], expiry, Date.now());
}
