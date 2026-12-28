/* The tools Kaddie can call, for Settings, Tools.

   GET /api/tools does not exist yet. kaddie-ui answers any route it does not have with 404
   (pkg/ui/server, notFoundAPI), and the page says it can't list the tools.

   The contract read here: kaddie-ui passes on the kaddie-tools catalog (pkg/tools/api Catalog, served
   to the agent at GET /v1/catalog) as it is.

     { "tools":       [ToolDef],  // offered to every run: the built-ins and every http source's tools
       "deferred":    [ToolDef],  // loaded when a session needs them: every mcp source's tools
       "sources":     [{ "name", "summary" }],                  // each mcp source that is served
       "unavailable": [{ "source", "tool"?, "reason", "type"? }] }  // what is configured and not served

     ToolDef = { "wireName", "displayName", "source", "kind": "builtin"|"external", "description", "inputSchema" }

   One field is not in kaddie-tools' catalog today: unavailable[].type ("mcp"|"http"). A source that is not
   served has no tools to tell its kind by, and the page draws the kind beside its name. Without the field the
   row has no kind. kaddie-tools must also accept kaddie-ui as a caller: today it accepts only the agent. */
import { arr, obj, str } from './decode';
import type { ApiClient } from './client';

export interface Tool {
  name: string;
  description: string;
  /** Why this one tool of a served source is not served. Empty when it is. */
  reason: string;
}

export type SourceType = 'mcp' | 'http' | '';

export interface ToolSource {
  name: string;
  type: SourceType;
  summary: string;
  tools: Tool[];
  /** Why the whole source is not served. Empty when it is. */
  reason: string;
}

export interface ToolCatalog {
  builtin: Tool[];
  /** The served ones by name, then those that are not, as the server lists them. */
  sources: ToolSource[];
}

export function catalogOf(body: unknown): ToolCatalog {
  const catalog = obj(body);
  const builtin: Tool[] = [];
  const served = new Map<string, ToolSource>();
  const source = (name: string, type: SourceType): ToolSource => {
    let s = served.get(name);
    if (!s) served.set(name, (s = { name, type, summary: '', tools: [], reason: '' }));
    s.type ||= type;
    return s;
  };

  for (const v of arr(catalog.sources)) {
    const s = obj(v);
    source(str(s.name), 'mcp').summary = str(s.summary);
  }
  // An mcp source's tools are in deferred[], an http source's in tools[].
  for (const [list, type] of [
    [catalog.deferred, 'mcp'],
    [catalog.tools, 'http'],
  ] as const) {
    for (const v of arr(list)) {
      const t = obj(v);
      const from = str(t.source);
      const shown = str(t.displayName) || str(t.wireName);
      // An external tool's display name is "source.tool".
      const tool: Tool = { name: from && shown.startsWith(`${from}.`) ? shown.slice(from.length + 1) : shown, description: str(t.description), reason: '' };
      if (t.kind === 'builtin') builtin.push(tool);
      else if (from) source(from, type).tools.push(tool);
    }
  }

  const down: ToolSource[] = [];
  const unavailable = arr(catalog.unavailable).map(obj);
  for (const u of unavailable) {
    if (str(u.tool)) continue;
    const name = str(u.source);
    const type: SourceType = u.type === 'mcp' || u.type === 'http' ? u.type : '';
    served.delete(name);
    down.push({ name, type, summary: '', tools: [], reason: str(u.reason) });
  }
  for (const u of unavailable) {
    if (!str(u.tool) || down.some((s) => s.name === str(u.source))) continue;
    source(str(u.source), '').tools.push({ name: str(u.tool), description: '', reason: str(u.reason) });
  }

  return { builtin, sources: [...[...served.values()].sort((a, b) => a.name.localeCompare(b.name)), ...down] };
}

export const toolsApi = (api: ApiClient) => ({
  catalog: (signal?: AbortSignal): Promise<ToolCatalog> => api.get<unknown>('/api/tools', signal ? { signal } : {}).then(catalogOf),
});
export type ToolsApi = ReturnType<typeof toolsApi>;
