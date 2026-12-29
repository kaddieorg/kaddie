import { useId } from 'react';

import { useAccess } from '../api/access';
import type { AccessCheck } from '../api/k8s';

/* Apply and Dismiss both end in kaddie-ui recording the outcome with the person's own token, a PUT of
   sreproposals/{name}/status. Apply sends the change's requests first, so someone who may not record would
   change the cluster and leave the change looking open. */
export const CAN_ACT: AccessCheck = { verb: 'update', group: 'kaddie.org', resource: 'sreproposals', subresource: 'status', namespace: 'kaddie-system' };

/**
 * Apply and Dismiss are off for someone who may not record a change's outcome. `denied` is true only when the
 * review said no: while it is under way, or could not be made, the server decides, as for the controls on Settings.
 */
export function useMayAct(): { denied: boolean; whyId: string } {
  const whyId = useId();
  return { denied: useAccess(CAN_ACT).status === 'denied', whyId };
}

/** Why Apply and Dismiss are off, once for both buttons of a change and once for every card of the Feed. */
export function NotAllowed({ id, to = 'apply or dismiss changes' }: { id: string; to?: string }) {
  return (
    <p className="soft" id={id}>
      You aren’t allowed to {to} (update sreproposals/status).
    </p>
  );
}
