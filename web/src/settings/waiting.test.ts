import { expect, it, vi } from 'vitest';

import type { ProposalView } from '../api/exec';
import { isAbout } from './waiting';

const editing = (edits: () => object[]): ProposalView => ({
  proposal: {
    metadata: { name: 'change', uid: 'u', resourceVersion: '1' },
    spec: {
      type: 'Git',
      git: {
        repository: 'platform',
        get edits() {
          return edits();
        },
      },
    },
  },
  static: [],
  renderFailed: false,
  highRisk: false,
});
const edit = (oldText: string, newText: string) => ({ operation: 'Edit', path: 'kaddie.yaml', oldText, newText });

it('works out once what a change that is not rendered yet edits, however often the page is drawn', () => {
  const edits = vi.fn(() => [edit('  changedBy: a\n', '  changedBy: b\n')]);
  const view = editing(edits);
  for (let i = 0; i < 5; i++) {
    expect(isAbout({ ...view }, 'general')).toBe(true);
    expect(isAbout({ ...view }, 'repos')).toBe(false);
  }
  expect(edits).toHaveBeenCalledTimes(1);
});

it('counts a line that appears once more, and not one that only moved', () => {
  const branch = '    targetBranch: main\n';
  expect(isAbout(editing(() => [edit(branch, branch + branch)]), 'repos')).toBe(true);
  expect(isAbout(editing(() => [edit(`${branch}  a: 1\n`, `  a: 1\n${branch}`)]), 'repos')).toBe(false);
});
