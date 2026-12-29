/* Settings, Read access: which kinds there are, which Kaddie can read, and which it can ask for. */
import type { RbacRule } from '../api/k8s';
import type { ResourceType } from '../api/resources';
import type { Mark } from '../data/ownership';
import { isUndecided } from '../sessions/change';
import { removedTypeOf } from '../sessions/changeWords';
import type { PageChange } from './waiting';

/* The only subresource a Kaddie tool reads. Discovery lists no subresource, so it is the one fixed row. */
const POD_LOGS = { group: '', resource: 'pods/log', kind: 'Pod logs' };

export interface KindRow {
  group: string;
  resource: string;
  kind: string;
  read: boolean;
  /** Kaddie can't ask for a change to it: a person edits the role. */
  byHand: boolean;
  /** The change for this kind that is still to land, so that no second one is asked for. `review`: a person has yet to decide on it. */
  request: { name: string; sessionId: string; review: boolean } | null;
}

export type ScopeTab = 'all' | 'yes' | 'no';

export const kindKey = (group: string, resource: string): string => `${group}/${resource}`;

/**
 * The read-role rule (pkg/proposal/readrole.go), which propose_read checks before it drafts anything: Secrets,
 * every subresource, every RBAC type, and kaddie.org types other than sreproposals are never asked for.
 */
export const isByHand = (group: string, resource: string): boolean =>
  resource === 'secrets' || resource.includes('/') || group === 'rbac.authorization.k8s.io' || (group === 'kaddie.org' && resource !== 'sreproposals');

const names = (list: readonly string[] | undefined, value: string): boolean => !!list && (list.includes(value) || list.includes('*'));

/* A rule for named objects only does not give Kaddie the kind. */
export function canRead(rules: readonly RbacRule[], group: string, resource: string): boolean {
  const verb = resource.includes('/') ? 'get' : 'list';
  return rules.some((r) => !r.resourceNames?.length && names(r.apiGroups, group) && names(r.resources, resource) && names(r.verbs, verb));
}

function requestsByKind(changes: readonly PageChange[]): Map<string, KindRow['request']> {
  const out = new Map<string, KindRow['request']>();
  for (const { view, stage } of changes) {
    const type = view.readType ?? removedTypeOf(view);
    const key = type ? kindKey(type.group, type.resource) : '';
    if (key && !out.has(key)) out.set(key, { name: view.proposal.metadata.name, sessionId: view.proposal.spec.sessionId ?? '', review: isUndecided(stage) });
  }
  return out;
}

/**
 * One row per type that can be listed (discovery, subresources left out), and pods/log. Groups by name with the
 * core group first, rows by resource. `changes` are those of the page, newest first.
 */
export function kindRows(types: readonly ResourceType[], rules: readonly RbacRule[], changes: readonly PageChange[]): KindRow[] {
  const requests = requestsByKind(changes);
  return [...types.filter((t) => t.listable), POD_LOGS]
    .map(({ group, resource, kind }) => ({
      group,
      resource,
      kind,
      read: canRead(rules, group, resource),
      byHand: isByHand(group, resource),
      request: requests.get(kindKey(group, resource)) ?? null,
    }))
    .sort((a, b) => a.group.localeCompare(b.group) || a.resource.localeCompare(b.resource));
}

export function filterKinds(rows: readonly KindRow[], query: string, tab: ScopeTab): KindRow[] {
  const q = query.trim().toLowerCase();
  return rows.filter((r) => (tab === 'all' || (tab === 'yes') === r.read) && (!q || `${r.kind} ${r.group || 'core'} ${r.resource}`.toLowerCase().includes(q)));
}

/** Rows already in order, under the name of their group. The core group is called "core". */
export function byGroup(rows: readonly KindRow[]): { name: string; rows: KindRow[] }[] {
  const out: { name: string; rows: KindRow[] }[] = [];
  for (const row of rows) {
    const name = row.group || 'core';
    const last = out[out.length - 1];
    if (last?.name === name) last.rows.push(row);
    else out.push({ name, rows: [row] });
  }
  return out;
}

/** What Grant access and Remove access write into the message box. `mark` is the role's. */
export const scopeAsk = (r: KindRow, mark: Mark | null): string =>
  `${r.read ? 'Remove Kaddie’s read access to' : 'Grant Kaddie read access to'} ${r.kind} (${r.resource} in ${r.group || 'the core group'}).${
    mark ? ' The role is deployed from git, so propose the change to agentRead.extraResources in the chart’s values.' : ''
  }`;
