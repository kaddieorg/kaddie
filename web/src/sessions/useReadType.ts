import type { ProposalView } from '../api/exec';
import { useData } from '../services';
import { useResource } from '../state/resource';
import { addedReadType, droppedReadType, patchesReadRole, requestsOf, type NamedView } from './changeWords';

const needsRole = ({ proposal }: ProposalView): boolean => proposal.spec.type === 'Git' && requestsOf(proposal).some(patchesReadRole);

/**
 * The same changes, with the type on each Git change that lets Kaddie read one more, or stops it reading one. The
 * server names it for an Api change only. `known` is false until the read role that it is worked out from has answered.
 */
export function useReadTypes(views: readonly ProposalView[]): { views: NamedView[]; known: boolean } {
  const data = useData();
  const needed = views.some(needsRole);
  const role = useResource(needed ? data.readRole : null);
  const rules = role.value?.rules;
  return {
    views: views.map((view) => {
      if (!rules) return view;
      const readType = addedReadType(view.proposal, rules);
      const removedType = droppedReadType(view.proposal, rules);
      return readType ? { ...view, readType } : removedType ? { ...view, removedType } : view;
    }),
    known: !needed || role.value !== undefined || role.error !== null,
  };
}

/** The same for one change. A view that isn't there stays as it is. */
export function useReadType(view: ProposalView | null | undefined): { view: NamedView | null | undefined; known: boolean } {
  const { views, known } = useReadTypes(view ? [view] : []);
  return { view: views[0] ?? view, known };
}
