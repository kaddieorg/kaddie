import { fireEvent, render, screen } from '@testing-library/react';
import { useState } from 'react';
import { describe, expect, it } from 'vitest';

import { GitEdits, type GitEdit } from './GitEdits';

function Edits({ edits, cut }: { edits: GitEdit[]; cut?: boolean }) {
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const folds = {
    get: (key: string) => open[key],
    set: (keys: readonly string[], to: boolean) => setOpen((was) => ({ ...was, ...Object.fromEntries(keys.map((k) => [k, to])) })),
  };
  return <GitEdits name="p1" edits={edits} folds={folds} cut={cut} />;
}

const create = (path: string, lines = 1): GitEdit => ({ operation: 'Create', path, content: Array.from({ length: lines }, (_, i) => `line ${i + 1}\n`).join('') });
const edit: GitEdit = { operation: 'Edit', path: 'values.yaml', oldText: 'cpu: 1\nmemory: 1Gi\n', newText: 'cpu: 1\nmemory: 2Gi\nreplicas: 2\n' };
const remove: GitEdit = { operation: 'Delete', path: 'old.yaml' };
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }));
const shown = () => [...document.querySelectorAll('pre > span')].map((l) => l.textContent);

describe('GitEdits', () => {
  it('draws one file whole, with no row to open', () => {
    render(<Edits edits={[edit]} />);
    expect(screen.getByText('values.yaml')).toBeTruthy();
    expect(shown()).toEqual(['  cpu: 1', '- memory: 1Gi', '+ memory: 2Gi', '+ replicas: 2']);
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('draws a line the edit keeps as context, though the old text stops at its end', () => {
    render(<Edits edits={[{ operation: 'Edit', path: 'values.yaml', oldText: 'sources:', newText: 'sources:\n  - name: catalog' }]} />);
    expect(shown()).toEqual(['  sources:', '+   - name: catalog']);
  });

  it('opens three files, counts their lines, and has nothing to open for a deleted one', () => {
    render(<Edits edits={[edit, create('new.yaml', 3), remove]} />);
    expect(screen.getAllByRole('button').map((b) => [b.textContent, b.getAttribute('aria-expanded')])).toEqual([
      ['2 lines added, 1 removed+2 −1', 'true'],
      ['3 lines added+3', 'true'],
    ]);
    press('3 lines added');
    expect(shown()).toHaveLength(4);
  });

  it('starts more than three files closed under their count, and opens and closes them all', () => {
    render(<Edits edits={[edit, create('a.yaml'), create('b.yaml'), remove]} />);
    expect(screen.getByText('4 files · 4 lines added, 1 removed')).toBeTruthy();
    expect(shown()).toEqual([]);
    press('Show all lines');
    expect(shown()).toHaveLength(6);
    press('Hide all lines');
    expect(shown()).toEqual([]);
  });

  it('cuts an edit of more than 16 lines to 12', () => {
    const { unmount } = render(<Edits edits={[create('a.yaml', 16)]} />);
    expect(shown()).toHaveLength(16);
    unmount();
    render(<Edits edits={[create('a.yaml', 17)]} />);
    expect(shown()).toHaveLength(12);
    press('Show all 17 lines');
    expect(shown()).toHaveLength(17);
    press('Show fewer lines');
    expect(shown()).toHaveLength(12);
  });

  it('stops a long list after six files on a Feed card', () => {
    render(<Edits edits={Array.from({ length: 8 }, (_, i) => create(`${i}.yaml`))} cut />);
    expect(screen.getAllByRole('listitem')).toHaveLength(6);
    expect(screen.queryByRole('button', { name: 'Show all lines' })).toBeNull();
    press('Show all 8 files');
    expect(screen.getAllByRole('listitem')).toHaveLength(8);
    press('Show the first 6 files');
    expect(screen.getAllByRole('listitem')).toHaveLength(6);
  });

  it('leaves an empty line empty and shows a hidden character as its code', () => {
    render(<Edits edits={[{ operation: 'Create', path: 'a.yaml', content: 'a\n\nb\u202e\n' }]} />);
    expect(shown()).toEqual(['+ a', '+ ', '+ b\\u{202E}']);
  });
});
