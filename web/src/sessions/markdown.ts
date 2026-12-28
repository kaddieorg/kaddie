/* The Markdown a conversation draws: paragraphs and inline code. Everything else stays as the characters that were
   written. */

export type Inline = { kind: 'text'; text: string } | { kind: 'code'; text: string };

export type Paragraph = Inline[];

/** CommonMark: line endings in a code span are spaces, and one space is taken off each side of a padded span. */
function codeText(raw: string): string {
  const s = raw.replace(/\n/g, ' ');
  return s.length > 1 && s.startsWith(' ') && s.endsWith(' ') && s.trim() !== '' ? s.slice(1, -1) : s;
}

function inline(source: string): Paragraph {
  /* A run of backticks opens a span that the next run of the same length closes. */
  const runs = [...source.matchAll(/`+/g)].map((m) => ({ at: m.index, length: m[0].length }));
  const out: Paragraph = [];
  let from = 0;
  const text = (to: number) => {
    if (to > from) out.push({ kind: 'text', text: source.slice(from, to) });
  };
  for (let i = 0; i < runs.length; i++) {
    const open = runs[i];
    if (!open) break;
    const j = runs.findIndex((r, k) => k > i && r.length === open.length);
    const close = runs[j];
    if (!close) continue;
    text(open.at);
    out.push({ kind: 'code', text: codeText(source.slice(open.at + open.length, close.at)) });
    from = close.at + close.length;
    i = j;
  }
  text(source.length);
  return out;
}

export function parseMarkdown(source: string): Paragraph[] {
  return source
    .replace(/\r\n?/g, '\n')
    .split(/\n[ \t]*\n/)
    .map((block) => block.trim())
    .filter(Boolean)
    .map(inline);
}
