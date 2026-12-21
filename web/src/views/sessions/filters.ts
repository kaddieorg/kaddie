import type { ObjectRefData } from '../../api/types';
import type { SessionFilterKey } from '../../routes';

export const FILTER_LABELS: Record<SessionFilterKey, string> = {
  source: 'Source',
  trigger: 'Trigger',
  triggerInstance: 'Trigger instance',
  requestedBy: 'Requested by',
  namespace: 'Namespace',
  object: 'Object',
  proposal: 'Proposal',
  from: 'Started from',
  to: 'Started until',
};

export function objectFilterError(v: string): string | null {
  if (v === '') return null;
  const parts = v.split('/');
  if (parts.length !== 4 || !parts[1] || !parts[3]) {
    return 'Write the object as apiGroup/kind/namespace/name, with a kind and a name, for example apps/Deployment/prod/web or /Pod/prod/web-1.';
  }
  return null;
}

export function toLocalInput(iso: string | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const p = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

export function fromLocalInput(v: string): string {
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? '' : d.toISOString();
}

/** The `object` session filter for an object: apiGroup/kind/namespace/name. */
export const objectFilter = (o: Pick<ObjectRefData, 'apiGroup' | 'kind' | 'namespace' | 'name'>): string => `${o.apiGroup}/${o.kind}/${o.namespace}/${o.name}`;
