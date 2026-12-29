/* The table of one request of a change: which fields it sets, what they are now, and how the
   rows are drawn. */
import { arr, obj, splitApiVersion, str, type Obj } from '../api/decode';
import type { RenderedPreview } from '../api/exec';

export interface ChangeRequest {
  verb: 'create' | 'patch' | 'delete';
  apiVersion: string;
  resource: string;
  subresource: string;
  namespace: string;
  name: string;
  patchType: string;
  /** The exact request body, as a JSON string. */
  body: string;
}

export function changeRequest(v: unknown): ChangeRequest {
  const o = obj(v);
  const verb = o.verb === 'create' || o.verb === 'delete' ? o.verb : 'patch';
  return {
    verb,
    apiVersion: str(o.apiVersion),
    resource: str(o.resource),
    subresource: str(o.subresource),
    namespace: str(o.namespace),
    name: str(o.name),
    patchType: str(o.patchType),
    body: str(o.body),
  };
}

export function parsedBody(request: ChangeRequest): unknown {
  try {
    return JSON.parse(request.body) as unknown;
  } catch {
    return undefined;
  }
}

export type Cell =
  | { kind: 'value'; text: string }
  /** Drawn soft as "Not set". */
  | { kind: 'notSet' }
  /** Drawn soft as "Removed". */
  | { kind: 'removed' }
  /** Drawn soft as "Checking…": the object has not been read yet. */
  | { kind: 'checking' }
  /** The object could not be read. */
  | { kind: 'unknown' }
  /** A field of a Secret. Its value is never shown. */
  | { kind: 'withheld' };

export const CELL_WORDS = { notSet: 'Not set', removed: 'Removed', checking: 'Checking…' } as const;

/** What the read of a request's object has returned. */
export type LiveRead = { state: 'loading' } | { state: 'read'; object: unknown } | { state: 'absent' } | { state: 'unreadable' };

export interface Field {
  /** Written as pkg/proposal/fieldpath writes paths, with a list entry by its key where it has one. */
  path: string;
  /** Null when the table has no Now column. */
  now: Cell | null;
  proposed: Cell;
}

/** One step into a document: a map key, the list entry whose field `by` holds `entry`, or the one at a position. */
type Segment = { key: string } | { entry: string; by: string } | { at: string };

interface Set {
  path: Segment[];
  proposed: Cell;
}

const value = (v: unknown): Cell => ({ kind: 'value', text: typeof v === 'string' ? v : JSON.stringify(v) });

const isObject = (v: unknown): v is Obj => typeof v === 'object' && v !== null && !Array.isArray(v);

const isNamedList = (v: unknown[]): v is (Obj & { name: string })[] => v.length > 0 && v.every((e) => isObject(e) && typeof e.name === 'string');

/** The fields that tell the entries of a list apart in a strategic patch, where that is not `name`. */
const MERGE_KEYS: ReadonlyMap<string, readonly string[]> = new Map([
  ['volumeMounts', ['mountPath']],
  ['volumeDevices', ['devicePath']],
  ['ports', ['containerPort', 'port']],
  ['topologySpreadConstraints', ['topologyKey']],
  ['hostAliases', ['ip']],
  ['ownerReferences', ['uid']],
  ['conditions', ['type']],
]);

/** The entry that a `$patch: delete` in the list at `path` takes out, or undefined for any other element. */
function deleted(element: unknown, path: readonly Segment[]): Segment | undefined {
  const { $patch, ...fields } = obj(element);
  if ($patch !== 'delete') return undefined;
  const list = path[path.length - 1];
  const keys = (list && 'key' in list && MERGE_KEYS.get(list.key)) || [];
  const by = [...keys, 'name', ...Object.keys(fields)].find((k) => ['string', 'number'].includes(typeof fields[k]));
  return by === undefined ? undefined : { entry: String(fields[by]), by };
}

/** How a body's lists and nulls read, which depends on what the request does with them. */
type Reading = 'whole' | 'strategic' | 'merge';

function walk(v: unknown, path: Segment[], reading: Reading, out: Set[]): void {
  if (reading === 'strategic' && Array.isArray(v)) {
    const kept = v.filter((e) => {
      const entry = deleted(e, path);
      if (entry) out.push({ path: [...path, entry], proposed: { kind: 'removed' } });
      return !entry;
    });
    if (kept.length < v.length) {
      if (kept.length > 0) walk(kept, path, reading, out);
      return;
    }
  }
  if (v === null && reading !== 'whole') {
    out.push({ path, proposed: { kind: 'removed' } });
    return;
  }
  if (isObject(v)) {
    const keys = Object.keys(v).filter((k) => !(reading === 'strategic' && (k.startsWith('$setElementOrder') || k === '$retainKeys')));
    if (keys.length === 0) out.push({ path, proposed: value(v) });
    for (const k of keys) walk(v[k], [...path, { key: k }], reading, out);
    return;
  }
  /* A merge patch replaces a list, and so may a strategic patch of a list without names: the
     list is one value, so that what it drops still shows against the current one. */
  if (Array.isArray(v) && v.length > 0 && (reading === 'whole' || (reading === 'strategic' && isNamedList(v)))) {
    const named = isNamedList(v);
    v.forEach((e, i) => {
      const at = [...path, named ? { entry: (e as { name: string }).name, by: 'name' } : { at: String(i) }];
      if (!named) return walk(e, at, reading, out);
      const { name, ...rest } = e as Obj & { name: string };
      if (Object.keys(rest).length === 0) out.push({ path: at, proposed: value(name) });
      else walk(rest, at, reading, out);
    });
    return;
  }
  out.push({ path, proposed: value(v) });
}

/** A JSON Pointer as path segments. A number is read as a list position, as the server reads it. */
const pointer = (p: string): Segment[] =>
  p
    .split('/')
    .slice(1)
    .map((s) => s.replaceAll('~1', '/').replaceAll('~0', '~'))
    .map((s) => (/^(\d+|-)$/.test(s) ? { at: s } : { key: s }));

const without = (o: Obj, keys: readonly string[]): Obj => Object.fromEntries(Object.entries(o).filter(([k]) => !keys.includes(k)));

/** The fields a request sets, in the order its body sets them. */
function sets(request: ChangeRequest): Set[] {
  if (request.verb === 'delete') return [];
  const body = parsedBody(request);
  const out: Set[] = [];
  if (request.verb === 'patch' && request.patchType === 'application/json-patch+json') {
    for (const raw of arr(body)) {
      const op = obj(raw);
      const path = pointer(str(op.path));
      if (op.op === 'add' || op.op === 'replace') walk(op.value, path, 'whole', out);
      else if (op.op === 'remove') out.push({ path, proposed: { kind: 'removed' } });
      else if (op.op !== 'test') out.push({ path, proposed: value(op) });
    }
    return out;
  }
  if (!isObject(body)) return out;
  if (request.verb === 'create') {
    /* The request's own line already says the kind, the namespace and the name. */
    const rest = without(body, ['apiVersion', 'kind', 'metadata']);
    const meta = without(obj(body.metadata), ['name', 'namespace']);
    walk({ ...(Object.keys(meta).length ? { metadata: meta } : {}), ...rest }, [], 'whole', out);
    return out.filter((s) => s.path.length > 0);
  }
  walk(body, [], request.patchType === 'application/strategic-merge-patch+json' ? 'strategic' : 'merge', out);
  return out.filter((s) => s.path.length > 0);
}

const plainKey = (k: string) => k !== '' && !/[.[\]"*\\\s\p{C}]/u.test(k);

function format(path: Segment[]): string {
  let out = '';
  for (const seg of path) {
    if ('key' in seg) out += plainKey(seg.key) ? `${out ? '.' : ''}${seg.key}` : `[${JSON.stringify(seg.key)}]`;
    else if ('at' in seg) out += `[${seg.at}]`;
    // A key that reads as a position, or as more of the path, is quoted.
    else out += `[${plainKey(seg.entry) && !/^\d+$/.test(seg.entry) ? seg.entry : JSON.stringify(seg.entry)}]`;
  }
  return out;
}

/** A whole list entry, a line for each field that its path doesn't already say. */
function entryValue(entry: unknown, by: string): Cell {
  const fields: Set[] = [];
  const rest = without(obj(entry), [by]);
  if (Object.keys(rest).length === 0) return value(obj(entry)[by]);
  walk(rest, [], 'whole', fields);
  return { kind: 'value', text: fields.map(({ path, proposed }) => `${format(path)}: ${proposed.kind === 'value' ? proposed.text : ''}`).join('\n') };
}

function current(object: unknown, path: Segment[]): Cell {
  let at: unknown = object;
  for (const seg of path) {
    if ('key' in seg) at = isObject(at) && Object.hasOwn(at, seg.key) ? at[seg.key] : undefined;
    else if ('entry' in seg) at = arr(at).find((e) => String(obj(e)[seg.by]) === seg.entry);
    else at = arr(at)[Number(seg.at)];
    if (at === undefined) return { kind: 'notSet' };
  }
  const last = path[path.length - 1];
  return last && 'entry' in last ? entryValue(at, last.by) : value(at);
}

function nowCell(live: LiveRead, path: Segment[]): Cell {
  switch (live.state) {
    case 'loading':
      return { kind: 'checking' };
    case 'unreadable':
      return { kind: 'unknown' };
    case 'absent':
      return { kind: 'notSet' };
    case 'read':
      return current(live.object, path);
  }
}

/** The lines of one text that the other does not have, in order, by their longest common run of lines. */
function only(a: readonly string[], b: readonly string[]): { a: string[]; b: string[] } {
  const same = Array.from({ length: a.length + 1 }, () => new Array<number>(b.length + 1).fill(0));
  for (let i = a.length - 1; i >= 0; i--) {
    for (let k = b.length - 1; k >= 0; k--) same[i]![k] = a[i] === b[k] ? same[i + 1]![k + 1]! + 1 : Math.max(same[i + 1]![k]!, same[i]![k + 1]!);
  }
  const out = { a: [] as string[], b: [] as string[] };
  let i = 0;
  let k = 0;
  while (i < a.length || k < b.length) {
    if (i < a.length && k < b.length && a[i] === b[k]) {
      i++;
      k++;
    } else if (k >= b.length || (i < a.length && same[i + 1]![k]! >= same[i]![k + 1]!)) out.a.push(a[i++]!);
    else out.b.push(b[k++]!);
  }
  return out;
}

/**
 * A ConfigMap keeps a whole file in one string, so a change to one line of it sets the whole file. Where the file
 * as it is now has been read, both columns show only the lines that differ. Once a change is closed only the stored
 * patch is left, and the whole file shows.
 */
function changedLines(now: Cell, proposed: Cell): { now: Cell; proposed: Cell } | null {
  if (now.kind !== 'value' || proposed.kind !== 'value' || !`${now.text}${proposed.text}`.includes('\n')) return null;
  const lines = (text: string) => text.replace(/\n$/, '').split('\n');
  const differ = only(lines(now.text), lines(proposed.text));
  if (!differ.a.length && !differ.b.length) return null;
  const cell = (side: string[], none: Cell): Cell => (side.length ? { kind: 'value', text: side.map((l) => l.trim()).join('\n') } : none);
  return { now: cell(differ.a, { kind: 'notSet' }), proposed: cell(differ.b, { kind: 'removed' }) };
}

const isFile = (request: ChangeRequest): boolean => request.resource === 'configmaps' && splitApiVersion(request.apiVersion).group === '';

/**
 * The rows of one request. `live` is the object as it is now, or null when the table has no
 * Now column: a create, or a change that is closed, where only the stored patch is left.
 */
export function requestFields(request: ChangeRequest, live: LiveRead | null): Field[] {
  const secret = request.resource === 'secrets';
  const file = isFile(request);
  return sets(request).map(({ path, proposed }) => {
    const field: Field = {
      path: format(path),
      now: live === null ? null : secret ? { kind: 'withheld' } : nowCell(live, path),
      proposed: secret && proposed.kind === 'value' ? { kind: 'withheld' } : proposed,
    };
    const lines = file && field.now ? changedLines(field.now, field.proposed) : null;
    return lines ? { ...field, ...lines } : field;
  });
}

/** A create's own line already says the kind, the namespace and the name. */
const SAID_BY_THE_LINE = new Set(['apiVersion', 'kind', 'metadata.name', 'metadata.namespace']);

/** The rows of one request of a render, as the server compared it with the live object. */
export function renderedFields(request: ChangeRequest, rendered: RenderedPreview): Field[] {
  const create = request.verb === 'create';
  const { live, valuesWithheld } = rendered;
  const diff = create ? rendered.diff.filter(({ path }) => !SAID_BY_THE_LINE.has(path)) : rendered.diff;
  if (valuesWithheld) return diff.map(({ path }) => ({ path, now: create ? null : { kind: 'withheld' }, proposed: { kind: 'withheld' } }));
  const unset: Cell = live.state === 'NotCompared' ? { kind: 'unknown' } : { kind: 'notSet' };
  return diff.map(({ path, before, after }) => {
    const now = create ? null : before === undefined ? unset : value(before);
    const proposed: Cell = after === undefined ? { kind: 'removed' } : value(after);
    const lines = isFile(request) && now ? changedLines(now, proposed) : null;
    return { path, now, proposed, ...lines };
  });
}

export type TableRow =
  /** A leading part of the path that several fields share, written once. */
  | { kind: 'group'; depth: number; label: string }
  | { kind: 'field'; depth: number; label: string; field: Field };

const FIELD_CAP = 8;
const FIELD_SHOWN = 6;
const GROUP_MIN = 12;
const GROUP_SAVES = 48;

/** A path's parts. A dot inside brackets does not split. */
const pathParts = (p: string): string[] => p.split(/\.(?![^[]*\])/);

interface Node {
  kids: Map<string, Node>;
  field?: Field;
}

/** The fields as an outline: a shared part becomes a heading only when it is long and saves enough. */
export function outline(fields: readonly Field[]): TableRow[] {
  const top: Node = { kids: new Map() };
  for (const field of fields) {
    let node = top;
    for (const part of pathParts(field.path)) {
      let next = node.kids.get(part);
      if (!next) node.kids.set(part, (next = { kids: new Map() }));
      node = next;
    }
    node.field = field;
  }
  const leaves = (n: Node): number => (n.field ? 1 : 0) + [...n.kids.values()].reduce((t, k) => t + leaves(k), 0);
  const out: TableRow[] = [];
  const visit = (node: Node, lead: string[], depth: number) => {
    for (const [part, kid] of node.kids) {
      const path = [...lead, part];
      const label = path.join('.');
      if (kid.field) out.push({ kind: 'field', depth, label, field: kid.field });
      if (kid.kids.size > 1 && label.length >= GROUP_MIN && label.length * leaves(kid) >= GROUP_SAVES) {
        out.push({ kind: 'group', depth, label });
        visit(kid, [], depth + 1);
      } else if (kid.kids.size) visit(kid, path, depth);
    }
  };
  visit(top, [], 0);
  return out;
}

/** The rows drawn now, and the button under a long table. `showAll` is kept by the page. */
export function fieldTable(fields: readonly Field[], showAll: boolean): { rows: TableRow[]; toggle: string | null } {
  const long = fields.length > FIELD_CAP;
  return {
    rows: outline(!long || showAll ? fields : fields.slice(0, FIELD_SHOWN)),
    toggle: long ? (showAll ? 'Show fewer fields' : `Show all ${fields.length} fields`) : null,
  };
}

/** A row's label split into the part drawn soft and the field's own name. */
export function pathCell(label: string): { parent: string; leaf: string } {
  const parts = pathParts(label);
  const leaf = parts.pop() ?? '';
  return { parent: parts.length ? `${parts.join('.')}.` : '', leaf };
}
