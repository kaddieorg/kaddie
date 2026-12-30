/* One tool call as a conversation draws it: the line, the size, and what opening it shows. The argument names are
   those of the tools' input schemas (pkg/tools). */
import { arr, num, obj, str, strs, type Obj } from '../api/decode';
import { AGENT_READ_ROLE } from '../api/k8s';
import { plural } from '../ui/words';
import { kb } from './time';

export type ToolResult =
  /** No tool_result record yet. */
  | { state: 'running' }
  | {
      state: 'ok' | 'failed';
      outcome: string;
      size: string;
      output: string;
      cut: string | null;
    };

export interface ToolCall {
  id: string;
  name: string;
  label: string;
  args: string;
  result: ToolResult;
}

/** "namespace/name", or the name alone. Null without a name. */
function named(a: Obj): string | null {
  const name = str(a.name);
  if (!name) return null;
  return str(a.namespace) ? `${str(a.namespace)}/${name}` : name;
}

const both = (verb: string, a: string, b: string | null): string | null => (a && b ? `${verb} ${a} ${b}` : null);

const isRoot = (path: string): boolean => path === '' || path === '.';

type Phrase = (a: Obj) => string | null;

function patchOps(request: Obj): Obj[] {
  try {
    return arr(JSON.parse(str(request.body))).map(obj);
  } catch {
    return [];
  }
}

const patches = (r: Obj, resource: string, name: string): boolean => str(r.verb) === 'patch' && str(r.resource) === resource && str(r.name) === name;

/** A request for read access and one for a repository are each one patch that kaddie-tools recognises (pkg/proposal). */
function drafted(a: Obj): string | null {
  if (!Array.isArray(a.requests)) return null;
  const requests = a.requests.map(obj);
  if (requests.length && requests.every((r) => patches(r, 'clusterroles', AGENT_READ_ROLE))) {
    const types = requests.flatMap((r) => patchOps(r).flatMap((op) => strs(obj(op.value).resources)));
    if (types.length) return `Asked to read ${types.join(', ')}`;
  }
  const [only] = requests;
  if (requests.length === 1 && only && patches(only, 'sreconfigs', 'default')) {
    const [first, second] = patchOps(only);
    const added = first?.path === '/spec/repositories/-' ? str(obj(first.value).name) : '';
    if (added) return `Drafted the registration of ${added}`;
    if (first?.op === 'test' && second?.op === 'replace' && str(first.value)) return `Drafted the deploy paths of ${str(first.value)}`;
  }
  return `Drafted a change with ${plural(requests.length, 'request')}`;
}

const PHRASES: Record<string, Phrase> = {
  get_resource: (a) => both('Read', str(a.kind), named(a)),
  list_resources: (a) => (str(a.kind) ? `Listed ${str(a.kind)} in ${str(a.namespace) || 'every namespace'}` : null),
  get_events: (a) => both('Read the events of', str(a.kind), named(a)),
  get_pod_logs: (a) => (str(a.namespace) && str(a.pod) ? `Read the log of pod ${str(a.namespace)}/${str(a.pod)}` : null),
  get_metrics: (a) => `Read ${str(a.kind) === 'Node' ? 'node' : 'pod'} usage${str(a.namespace) ? ` in ${str(a.namespace)}` : ''}`,
  get_topology: (a) => (str(a.namespace) ? `Read the workload tree of ${str(a.namespace)}` : null),
  get_protections: () => 'Read the high-risk rules',
  list_api_resources: () => 'Listed the API types and which ones Kaddie can read',
  describe_type: (a) => (str(a.kind) ? `Read the schema of ${str(a.kind)}` : null),
  propose: drafted,
  // Sessions recorded before release v2 hold this tool.
  propose_read: (a) => (str(a.resource) ? `Asked to read ${str(a.resource)}` : null),
  get_proposal: (a) => (str(a.name) ? `Read the outcome of the change ${str(a.name)}` : null),
  list_repositories: () => 'Listed the registered repositories',
  // The tools of the source `git` carry its name.
  git__list_repo_files: (a) => (str(a.repository) ? `Listed the files ${isRoot(str(a.path)) ? '' : `under ${str(a.path)} `}in ${str(a.repository)}` : null),
  git__read_repo_file: (a) => (str(a.path) && str(a.repository) ? `Read ${str(a.path)} in ${str(a.repository)}` : null),
  propose_git: (a) => (Array.isArray(a.edits) && str(a.repository) ? `Drafted edits to ${plural(arr(a.edits).length, 'file')} in ${str(a.repository)}` : null),
  update_case_file: () => 'Updated the case file',
  recall_records: () => 'Read back earlier records of this session',
  search_tools: () => 'Searched for more tools',
  wait: (a) => (typeof a.minutes === 'number' ? `Set a wait of ${plural(a.minutes, 'minute')}` : 'Set a wait'),
};

/** A tool that is not on the list, or arguments that do not fit it, shows the recorded name. */
export function toolLabel(name: string, args: unknown): string {
  return (Object.hasOwn(PHRASES, name) ? PHRASES[name]?.(obj(args)) : null) ?? name;
}

/** The tool_result record's data, or undefined while there is none. */
export function toolResult(data: unknown): ToolResult {
  if (data === undefined) return { state: 'running' };
  const d = obj(data);
  const outcome = str(d.outcome);
  return {
    state: outcome === 'Ok' ? 'ok' : 'failed',
    outcome,
    size: kb(num(d.bytes) ?? 0),
    output: str(d.error) || str(d.content) || '(empty)',
    cut: d.truncated === true ? `Cut short. ${kb(num(d.omittedBytes) ?? 0)} left out.` : null,
  };
}

/** The small text at the end of a call's row. */
export const toolBadge = (r: ToolResult): string => (r.state === 'running' ? 'Running' : r.state === 'ok' ? r.size : r.outcome);

/** The line above a result's text, after the word "Result". */
export const resultHead = (r: Exclude<ToolResult, { state: 'running' }>): string => (r.state === 'ok' ? `${r.outcome}, ${r.size}` : r.outcome);

/** The button of a group of calls. */
export function workLabel(calls: readonly ToolCall[]): string {
  const bad = calls.filter((c) => c.result.state === 'failed').length;
  return `${plural(calls.length, 'tool call')}${bad ? `, ${bad} failed or refused` : ''}`;
}
