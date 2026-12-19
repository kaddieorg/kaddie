import { ApiError } from '../../api/errors';
import type { ExecApi, ProposalView, ReadType } from '../../api/exec';
import type { ClusterRole, K8sApi, RbacRule } from '../../api/k8s';
import { hasOutcome, isExpired } from '../proposals/model';

export interface ApiType {
  group: string;
  resource: string;
  kind: string;
}

export const typeKey = (t: { group: string; resource: string }): string => `${t.group}/${t.resource}`;
export const groupLabel = (group: string): string => (group === '' ? 'core' : group);

export type AgentStatus = 'readable' | 'read-proposed' | 'type-only';

/** A rule makes a type readable the way kaddie-tools reads it: the group, the resource and list all match, by name or by "*". */
export function isReadable(rules: readonly RbacRule[], t: { group: string; resource: string }): boolean {
  const has = (list: string[] | undefined, want: string) => (list ?? []).some((x) => x === '*' || x === want);
  return rules.some((r) => has(r.apiGroups, t.group) && has(r.resources, t.resource) && has(r.verbs, 'list'));
}

/** rules is null when the viewer can't read the role: readable is then unknowable and is never reported. */
export function agentStatus(t: ApiType, rules: readonly RbacRule[] | null, proposed: ReadonlySet<string>): AgentStatus {
  if (rules !== null && isReadable(rules, t)) return 'readable';
  return proposed.has(typeKey(t)) ? 'read-proposed' : 'type-only';
}

export interface OpenReadProposal {
  name: string;
  type: ReadType;
  sessionId: string;
  createdAt: string;
}

export function openReadProposals(items: readonly ProposalView[], expirySeconds: number, now: number): OpenReadProposal[] {
  const out: OpenReadProposal[] = [];
  for (const v of items) {
    const p = v.proposal;
    if (!v.readType || hasOutcome(p) || isExpired(p, expirySeconds, now)) continue;
    out.push({
      name: p.metadata.name,
      type: v.readType,
      sessionId: p.spec.sessionId ?? '',
      createdAt: p.metadata.creationTimestamp ?? '',
    });
  }
  return out.sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt));
}

const MAX_PROPOSAL_PAGES = 50;

export async function loadProposals(exec: ExecApi, signal: AbortSignal): Promise<ProposalView[]> {
  const out: ProposalView[] = [];
  let token: string | undefined;
  for (let page = 0; page < MAX_PROPOSAL_PAGES; page++) {
    const l = await exec.listProposals({ ...(token ? { continueToken: token } : {}), signal });
    out.push(...(l.items ?? []));
    token = l.continue;
    if (!token) break;
  }
  return out;
}

export interface Discovered {
  types: ApiType[];
  /** Groups whose resources could not be listed. */
  failedGroups: string[];
}

export async function discoverTypes(k8s: K8sApi, signal: AbortSignal): Promise<Discovered> {
  const found = new Map<string, ApiType>();
  const failedGroups: string[] = [];
  const add = (group: string, list: Awaited<ReturnType<K8sApi['coreResources']>>) => {
    for (const r of list.resources ?? []) {
      if (r.name.includes('/') || !(r.verbs ?? []).includes('list')) continue;
      const t = { group, resource: r.name, kind: r.kind ?? '' };
      if (!found.has(typeKey(t))) found.set(typeKey(t), t);
    }
  };
  const groups = await k8s.apiGroups(signal);
  const [core, ...rest] = await Promise.allSettled([
    k8s.coreResources(signal),
    ...(groups.groups ?? []).map((g) => {
      const version = g.preferredVersion?.version ?? g.versions?.[0]?.version;
      return version ? k8s.groupResources(g.name, version, signal) : Promise.reject(new ApiError(0, 'NoVersion', 'no version'));
    }),
  ]);
  if (core?.status === 'fulfilled') add('', core.value);
  else failedGroups.push('core');
  (groups.groups ?? []).forEach((g, i) => {
    const r = rest[i];
    if (r?.status === 'fulfilled') add(g.name, r.value);
    else failedGroups.push(g.name);
  });
  const types = [...found.values()].sort((a, b) => a.group.localeCompare(b.group) || a.resource.localeCompare(b.resource));
  return { types, failedGroups };
}

export type RoleState = { status: 'ready'; role: ClusterRole } | { status: 'needs-access' };

export async function loadRole(k8s: K8sApi, signal: AbortSignal): Promise<RoleState> {
  try {
    const allowed = await k8s.canI({ verb: 'get', group: 'rbac.authorization.k8s.io', resource: 'clusterroles', name: 'kaddie-agent-read' }, signal);
    if (!allowed) return { status: 'needs-access' };
  } catch (e) {
    if (signal.aborted) throw e;
  }
  try {
    return { status: 'ready', role: await k8s.getAgentReadRole(signal) };
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) return { status: 'needs-access' };
    throw e;
  }
}

export const NEEDS_READ_ACCESS = 'needs read access to kaddie-agent-read';
