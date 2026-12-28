/* Settings, Tools, "Add a source". Everything here is made in the browser from the form; there is no call. The
   rules are fixed ones from docs/tools.md ("Source fields", "http tools"), and kaddie-tools checks them again when
   it loads the values.

   No field takes a credential. The Secret is named, and the person creates it by hand. */

export interface SourceTool {
  name: string;
  desc: string;
  path: string;
  query: string;
}

export interface SourceForm {
  name: string;
  type: 'mcp' | 'http';
  url: string;
  auth: 'bearer' | 'basic' | 'none';
  tools: SourceTool[];
}

export const BLANK_TOOL: SourceTool = { name: '', desc: '', path: '', query: '' };
export const BLANK_SOURCE: SourceForm = { name: '', type: 'mcp', url: '', auth: 'bearer', tools: [BLANK_TOOL] };

const SOURCE_NAME = /^[a-z]([a-z0-9-]{0,22}[a-z0-9])?$/;
/* The name of a source and of a tool, joined by two underscores, is at most 64 characters. */
const WIRE_NAME_MAX = 64;
const DESCRIPTION_MIN = 20;

function urlProblem(text: string): string {
  let url: URL | undefined;
  try {
    url = new URL(text);
  } catch {
    url = undefined;
  }
  if (!url || !/^https?:$/.test(url.protocol)) return 'A full address, starting with https://.';
  if (url.search || url.hash || url.username) return 'No user name, query or fragment in the address.';
  if (url.protocol === 'http:' && !/\.svc(\.cluster\.local)?$/.test(url.hostname)) {
    return 'http:// is allowed only for a host inside the cluster, ending in .svc. Use https:// for this one.';
  }
  return '';
}

/** What is wrong with each filled field, by its key: "name", "url", "t0name". An empty field has no problem yet. */
export function sourceProblems(form: SourceForm, taken: readonly string[]): Record<string, string> {
  const out: Record<string, string> = {};
  if (form.name && !SOURCE_NAME.test(form.name)) out.name = 'Lowercase letters, digits and hyphens, 24 at most, starting with a letter.';
  else if (taken.includes(form.name)) out.name = 'A source already has this name.';
  const url = form.url ? urlProblem(form.url) : '';
  if (url) out.url = url;
  if (form.type !== 'http') return out;
  form.tools.forEach((tool, i) => {
    if (tool.name && !/^[A-Za-z0-9_-]+$/.test(tool.name)) out[`t${i}name`] = 'Letters, digits, _ and - only.';
    else if (tool.name && `${form.name}__${tool.name}`.length > WIRE_NAME_MAX) out[`t${i}name`] = 'Too long: the source name plus the tool name can be 62 characters at most.';
    else if (tool.name && form.tools.findIndex((t) => t.name === tool.name) !== i) out[`t${i}name`] = 'Another tool has this name.';
    if (tool.desc && tool.desc.trim().length < DESCRIPTION_MIN) out[`t${i}desc`] = 'At least 20 characters. Say what the tool returns and nothing else.';
    if (tool.path && !tool.path.startsWith('/')) out[`t${i}path`] = 'Starts with /. Put each input in braces, like /services/{service}.';
  });
  return out;
}

export interface SourceOutput {
  /** The chart values. */
  yaml: string;
  /** The command that creates the Secret, or empty when the source needs no credential. */
  secret: string;
}

const AUTH = {
  bearer: '      auth: { type: bearer, keys: { token: token } }',
  basic: '      auth: { type: basic, keys: { username: username, password: password } }',
} as const;

const LITERALS = {
  bearer: '--from-literal=token="$TOKEN"',
  basic: '--from-literal=username="$USERNAME" --from-literal=password="$PASSWORD"',
} as const;

function toolLines(tool: SourceTool): string[] {
  const inPath = [...tool.path.matchAll(/\{([\w-]+)\}/g)].map((m) => m[1]!);
  const inQuery = tool.query
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
  const inputs = [...inPath, ...inQuery];
  const params = (key: string, names: string[]) => (names.length ? [`            ${key}:`, ...names.map((n) => `              ${n}: { input: ${n} }`)] : []);
  return [
    `        - name: ${tool.name}`,
    `          description: ${JSON.stringify(tool.desc.trim())}`,
    ...(inputs.length ? ['          inputs:', ...inputs.map((n) => `            ${n}: { type: string, maxLength: 253 }`)] : []),
    ...(inPath.length ? [`          required: [${inPath.join(', ')}]`] : []),
    '          request:',
    `            path: ${tool.path}`,
    ...params('pathParams', inPath),
    ...params('queryParams', inQuery),
  ];
}

/** What there is to copy, or null until the name, the address and each tool are filled in and nothing is wrong. */
export function sourceOutput(form: SourceForm, taken: readonly string[]): SourceOutput | null {
  const filled = form.name && form.url && (form.type === 'mcp' || form.tools.every((t) => t.name && t.desc && t.path));
  if (!filled || Object.keys(sourceProblems(form, taken)).length) return null;
  const secretName = `tools-${form.name}`;
  const lines = ['tools:', '  sources:', `    - name: ${form.name}`, `      type: ${form.type}`, `      url: ${form.url}`];
  if (form.auth !== 'none') lines.push(`      secret: ${secretName}`, AUTH[form.auth]);
  if (form.type === 'http') lines.push('      tools:', ...form.tools.flatMap(toolLines));
  return {
    yaml: lines.join('\n'),
    secret: form.auth === 'none' ? '' : `kubectl -n kaddie-system create secret generic ${secretName} \\\n  ${LITERALS[form.auth]}`,
  };
}

/** The steps Kaddie can do: not the Secret, whose credential would pass through the language model. */
export const kaddieSteps = (out: SourceOutput): string => (out.secret ? 'steps 2 and 3' : 'it');

/** What "Have Kaddie do steps 2 and 3" writes into the message box. */
export const sourceAsk = (name: string, out: SourceOutput): string =>
  `Add the tool source ${name} to the running cluster, the way a helm upgrade with these values would.${out.secret ? ` The Secret tools-${name} already exists.` : ''}\n\n${out.yaml}`;
