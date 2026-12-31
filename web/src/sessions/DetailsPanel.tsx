import { useState } from 'react';
import { useNavigate } from 'react-router-dom';

import { isApiError } from '../api/errors';
import type { SessionSummary, WireRecord } from '../api/types';
import { Text } from '../components/Text/Text';
import { routes } from '../routes';
import { useData, useSessionsApi } from '../services';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { changeSummary } from './change';
import { deletion, details, NO_CASE_FILE } from './details';
import { Btn, ObjectName } from './parts';
import { useChange, useMe, useOpenChanges } from './useChange';

function ChangeLink({ sid, name }: { sid: string; name: string }) {
  const navigate = useNavigate();
  const isGit = useResource(useData().proposal(name)).value?.proposal.spec.type === 'Git';
  /* What the cluster holds now comes with the preview of a Git change. */
  const { block } = useChange(name, isGit, null);
  if (!block || block.state === 'gone') return null;
  const line = changeSummary(block);
  return (
    <li>
      <button type="button" data-do={`prop:${name}`} onClick={() => navigate(routes.session(sid, { change: name }))}>
        <b>
          <Text value={line.headline} />
        </b>
        <small>
          <Text value={line.detail} />
        </small>
      </button>
    </li>
  );
}

function Texts({ title, items }: { title: string; items: readonly string[] }) {
  if (items.length === 0) return null;
  return (
    <>
      <h3>{title}</h3>
      <ul className="pts">
        {items.map((t, i) => (
          <li key={i}>
            <Text value={t} />
          </li>
        ))}
      </ul>
    </>
  );
}

function Delete({ summary, onDeleted }: { summary: SessionSummary; onDeleted: (s: SessionSummary) => void }) {
  const sessions = useSessionsApi();
  const open = useOpenChanges();
  const [asking, setAsking] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const { allowed, why } = deletion(summary.proposals.flatMap((p) => open.get(p) ?? []));

  const remove = async () => {
    setDeleting(true);
    setFailure(null);
    try {
      await sessions.remove(summary.id);
      onDeleted(summary);
    } catch (e) {
      setFailure(isApiError(e) && e.message ? e.message : 'The session couldn’t be deleted.');
      setDeleting(false);
    }
  };

  return (
    <section>
      {asking ? (
        <div className="sure">
          <p>
            <b>Delete this session for everyone?</b> Its records are removed and this can’t be undone.
          </p>
          <div className="acts">
            <Btn act={`delyes:${summary.id}`} pri busy={deleting} onClick={() => void remove()}>
              Delete
            </Btn>
            <Btn act="delno" disabled={deleting} onClick={() => setAsking(false)}>
              Keep it
            </Btn>
          </div>
        </div>
      ) : (
        <>
          <Btn act={`del:${summary.id}`} disabled={!allowed} onClick={() => setAsking(true)}>
            Delete this session
          </Btn>
          {why && <p className="soft">{why}</p>}
        </>
      )}
      {failure && (
        <p className="sendfail" role="alert">
          <Text value={failure} />
        </p>
      )}
    </section>
  );
}

export function DetailsPanel({
  summary,
  records,
  close,
  onDeleted,
}: {
  summary: SessionSummary;
  records: readonly WireRecord[];
  close: () => void;
  onDeleted: (s: SessionSummary) => void;
}) {
  const me = useMe();
  const d = details(records, summary, me);
  return (
    <>
      <header>
        <h2>Details</h2>
        <button type="button" className="btn quiet small icon" data-do="det" aria-label="Close details" onClick={close}>
          <Icon name="close" />
        </button>
      </header>
      <section>
        <h2>Case file</h2>
        {d.caseFile ? (
          <>
            <Texts title="Findings" items={d.caseFile.findings} />
            {d.caseFile.hypotheses.length > 0 && (
              <>
                <h3>Hypotheses</h3>
                <ul className="pts">
                  {d.caseFile.hypotheses.map((h, i) => (
                    <li key={i} className={`hyp ${h.status}`}>
                      <Icon name={h.icon} />
                      <span>
                        <Text value={h.text} /> <small>{h.word}</small>
                      </span>
                    </li>
                  ))}
                </ul>
              </>
            )}
            <Texts title="Open questions" items={d.caseFile.openQuestions} />
            <Texts title="Next steps" items={d.caseFile.nextSteps} />
          </>
        ) : (
          <p className="soft">{NO_CASE_FILE}</p>
        )}
      </section>
      {d.changes.length > 0 && (
        <section>
          <h2>Changes</h2>
          <ul className="links">
            {d.changes.map((name) => (
              <ChangeLink key={name} sid={summary.id} name={name} />
            ))}
          </ul>
        </section>
      )}
      {d.objects.length > 0 && (
        <section>
          <h2>Objects Kaddie read</h2>
          <ul className="objs">
            {d.objects.map((o, i) => (
              <li key={i}>
                <small>
                  <Text value={o.kind} />
                </small>{' '}
                <ObjectName object={o} />
              </li>
            ))}
          </ul>
          {d.moreObjects && <p className="soft">{d.moreObjects}</p>}
        </section>
      )}
      <section>
        <h2>Usage</h2>
        <dl>
          {d.usage.map((u) => (
            <div key={u.label} style={{ display: 'contents' }}>
              <dt>{u.label}</dt>
              <dd>
                {u.code ? (
                  <code>
                    <Text value={u.value} />
                  </code>
                ) : (
                  <Text value={u.value} />
                )}
              </dd>
            </div>
          ))}
        </dl>
      </section>
      <Delete key={summary.id} summary={summary} onDeleted={onDeleted} />
    </>
  );
}
