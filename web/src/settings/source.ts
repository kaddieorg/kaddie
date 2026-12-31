/* What Settings, Tools writes: the entry of a new source from its form, and the requests to Kaddie. There is no call. The
   rules are fixed ones from docs/tools.md ("Source fields", "http tools"), and kaddie-tools checks them again when
   it loads the values.

   No field takes a credential. The Secret is named, and the person creates it by hand. */
import { quotedName } from '../components/Text/escape';

/** What the person wrote about one input of a tool. Both are optional. */
export interface InputAbout {
  meaning: string;
  /** The allowed values, separated by commas. */
  values: string;
}

export interface SourceTool {
  name: string;
  desc: string;
  path: string;
  query: string;
  /** By the input's name, so what was written stays when the path or the query changes around it. */
  about: ReadonlyMap<string, InputAbout>;
}

export interface SourceForm {
  name: string;
  type: 'mcp' | 'http';
  url: string;
  auth: 'bearer' | 'basic' | 'none';
  tools: SourceTool[];
}

export const BLANK_TOOL: SourceTool = { name: '', desc: '', path: '', query: '', about: new Map() };
export const BLANK_SOURCE: SourceForm = { name: '', type: 'mcp', url: '', auth: 'bearer', tools: [BLANK_TOOL] };

const SOURCE_NAME = /^[a-z]([a-z0-9-]{0,22}[a-z0-9])?$/;
/* The built-in source that reads the registered repositories. */
const GIT_SOURCE = 'git';
/* The name of a source and of a tool, joined by two underscores, is at most 64 characters. */
const WIRE_NAME_MAX = 64;
const DESCRIPTION_MIN = 20;
const INPUT_NAME = /^[\w.-]{1,64}$/;
const TOOL_PATH = /^\/(?:[^\s?#{}]|\{[\w.-]{1,64}\})*$/;

/** What is between the commas, each once. */
const listed = (text: string): string[] => [
  ...new Set(
    text
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean),
  ),
];

/** The inputs of a tool: those in braces in its path, which are required, and those of its query, which are optional. */
export function toolInputs(tool: SourceTool): { inPath: string[]; inQuery: string[] } {
  const inPath = [...new Set([...tool.path.matchAll(/\{([\w.-]+)\}/g)].map((m) => m[1]!))];
  return { inPath, inQuery: listed(tool.query).filter((n) => !inPath.includes(n)) };
}

export const aboutInput = (tool: SourceTool, name: string): InputAbout => tool.about.get(name) ?? { meaning: '', values: '' };

function urlProblem(text: string): string {
  let url: URL | undefined;
  try {
    url = new URL(text);
  } catch {
    url = undefined;
  }
  if (!url || !/^https?:$/.test(url.protocol)) return 'A full address, starting with https://.';
  if (/[\s?#]/.test(text) || url.username || url.password) return 'No user name, query or fragment in the address.';
  if (url.protocol === 'http:' && !/\.svc(\.cluster\.local)?$/.test(url.hostname)) {
    return 'http:// is allowed only for a host inside the cluster, ending in .svc. Use https:// for this one.';
  }
  return '';
}

/** What is wrong with each filled field, by its key: "name", "url", "t0name". An empty field has no problem yet. */
export function sourceProblems(form: SourceForm, taken: readonly string[]): Record<string, string> {
  const out: Record<string, string> = {};
  if (form.name && !SOURCE_NAME.test(form.name)) out.name = 'Lowercase letters, digits and hyphens, 24 at most, starting with a letter.';
  else if (form.name === GIT_SOURCE || taken.includes(form.name)) out.name = 'A source already has this name.';
  const url = form.url ? urlProblem(form.url) : '';
  if (url) out.url = url;
  if (form.type !== 'http') return out;
  form.tools.forEach((tool, i) => {
    if (tool.name && !/^[A-Za-z0-9_-]+$/.test(tool.name)) out[`t${i}name`] = 'Letters, digits, _ and - only.';
    else if (tool.name && `${form.name}__${tool.name}`.length > WIRE_NAME_MAX) out[`t${i}name`] = 'Too long: the source name plus the tool name can be 62 characters at most.';
    else if (tool.name && form.tools.findIndex((t) => t.name === tool.name) !== i) out[`t${i}name`] = 'Another tool has this name.';
    if (tool.desc && tool.desc.trim().length < DESCRIPTION_MIN) out[`t${i}desc`] = 'At least 20 characters. Say what the tool returns and nothing else.';
    if (tool.path && !TOOL_PATH.test(tool.path)) out[`t${i}path`] = 'Starts with /. Put each input in braces, like /services/{service}.';
    if (!listed(tool.query).every((n) => INPUT_NAME.test(n))) out[`t${i}query`] = 'Letters, digits, _, . and - only in each name, 64 at most.';
  });
  return out;
}

export interface SourceOutput {
  /** The source's entry, in the shape of the chart's values. */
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

/** Quoted unless YAML reads the bare text as that same string. */
const scalar = (s: string): string => (/^(?!(?:true|false|null|yes|no|on|off|y|n)$)[a-z_/](?:[\w./{}-]|:(?!$))*$/i.test(s) ? s : JSON.stringify(s));

/* kaddie-tools refuses a value outside enum, so the list is the bound and maxLength is for the other inputs. */
function inputLine(tool: SourceTool, name: string): string {
  const { meaning, values } = aboutInput(tool, name);
  const allowed = listed(values);
  const bound = allowed.length ? `enum: [${allowed.map((v) => JSON.stringify(v)).join(', ')}]` : 'maxLength: 253';
  const description = meaning.trim() ? `, description: ${JSON.stringify(meaning.trim())}` : '';
  return `            ${scalar(name)}: { type: string, ${bound}${description} }`;
}

function toolLines(tool: SourceTool): string[] {
  const { inPath, inQuery } = toolInputs(tool);
  const inputs = [...inPath, ...inQuery];
  const params = (key: string, names: string[]) => (names.length ? [`            ${key}:`, ...names.map((n) => `              ${scalar(n)}: { input: ${scalar(n)} }`)] : []);
  return [
    `        - name: ${scalar(tool.name)}`,
    `          description: ${JSON.stringify(tool.desc.trim())}`,
    ...(inputs.length ? ['          inputs:', ...inputs.map((n) => inputLine(tool, n))] : []),
    ...(inPath.length ? [`          required: [${inPath.map(scalar).join(', ')}]`] : []),
    '          request:',
    `            path: ${scalar(tool.path)}`,
    ...params('pathParams', inPath),
    ...params('queryParams', inQuery),
  ];
}

/** The entry and the Secret command, or null until the name, the address and each tool are filled in and nothing is wrong. */
export function sourceOutput(form: SourceForm, taken: readonly string[]): SourceOutput | null {
  const filled = form.name && form.url && (form.type === 'mcp' || form.tools.every((t) => t.name && t.desc && t.path));
  if (!filled || Object.keys(sourceProblems(form, taken)).length) return null;
  const secretName = `tools-${form.name}`;
  const lines = ['tools:', '  sources:', `    - name: ${scalar(form.name)}`, `      type: ${form.type}`, `      url: ${scalar(form.url)}`];
  if (form.auth !== 'none') lines.push(`      secret: ${secretName}`, AUTH[form.auth]);
  if (form.type === 'http') lines.push('      tools:', ...form.tools.flatMap(toolLines));
  return {
    yaml: lines.join('\n'),
    secret: form.auth === 'none' ? '' : `kubectl -n kaddie-system create secret generic ${secretName} \\\n  ${LITERALS[form.auth]}`,
  };
}

/* Kaddie reads how it is installed and drafts the change that fits, so the requests don't say how. */
export const addAsk = (name: string, out: SourceOutput): string =>
  `Add the tool source ${name}.${out.secret ? ` The Secret tools-${name} already exists.` : ''}\n\n${out.yaml}`;

/** The person finishes this one. A source that isn't valid is listed under the name it was given, whatever that holds. */
export const editAsk = (name: string): string => `Change the tool source ${quotedName(name)}: `;

export const removeAsk = (name: string): string => `Remove the tool source ${quotedName(name)}.`;
