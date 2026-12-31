import { Fragment, type CSSProperties, type ReactNode } from 'react';

import { Text } from '../components/Text/Text';
import { Icon } from '../ui/Icon';
import { cutSteps, STEPS_MOST, STEPS_TOGGLE, type OpenBlock, type RequestView } from './change';
import { CELL_WORDS, fieldTable, pathCell, type Cell } from './fields';
import { ObjectName } from './parts';

/** Which rows of a change the person has opened or closed. Absent means as the change starts. */
export interface Folds {
  get: (key: string) => boolean | undefined;
  set: (keys: readonly string[], open: boolean) => void;
}

/** A field path that may break after a dot and before a bracket. */
function Path({ value }: { value: string }) {
  return (
    <>
      {value.split(/(?<=\.)|(?=\[)/).map((part, i) => (
        <Fragment key={i}>
          {(i > 0 || part.startsWith('[')) && <wbr />}
          <Text value={part} />
        </Fragment>
      ))}
      {value.endsWith('.') && <wbr />}
    </>
  );
}

const UNREAD = 'Couldn’t read';
const WITHHELD = 'Not shown';

function CellValue({ cell }: { cell: Cell }) {
  if (cell.kind === 'value') {
    return (
      <code className={cell.text.includes('\n') ? 'multiline' : undefined}>
        <Text value={cell.text} />
      </code>
    );
  }
  const word = cell.kind === 'unknown' ? UNREAD : cell.kind === 'withheld' ? WITHHELD : CELL_WORDS[cell.kind];
  return <span className="soft">{word}</span>;
}

const depth = (d: number) => ({ '--d': d }) as CSSProperties;

function Fields({ request, id, folds }: { request: RequestView; id: string; folds: Folds }) {
  if (request.fields.length === 0 || request.verbWord === 'Delete') return null;
  const key = `rows:${id}`;
  const all = folds.get(key) ?? false;
  const { rows, toggle } = fieldTable(request.fields, all);
  return (
    <>
      <table>
        <thead>
          <tr>
            <th scope="col">Field</th>
            {request.now && <th scope="col">Now</th>}
            <th scope="col">{request.valueHeader}</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row, i) => {
            if (row.kind === 'group') {
              return (
                <tr key={i} className="grp">
                  <th scope="rowgroup" colSpan={request.now ? 3 : 2} style={depth(row.depth)}>
                    <Path value={row.label} />
                  </th>
                </tr>
              );
            }
            const { parent, leaf } = pathCell(row.label);
            return (
              <tr key={i}>
                <th scope="row" style={depth(row.depth)}>
                  {parent && (
                    <span className="soft">
                      <Path value={parent} />
                    </span>
                  )}
                  <Path value={leaf} />
                </th>
                {row.field.now && (
                  <td>
                    <CellValue cell={row.field.now} />
                  </td>
                )}
                <td className="new">
                  <CellValue cell={row.field.proposed} />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {toggle && (
        <button type="button" className="wtog" data-do={`fold:${key}`} aria-expanded={all} onClick={() => folds.set([key], !all)}>
          <Icon name="down" className="chev" />
          <span>{toggle}</span>
        </button>
      )}
    </>
  );
}

/** A line that a person should read before acting. */
export function Warned({ children }: { children: ReactNode }) {
  return (
    <p className="kube">
      <Icon name="bad" />
      <span>{children}</span>
    </p>
  );
}

/** What comparing a request with the cluster found, and what became of it. */
export function Said({ request: { notes, result } }: { request: RequestView }) {
  return (
    <>
      {notes.map((note) => (
        <Warned key={note}>
          <Text value={note} />
        </Warned>
      ))}
      {result && (
        <p className={`res1 ${result.outcome}`}>
          <Icon name={result.icon} />
          <span>
            <Text value={result.text} />
          </span>
        </p>
      )}
    </>
  );
}

function Body({ request, id, folds }: { request: RequestView; id: string; folds: Folds }) {
  const { test } = request;
  return (
    <>
      <Fields request={request} id={id} folds={folds} />
      <Said request={request} />
      {test && (
        <>
          <p className={`res1 ${test.tone}`}>
            <Icon name={test.icon} />
            <span>
              {test.lead && (
                <>
                  <b>{test.lead}</b>{' '}
                </>
              )}
              <Text value={test.text} />
            </span>
          </p>
          {test.message !== null && (
            <pre className={test.tone === 'Wait' ? 'plain' : ''}>
              <Text value={test.message} />
            </pre>
          )}
        </>
      )}
    </>
  );
}

const hasBody = (r: RequestView): boolean => r.fields.length > 0 || r.notes.length > 0 || r.result !== null || r.test !== null;

function What({ request }: { request: RequestView }): ReactNode {
  return (
    <>
      <b>{request.verbWord}</b> <Text value={request.object.kind} /> <ObjectName object={request.object} exists={request.exists} />
    </>
  );
}

/** What an access request shows in place of requests. */
export function AccessTable({ access }: { access: NonNullable<OpenBlock['access']> }) {
  return (
    <div className="req">
      <p className="reqhead">
        <b>Adds read access</b>
      </p>
      <table>
        <tbody>
          <tr>
            <th scope="row">API group</th>
            <td>
              <code>
                <Text value={access.group} />
              </code>
            </td>
          </tr>
          <tr>
            <th scope="row">Resource</th>
            <td>
              <code>
                <Text value={access.resource} />
              </code>
            </td>
          </tr>
          <tr>
            <th scope="row">Allows</th>
            <td>{access.allows}</td>
          </tr>
          <tr>
            <th scope="row">Where</th>
            <td>{access.where}</td>
          </tr>
        </tbody>
      </table>
    </div>
  );
}

/** `cut` is how a Feed card draws it: no button for every row at once, and a long list stops after six rows, not twenty. */
export function ChangeTable({ block, folds, cut = false }: { block: Pick<OpenBlock, 'name' | 'requests' | 'count'>; folds: Folds; cut?: boolean | undefined }) {
  const { requests, name, count } = block;
  const isOpen = (r: RequestView) => !hasBody(r) || (folds.get(`req:${name}:${r.index}`) ?? r.startsOpen);
  const [only] = requests;
  if (requests.length === 1 && only) {
    return (
      <div className="req">
        <p className="reqhead">
          <What request={only} />
        </p>
        <Body request={only} id={`${name}:0`} folds={folds} />
      </div>
    );
  }
  const allOpen = requests.every(isOpen);
  const cutKey = `steps:${name}`;
  const all = folds.get(cutKey) ?? false;
  const list = cutSteps(requests.length, all, cut ? undefined : STEPS_MOST);
  return (
    <>
      {count && (
        <div className="stepsum">
          <p>{count}</p>
          {!cut && (
            <button
              type="button"
              className="steptog solo"
              data-do={`stepall:${name}`}
              data-n={requests.length}
              aria-expanded={allOpen}
              onClick={() =>
                folds.set(
                  requests.map((r) => `req:${name}:${r.index}`),
                  !allOpen,
                )
              }
            >
              <span>{allOpen ? STEPS_TOGGLE.hide : STEPS_TOGGLE.show}</span>
              <Icon name="down" className="chev" />
            </button>
          )}
        </div>
      )}
      <ol className="steps">
        {requests.slice(0, list.shown).map((r) => {
          const open = isOpen(r);
          const key = `req:${name}:${r.index}`;
          return (
            <li key={r.index} className="req step">
              <div className="reqhead">
                <span className="stepn">{r.index + 1}</span>
                <span className="what">
                  <What request={r} />
                </span>
                {r.mark && !open ? (
                  <span className={`mark ${r.mark.tone}`} title={r.mark.word}>
                    <Icon name={r.mark.icon} />
                    <span className="vh">{r.mark.word}</span>
                  </span>
                ) : (
                  <span />
                )}
                {r.toggle !== null && (
                  <button type="button" className="steptog" data-do={`fold:${key}`} aria-expanded={open} onClick={() => folds.set([key], !open)}>
                    <span>{r.toggle}</span>
                    <Icon name="down" className="chev" />
                  </button>
                )}
              </div>
              {open && hasBody(r) && (
                <div className="stepbody">
                  <Body request={r} id={`${name}:${r.index}`} folds={folds} />
                </div>
              )}
            </li>
          );
        })}
      </ol>
      {list.toggle && (
        <button type="button" className="wtog" data-do={`fold:${cutKey}`} aria-expanded={all} onClick={() => folds.set([cutKey], !all)}>
          <Icon name="down" className="chev" />
          <span>{list.toggle}</span>
        </button>
      )}
    </>
  );
}
