import { useMemo } from 'react';

import { Text } from '../components/Text/Text';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { cutSteps } from './change';
import type { Folds } from './ChangeTable';
import { editDiff, lineDiff, type DiffLine } from './lineDiff';

/** One file edit of a Git change (pkg/apis/v1alpha1 GitEdit). */
export type GitEdit =
  | { operation: 'Create'; path: string; content: string }
  | { operation: 'Edit'; path: string; oldText: string; newText: string }
  | { operation: 'Delete'; path: string };

/** A longer list of files starts closed. */
const FILES_OPEN = 3;
/** An edit of more than LINES_CAP lines shows LINES_SHOWN and a button for the rest. */
const LINES_CAP = 16;
const LINES_SHOWN = 12;

const LINE_CLASS = { '+': 'add', '-': 'del', ' ': undefined } as const;

function editLines(edit: GitEdit): DiffLine[] {
  switch (edit.operation) {
    case 'Create':
      return lineDiff('', edit.content);
    case 'Edit':
      return editDiff(edit.oldText, edit.newText);
    case 'Delete':
      return [];
  }
}

/** "6 lines added, 4 removed". */
function lineWords(added: number, removed: number): string {
  const words = [];
  if (added) words.push(`${plural(added, 'line')} added`);
  if (removed) words.push(`${added ? removed : plural(removed, 'line')} removed`);
  return words.join(', ');
}

function What({ edit }: { edit: GitEdit }) {
  return (
    <>
      <b>{edit.operation}</b>{' '}
      <code>
        <Text value={edit.path} />
      </code>
    </>
  );
}

function More({ id, open, words, folds }: { id: string; open: boolean; words: string; folds: Folds }) {
  return (
    <button type="button" className="wtog" data-do={`fold:${id}`} aria-expanded={open} onClick={() => folds.set([id], !open)}>
      <Icon name="down" className="chev" />
      <span>{words}</span>
    </button>
  );
}

function Lines({ lines, id, folds }: { lines: readonly DiffLine[]; id: string; folds: Folds }) {
  if (lines.length === 0) return null;
  const long = lines.length > LINES_CAP;
  const all = !long || (folds.get(id) ?? false);
  return (
    <>
      <pre className="plain diff">
        {(all ? lines : lines.slice(0, LINES_SHOWN)).map((line, i) => (
          <span key={i} className={LINE_CLASS[line.mark]}>
            {line.mark} {line.text && <Text value={line.text} />}
          </span>
        ))}
      </pre>
      {long && <More id={id} open={all} words={all ? 'Show fewer lines' : `Show all ${lines.length} lines`} folds={folds} />}
    </>
  );
}

/**
 * The files a Git change edits, each with its lines. `name` is the change's name. `cut` is how a Feed card draws
 * it: no button for every file at once, and a long list stops after six.
 */
export function GitEdits({ name, edits, folds, cut = false }: { name: string; edits: readonly GitEdit[]; folds: Folds; cut?: boolean }) {
  const files = useMemo(
    () =>
      edits.map((edit, i) => {
        const lines = editLines(edit);
        const added = lines.filter((l) => l.mark === '+').length;
        const removed = lines.filter((l) => l.mark === '-').length;
        return { edit, lines, added, removed, foldable: added + removed > 0, key: `edit:${name}:${i}`, linesKey: `lines:${name}:${i}` };
      }),
    [edits, name],
  );
  const [only] = files;
  if (files.length === 1 && only) {
    return (
      <div className="req">
        <p className="reqhead">
          <What edit={only.edit} />
        </p>
        <Lines lines={only.lines} id={only.linesKey} folds={folds} />
      </div>
    );
  }

  const many = files.length > FILES_OPEN;
  const isOpen = (key: string) => folds.get(key) ?? !many;
  const foldable = files.filter((f) => f.foldable);
  const allOpen = foldable.every((f) => isOpen(f.key));
  const total = lineWords(
    files.reduce((n, f) => n + f.added, 0),
    files.reduce((n, f) => n + f.removed, 0),
  );
  const cutKey = `edits:${name}`;
  const few = cut ? cutSteps(files.length, false).shown : files.length;
  const allFiles = few === files.length || (folds.get(cutKey) ?? false);
  return (
    <>
      {many && (
        <div className="stepsum">
          <p>{[plural(files.length, 'file'), total].filter(Boolean).join(' · ')}</p>
          {!cut && foldable.length > 0 && (
            <button
              type="button"
              className="steptog solo"
              data-do={`editall:${name}`}
              data-n={files.length}
              aria-expanded={allOpen}
              onClick={() =>
                folds.set(
                  foldable.map((f) => f.key),
                  !allOpen,
                )
              }
            >
              <span>{allOpen ? 'Hide all lines' : 'Show all lines'}</span>
              <Icon name="down" className="chev" />
            </button>
          )}
        </div>
      )}
      <ul className="steps files">
        {(allFiles ? files : files.slice(0, few)).map((f) => {
          const open = f.foldable && isOpen(f.key);
          return (
            <li key={f.key} className="req step">
              <div className="reqhead">
                <span className="what">
                  <What edit={f.edit} />
                </span>
                {f.foldable && (
                  <button type="button" className="steptog" data-do={`fold:${f.key}`} aria-expanded={open} onClick={() => folds.set([f.key], !open)}>
                    <span className="vh">{lineWords(f.added, f.removed)}</span>
                    <span aria-hidden="true">{[f.added && `+${f.added}`, f.removed && `−${f.removed}`].filter(Boolean).join(' ')}</span>
                    <Icon name="down" className="chev" />
                  </button>
                )}
              </div>
              {open && (
                <div className="stepbody">
                  <Lines lines={f.lines} id={f.linesKey} folds={folds} />
                </div>
              )}
            </li>
          );
        })}
      </ul>
      {few < files.length && <More id={cutKey} open={allFiles} words={allFiles ? `Show the first ${few} files` : `Show all ${files.length} files`} folds={folds} />}
    </>
  );
}
