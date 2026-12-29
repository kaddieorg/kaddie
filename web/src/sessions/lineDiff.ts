export interface DiffLine {
  mark: ' ' | '+' | '-';
  text: string;
}

/** Above this many pairs of lines, comparing them would hold up the page. */
const MAX_PAIRS = 4_000_000;

/** The lines of a text, each with the newline that ends it, so a newline lost at the end is a change too. */
const lines = (text: string): string[] => text.match(/[^\n]*\n|[^\n]+$/g) ?? [];

const lineOf = (mark: DiffLine['mark'], line = ''): DiffLine => ({ mark, text: line.replace(/\n$/, '') });
const marked = (mark: DiffLine['mark'], of: readonly string[]): DiffLine[] => of.map((line) => lineOf(mark, line));

/** Compares two texts line by line. Lines in both are context, the rest are removed or added. */
export function lineDiff(before: string, after: string): DiffLine[] {
  const a = lines(before);
  const b = lines(after);
  const shorter = Math.min(a.length, b.length);
  let start = 0;
  while (start < shorter && a[start] === b[start]) start++;
  let end = 0;
  while (end < shorter - start && a[a.length - 1 - end] === b[b.length - 1 - end]) end++;
  return [
    ...marked(' ', a.slice(0, start)),
    ...changed(a.slice(start, a.length - end), b.slice(start, b.length - end)),
    ...marked(' ', a.slice(a.length - end)),
  ];
}

/**
 * Compares the text an edit replaces with the text it writes. Both are followed by the same rest of the file, so where
 * the old text stops before the end of a line, the new text's last line is ended by that same newline.
 */
export function editDiff(before: string, after: string): DiffLine[] {
  if (before.endsWith('\n') || after === '') return lineDiff(before, after);
  const newline = `${before}${after}`.includes('\r\n') ? '\r\n' : '\n';
  return lineDiff(before + newline, after + newline);
}

/** The longest common subsequence of two lists of lines, as context between what was removed and added. */
function changed(a: readonly string[], b: readonly string[]): DiffLine[] {
  if (a.length * b.length > MAX_PAIRS) return [...marked('-', a), ...marked('+', b)];
  const width = b.length + 1;
  // At i * width + j: how many lines a from i and b from j have in common.
  const common = new Uint32Array((a.length + 1) * width);
  const at = (i: number, j: number) => common[i * width + j] ?? 0;
  for (let i = a.length - 1; i >= 0; i--) {
    for (let j = b.length - 1; j >= 0; j--) {
      common[i * width + j] = a[i] === b[j] ? at(i + 1, j + 1) + 1 : Math.max(at(i + 1, j), at(i, j + 1));
    }
  }
  const out: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < a.length && j < b.length) {
    if (a[i] === b[j]) {
      out.push(lineOf(' ', a[i++]));
      j++;
    } else if (at(i + 1, j) >= at(i, j + 1)) {
      out.push(lineOf('-', a[i++]));
    } else {
      out.push(lineOf('+', b[j++]));
    }
  }
  return [...out, ...marked('-', a.slice(i)), ...marked('+', b.slice(j))];
}
