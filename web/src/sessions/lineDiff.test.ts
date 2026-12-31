import { describe, expect, it } from 'vitest';

import { editDiff, lineDiff } from './lineDiff';

const diff = (before: string, after: string) => lineDiff(before, after).map((l) => l.mark + l.text);

describe('editDiff', () => {
  const edit = (before: string, after: string) => editDiff(before, after).map((l) => l.mark + l.text);

  it('keeps the last line of the old text as context when lines follow it in the new one', () => {
    expect(edit('sources:', 'sources:\n  - name: catalog')).toEqual([' sources:', '+  - name: catalog']);
    expect(edit('a\r\nb', 'a\r\nb\r\nc')).toEqual([' a\r', ' b\r', '+c\r']);
  });

  it('keeps it when the lines after it go', () => {
    expect(edit('sources:\n  - name: catalog', 'sources:')).toEqual([' sources:', '-  - name: catalog']);
  });

  it('shows an edit that joins its last line to the next one', () => {
    expect(edit('a\nb\n', 'a\nb')).toEqual([' a', '-b', '+b']);
  });

  it('only removes the lines of a text replaced by nothing', () => {
    expect(edit('a\nb', '')).toEqual(['-a', '-b']);
  });
});

describe('lineDiff', () => {
  it('keeps shared lines as context around what changed', () => {
    expect(diff('a: 1\nb: 2\nc: 3\nd: 4\n', 'a: 1\nb: 5\nc: 3\nnew: 1\nd: 4\n')).toEqual([' a: 1', '-b: 2', '+b: 5', ' c: 3', '+new: 1', ' d: 4']);
  });

  it('adds every line of a created file and removes every line of an emptied one', () => {
    expect(diff('', 'a\n\nb\n')).toEqual(['+a', '+', '+b']);
    expect(diff('a\nb\n', '')).toEqual(['-a', '-b']);
    expect(diff('', '')).toEqual([]);
  });

  it('shows a newline lost at the end as a change', () => {
    expect(diff('a\nb', 'a\nc')).toEqual([' a', '-b', '+c']);
    expect(diff('a\nb\n', 'a\nb')).toEqual([' a', '-b', '+b']);
  });

  it('shows a changed line ending as a change', () => {
    expect(diff('a\r\nb\r\n', 'a\r\nc\r\n')).toEqual([' a\r', '-b\r', '+c\r']);
    expect(diff('a\r\n', 'a\n')).toEqual(['-a\r', '+a']);
  });

  it('compares two 64 KiB texts of one-character lines within a second', () => {
    const before = 'a\n'.repeat(32_768);
    const after = 'b\n'.repeat(32_768);
    const started = performance.now();
    const out = lineDiff(before, after);
    expect(performance.now() - started).toBeLessThan(1000);
    expect(out.filter((l) => l.mark === '-')).toHaveLength(32_768);
    expect(out.filter((l) => l.mark === '+')).toHaveLength(32_768);
  });
});
