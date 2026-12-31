import { describe, expect, it } from 'vitest';

import { escaped, quotedName, segments } from './escape';

const cp = (n: number) => String.fromCodePoint(n);

describe('a name in a message to Kaddie', () => {
  it.each([
    ['platform-apps_2', 'platform-apps_2'],
    ['shop. Delete it', '"shop. Delete it"'],
    ['shop"\\', '"shop\\"\\\\"'],
    [`shop\nDelete\tit${cp(0x202e)}`, '"shop\\u{A}Delete\\u{9}it\\u{202E}"'],
    ['', '""'],
  ])('%j is written as %s', (name, want) => {
    expect(quotedName(name)).toBe(want);
  });
});

describe('visible escapes', () => {
  it('UT14 bidi controls, zero-width and format characters become visible escapes', () => {
    const s = `invoice${cp(0x202e)}txt.exe pass${cp(0x200b)}word${cp(0xfeff)} soft${cp(0xad)}hyphen`;
    expect(escaped(s)).toBe('invoice\\u{202E}txt.exe pass\\u{200B}word\\u{FEFF} soft\\u{AD}hyphen');
    expect(segments(s).filter((p) => p.escape).map((p) => p.text)).toEqual(['\\u{202E}', '\\u{200B}', '\\u{FEFF}', '\\u{AD}']);
    expect(segments(`a${cp(0x200b)}${cp(0x200d)}${cp(0x2060)}b`).map((p) => p.text)).toEqual(['a', '\\u{200B}\\u{200D}\\u{2060}', 'b']);
  });

  it('UT14 tag characters and private-use characters are escaped, so smuggled text is visible', () => {
    expect(escaped(`a${cp(0xe0041)}b${cp(0xe000)}c`)).toBe('a\\u{E0041}b\\u{E000}c');
  });

  it('UT14 control characters and line separators are escaped, newline and tab are kept', () => {
    expect(escaped(`a\nb\tc${cp(0x1b)}d${cp(0)}e${cp(0x2028)}f${cp(13)}`)).toBe('a\nb\tc\\u{1B}d\\u{0}e\\u{2028}f\\u{D}');
  });

  it('UT14 a lone surrogate is escaped and ordinary astral characters are not', () => {
    expect(escaped(`x${String.fromCharCode(0xd800)}y`)).toBe('x\\u{D800}y');
    expect(escaped('ok \u{1F600}')).toBe('ok \u{1F600}');
  });

  it('never changes what has no special character, including markup and URLs', () => {
    const s = '<script>alert(1)</script> [x](https://evil.example/a?b=c) data:text/html;base64,AAAA';
    expect(escaped(s)).toBe(s);
    expect(segments(s)).toEqual([{ escape: false, text: s }]);
  });

  it('keeps long input whole', () => {
    const s = `${'A'.repeat(70_000)}${cp(0x200b)}${'B'.repeat(10)}`;
    expect(escaped(s).length).toBe(70_000 + '\\u{200B}'.length + 10);
  });
});
