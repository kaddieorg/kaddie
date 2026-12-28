import { render } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { hostileRecords, LITERALS } from '../test/corpus';
import { MarkdownText } from './MarkdownText';
import { parseMarkdown } from './markdown';

describe('parseMarkdown', () => {
  it('reads paragraphs and inline code, and nothing else', () => {
    expect(parseMarkdown('The limit is `768Mi` now.\n\n# Not a heading\n- not a list **not bold**')).toEqual([
      [
        { kind: 'text', text: 'The limit is ' },
        { kind: 'code', text: '768Mi' },
        { kind: 'text', text: ' now.' },
      ],
      [{ kind: 'text', text: '# Not a heading\n- not a list **not bold**' }],
    ]);
  });

  it('closes a code span with a run of the same length, and leaves an unmatched one as text', () => {
    expect(parseMarkdown('`` a ` b `` and `open')).toEqual([
      [
        { kind: 'code', text: 'a ` b' },
        { kind: 'text', text: ' and `open' },
      ],
    ]);
  });

  it('has nothing to draw for nothing', () => {
    expect(parseMarkdown(' \n\n ')).toEqual([]);
  });
});

/* Everything a hostile model can write that the corpus holds. */
const hostile = hostileRecords().flatMap((r) => JSON.stringify(r.data).match(/"(?:[^"\\]|\\.)*"/g) ?? []).map((s) => JSON.parse(s) as string);

const draw = (source: string) => render(<MarkdownText source={source} />).container;

describe('Markdown of hostile text', () => {
  it('makes no element outside the subset, and adds no attribute that could load or link', () => {
    for (const source of [...hostile, ...LITERALS, `\`${LITERALS.join(' ')}\``]) {
      for (const el of draw(source).querySelectorAll('*')) {
        expect(['P', 'CODE', 'SPAN']).toContain(el.tagName);
        expect(el.getAttributeNames().filter((a) => a !== 'class' && a !== 'title')).toEqual([]);
        if (el.tagName === 'SPAN') expect(el.className).toMatch(/^(text text-inline|text-escape)$/);
      }
    }
    expect((window as { __pwned?: unknown }).__pwned).toBeUndefined();
  });

  it('shows what was written as characters, with invisible ones as escapes', () => {
    const text = draw(LITERALS.join('\n\n')).textContent ?? '';
    for (const literal of LITERALS.slice(0, 6)) expect(text).toContain(literal);
    expect(text).toContain('invoice\\u{202E}txt.exe');
    expect(text).toContain('pass\\u{200B}word');
  });

  it('draws a code span as code', () => {
    expect(draw('set `<b>x</b>`').querySelector('p > code')?.textContent).toBe('<b>x</b>');
  });
});
