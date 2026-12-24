import type { LiveProposal } from '../../api/k8s';
import type { DryRun, ProposalView, Refusal } from '../../api/exec';
import type { ResourceAddress } from '../../api/resources';
import { arr, obj, splitApiVersion, str, type Obj } from '../../components/records/decode';
import type { SreModeState } from '../../components/ModeBanner';
import { reasonOf, type Reason } from '../../components/HighRiskFlag';

export interface RequestFields {
  verb: string;
  apiVersion: string;
  resource: string;
  subresource: string;
  namespace: string;
  name: string;
  patchType: string;
  body: string;
}

/** The object a request addresses; the name is empty for a request that addresses a collection. */
export function requestTarget(r: RequestFields): ResourceAddress {
  const { group, version } = splitApiVersion(r.apiVersion);
  return { group, version, resource: r.resource, namespace: r.namespace, name: r.name };
}

export function decodeRequest(v: unknown): RequestFields {
  const o: Obj = obj(v);
  return {
    verb: str(o.verb),
    apiVersion: str(o.apiVersion),
    resource: str(o.resource),
    subresource: str(o.subresource),
    namespace: str(o.namespace),
    name: str(o.name),
    patchType: str(o.patchType),
    body: str(o.body),
  };
}

export interface GitEdit {
  path: string;
  operation: string;
  oldText?: string;
  newText?: string;
  content?: string;
}

export function decodeEdit(v: unknown): GitEdit {
  const o = obj(v);
  const edit: GitEdit = { path: str(o.path), operation: str(o.operation) };
  if (typeof o.oldText === 'string') edit.oldText = o.oldText;
  if (typeof o.newText === 'string') edit.newText = o.newText;
  if (typeof o.content === 'string') edit.content = o.content;
  return edit;
}

export const proposalType = (p: LiveProposal): 'Api' | 'Git' | 'Unknown' =>
  p.spec.type === 'Git' || (p.spec.git && !p.spec.api) ? 'Git' : p.spec.type === 'Api' || p.spec.api ? 'Api' : 'Unknown';

export function hasOutcome(p: LiveProposal): boolean {
  const st = p.status ?? {};
  if (proposalType(p) === 'Git') {
    return st.approval?.phase === 'Dismissed' || st.pushFailure !== undefined || (st.pr !== undefined && st.pr.state !== 'Open');
  }
  return !!st.execution?.phase;
}

/** What a proposal ended in: its execution phase, or a closed or merged PR. Empty while it is open. */
export function terminalOutcome(p: LiveProposal): string {
  const st = p.status;
  if (st?.execution?.phase) return st.execution.phase;
  if (st?.pr?.state === 'Merged' || st?.pr?.state === 'Closed') return st.pr.state;
  return '';
}

/** How many leading requests are recorded as applied. Mirrors Go's proposal.Applied. */
export function applied(p: LiveProposal): number {
  if (proposalType(p) !== 'Api') return 0;
  const results = arr(p.status?.execution?.results);
  const requests = arr(obj(p.spec.api).requests).length;
  let n = 0;
  while (n < requests && n < results.length && obj(results[n]).index === n && obj(results[n]).outcome === 'Succeeded') n++;
  return n;
}

/** The requests applied by a proposal that is still open; above 0 it waits for the operator and no longer expires. */
export const appliedWhileOpen = (p: LiveProposal): number => (hasOutcome(p) ? 0 : applied(p));

/** Whether execution has to stop before this request, because its dry run could not check it. */
export const unchecked = (d: DryRun): boolean => !d.ok && d.reason !== 'NotPreviewed' && d.reason !== 'Applied';

export function isExpired(p: LiveProposal, expirySeconds: number, now: number): boolean {
  if (!(expirySeconds > 0) || !p.metadata.creationTimestamp || appliedWhileOpen(p) > 0) return false;
  const created = Date.parse(p.metadata.creationTimestamp);
  return !Number.isNaN(created) && now >= created + expirySeconds * 1000;
}

export function riskReasons(v: ProposalView): Reason[] {
  const out: Reason[] = v.static.map(reasonOf);
  const render = renderFailureReason(v);
  if (render) out.push(render);
  return out;
}

export function renderFailureReason(v: ProposalView): string | null {
  if (!v.renderFailed) return null;
  const reason = v.proposal.status?.render?.reason;
  return `The render failed${reason ? ` (${reason})` : ''}, and a failed render is high risk.`;
}

export type Standing =
  | { kind: 'checking' }
  | { kind: 'closed'; why: 'outcome' | 'expired' }
  | { kind: 'halted' }
  | { kind: 'open'; paused: boolean };

export function standing(p: LiveProposal, mode: SreModeState, expirySeconds: number | null, now: number): Standing {
  if (hasOutcome(p)) return { kind: 'closed', why: 'outcome' };
  if (expirySeconds !== null && isExpired(p, expirySeconds, now)) return { kind: 'closed', why: 'expired' };
  if (expirySeconds === null || mode.status === 'loading') return { kind: 'checking' };
  if (mode.status !== 'ready' || mode.mode === 'Halted') return { kind: 'halted' };
  return { kind: 'open', paused: mode.mode === 'ExecutionPaused' };
}

const PLAIN: Record<string, { label: string; text: string }> = {
  Halted: {
    label: 'Halted',
    text: 'The system is halted, or SREConfig is missing or can’t be read. Nothing can be executed or dismissed until an operator sets mode Enabled.',
  },
  ExecutionPaused: {
    label: 'Execution paused',
    text: 'Execution is paused. You can still read the preview and dismiss the proposal, but nothing can be executed until an operator resumes.',
  },
  NotOpen: { label: 'Already has an outcome', text: 'The proposal was already executed, failed, or dismissed, so it can’t be acted on again.' },
  Expired: { label: 'Expired', text: 'The proposal expired. Ask the agent for a new one.' },
  NeedsConfirmation: {
    label: 'Needs confirmation',
    text: 'This proposal is high risk, and kaddie-ui refuses to run it without your confirmation in the dialog that lists the reasons.',
  },
  GitProposal: {
    label: 'Git proposal',
    text: 'A Git proposal is never executed here. Its only actions are ReadyForPR and Dismiss, which are not in this release.',
  },
  Unresolvable: {
    label: 'Unresolvable request',
    text: 'The cluster can’t serve one of the requests as written (unknown resource, or the namespace doesn’t match the resource’s scope), so nothing can be executed.',
  },
};

export function plainRefusal(r: Refusal): { label: string; text: string } {
  return PLAIN[r.reason] ?? { label: r.reason, text: 'kaddie-ui refused for this reason.' };
}

export const NO_CONTROL_REASONS = new Set(['Halted', 'NotOpen', 'Expired', 'GitProposal']);

export const REQUESTS_OF = (p: LiveProposal): RequestFields[] => arr(obj(p.spec.api).requests).map(decodeRequest);
