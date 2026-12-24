import type { FieldChange, Finding, RequestPreview } from '../../api/exec';
import { CopyButton } from '../../components/CopyLink';
import { HighRiskFlag, reasonOf } from '../../components/HighRiskFlag';
import { Text } from '../../components/Text';
import { unchecked, type RequestFields } from './model';

const json = (v: unknown): string => JSON.stringify(v) ?? '';

export function Diff({ diff, withheld = false }: { diff: FieldChange[]; withheld?: boolean }) {
  if (diff.length === 0) return withheld ? null : <p className="muted">The dry run changes no field.</p>;
  const hidden = <span className="muted">(not shown)</span>;
  return (
    <table className="diff-table">
      <caption className="visually-hidden">Fields this request changes</caption>
      <thead>
        <tr>
          <th scope="col">Field</th>
          <th scope="col">Before</th>
          <th scope="col">After</th>
          <th scope="col">Made by</th>
        </tr>
      </thead>
      <tbody>
        {diff.map((c, i) => (
          <tr key={i}>
            <th scope="row">
              <Text value={c.path} />
            </th>
            <td>{withheld ? hidden : c.before === undefined ? <span className="muted">(added)</span> : <Text value={json(c.before)} />}</td>
            <td>{withheld ? hidden : c.after === undefined ? <span className="muted">(removed)</span> : <Text value={json(c.after)} />}</td>
            <td>{c.admission ? 'A mutating admission webhook' : 'The request'}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export interface RequestViewProps {
  index: number;
  total: number;
  request: RequestFields;
  findings: Finding[];
  preview?: RequestPreview | undefined;
  previewState?: 'running' | 'ready' | 'none';
  applied?: boolean;
}

export function RequestView({ index, total, request: r, findings, preview, previewState = 'none', applied = false }: RequestViewProps) {
  const n = index + 1;
  const resource = r.subresource ? `${r.resource}/${r.subresource}` : r.resource;
  const target = [r.namespace, r.name].filter(Boolean).join('/');
  // The first request is sent even when its dry run failed, so only a later one stops the execution.
  const stops = index > 0 && preview !== undefined && unchecked(preview.dryRun);
  return (
    <section className="request" aria-label={`Request ${n} of ${total}`}>
      <h3>
        Request {n} of {total}: <Text value={`${r.verb} ${resource}${target ? ` ${target}` : ''}`} />
      </h3>
      {findings.length > 0 ? <HighRiskFlag reasons={findings.map(reasonOf)} /> : null}
      <dl className="request-fields">
        <dt>Verb</dt>
        <dd>
          <Text value={r.verb} />
        </dd>
        <dt>apiVersion</dt>
        <dd>
          <Text value={r.apiVersion} />
        </dd>
        <dt>Resource</dt>
        <dd>
          <Text value={r.resource} />
        </dd>
        <dt>Subresource</dt>
        <dd>{r.subresource ? <Text value={r.subresource} /> : <span className="muted">none</span>}</dd>
        <dt>Namespace</dt>
        <dd>{r.namespace ? <Text value={r.namespace} /> : <span className="muted">none (cluster scope)</span>}</dd>
        <dt>Name</dt>
        <dd>{r.name ? <Text value={r.name} /> : <span className="muted">none</span>}</dd>
        <dt>Patch type</dt>
        <dd>{r.patchType ? <Text value={r.patchType} /> : <span className="muted">none</span>}</dd>
      </dl>
      <p className="field-label">Body, exactly as stored ({r.body.length.toLocaleString('en-US')} characters)</p>
      {r.body === '' ? (
        <p className="muted">No body.</p>
      ) : (
        <>
          <div className="request-body" role="region" aria-label={`Body of request ${n}`} tabIndex={0}>
            <Text value={r.body} block />
          </div>
          <CopyButton text={r.body} label="Copy body" ariaLabel={`Copy body of request ${n}`} />
        </>
      )}
      {applied || preview?.dryRun.reason === 'Applied' ? (
        <div className="request-preview">
          <p>Applied.</p>
        </div>
      ) : preview ? (
        <div className="request-preview">
          <p className="field-label">Preview</p>
          <p>
            {preview.dryRun.reason === 'NotPreviewed' ? (
              'Not previewed: no dry run runs for a request that can’t be acted on.'
            ) : preview.dryRun.ok ? (
              'Dry run succeeded.'
            ) : stops ? (
              <>
                Couldn’t be checked yet.
                {preview.dryRun.message ? (
                  <>
                    {' '}
                    Server says{preview.dryRun.status ? ` (${preview.dryRun.status} ${preview.dryRun.reason ?? ''})` : ''}:{' '}
                    <Text value={preview.dryRun.message} />
                  </>
                ) : null}
              </>
            ) : (
              <>
                Dry run failed
                {preview.dryRun.status ? ` (${preview.dryRun.status}${preview.dryRun.reason ? ` ${preview.dryRun.reason}` : ''})` : ''}
                {preview.dryRun.message ? (
                  <>
                    : <Text value={preview.dryRun.message} />
                  </>
                ) : (
                  '.'
                )}
              </>
            )}
          </p>
          {stops ? <p role="note">Execution stops before this request so you can check it.</p> : null}
          {preview.likelyToFail ? (
            <p role="note" className="likely-fail">
              This request will probably fail: the dry run was denied for lack of permission. You may still proceed.
            </p>
          ) : null}
          {preview.valuesWithheld ? <p role="note">{preview.valuesWithheld}</p> : null}
          {preview.dryRun.reason !== 'NotPreviewed' && !(stops && preview.diff.length === 0) ? <Diff diff={preview.diff} withheld={preview.valuesWithheld !== undefined} /> : null}
        </div>
      ) : previewState === 'running' ? (
        <p className="muted" aria-busy="true">
          Preview running…
        </p>
      ) : null}
    </section>
  );
}
