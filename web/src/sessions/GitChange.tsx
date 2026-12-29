import { useId, useState } from 'react';

import { isApiError } from '../api/errors';
import type { ApproveRequest, Preview, Refusal } from '../api/exec';
import { Text } from '../components/Text/Text';
import { useData, useExecApi, useUiStore } from '../services';
import { useResource, type ReadView, type Resource } from '../state/resource';
import { Asked } from './Asked';
import type { GitBlock } from './change';
import { Warned, type Folds } from './ChangeTable';
import { dismissChange } from './dismiss';
import { GitEdits, type GitEdit } from './GitEdits';
import { GIT_STAGES } from './gitStage';
import { NotAllowed, useMayAct } from './mayAct';
import { Btn, Failure, Spin } from './parts';
import { CannotAct } from './serverStates';

function InCluster({ block, folds }: { block: GitBlock; folds: Folds }) {
  const { render, requests } = block;
  if (render?.state === 'working') {
    return (
      <p className="roll" role="status">
        <Spin />
        <span>Working out what this changes in the cluster</span>
      </p>
    );
  }
  return (
    <>
      {render?.state === 'problem' && (
        <Warned>
          {render.lead && (
            <>
              <b>
                <Text value={render.lead} />
              </b>{' '}
            </>
          )}
          <Text value={render.text} />
        </Warned>
      )}
      {requests.length > 0 && <Asked block={block} folds={folds} />}
      {render?.state === 'done' && requests.length === 0 && <p className="soft">Nothing changes in the cluster.</p>}
    </>
  );
}

/** Where the pull request of a change goes. */
export function Repository({ name }: { name: string }) {
  const branch = useResource(useData().runState).value?.repositories.find((r) => r.name === name)?.targetBranch;
  return (
    <p className="by">
      Pull request to{' '}
      <code>
        <Text value={name} />
      </code>
      {branch && (
        <>
          , into{' '}
          <code>
            <Text value={branch} />
          </code>
        </>
      )}
    </p>
  );
}

/** The two halves of a Git change: what the pull request edits, and what that does to the cluster. */
export function GitParts({ block, edits, folds, preview }: { block: GitBlock; edits: readonly GitEdit[]; folds: Folds; preview: ReadView<Preview> }) {
  return (
    <>
      <section className="part">
        <div className="parthead">
          <h4 aria-level={3}>In git</h4>
          <Repository name={block.repository} />
        </div>
        <GitEdits name={block.name} edits={edits} folds={folds} />
      </section>
      {block.render && (
        <section className="part">
          <div className="parthead">
            <h4 aria-level={3}>In the cluster</h4>
            {GIT_STAGES[block.stage].ahead && <p className="by">Once the pull request is merged and synced</p>}
          </div>
          <InCluster block={block} folds={folds} />
          {preview.error && preview.value === undefined && <Failure error={preview.error} what="what the cluster holds now" retry={preview.refresh} />}
        </section>
      )}
    </>
  );
}

/** A pause ends, so its buttons stay in place, off. Any other refusal takes the button away. */
const onlyPaused = (refusals: readonly Refusal[]): boolean => refusals.every((r) => r.reason === 'ExecutionPaused');

/** Opens a pull request for a change in review, or dismisses it. */
export function GitActs({
  block,
  preview,
  previewResource,
  reread,
  onApproved,
}: {
  block: GitBlock;
  preview: Preview | undefined;
  previewResource: Resource<Preview> | null;
  reread: () => Promise<unknown>;
  /** The approval is recorded and drawn. */
  onApproved: () => void;
}) {
  const { name, review } = block;
  const data = useData();
  const exec = useExecApi();
  const ui = useUiStore();
  const may = useMayAct();
  const cantId = useId();
  const run = useResource(data.runState).value?.resourceVersion;
  /* The preview whose reasons are being confirmed. Another preview has to be confirmed again. */
  const [sure, setSure] = useState<Preview | null>(null);
  const [writing, setWriting] = useState<'open' | 'dismiss' | null>(null);
  const [failure, setFailure] = useState<string | null>(null);
  /* What the server answered instead of recording the last decision. It holds until the run state changes. */
  const [answered, setAnswered] = useState<{ refusals: readonly Refusal[]; run: string | undefined } | null>(null);

  const decide = async (what: 'open' | 'dismiss', send: () => Promise<void>) => {
    setWriting(what);
    setFailure(null);
    setAnswered(null);
    await send();
    setSure(null);
    // Also after a failure: the server may have recorded the decision before its answer was lost.
    await reread();
    setWriting(null);
  };

  const open = (request: ApproveRequest) =>
    decide('open', async () => {
      try {
        const answer = await exec.approve(name, request);
        if (answer.result === 'ReadyForPR') {
          const stored = data.proposal(name);
          const view = stored.get().value;
          if (view) stored.set({ ...view, proposal: { ...view.proposal, status: { ...view.proposal.status, approval: answer.approval } } });
          onApproved();
          return;
        }
        setAnswered({ refusals: answer.refusals, run });
        if (answer.result === 'Changed') previewResource?.set(answer.preview);
        else await previewResource?.refresh();
      } catch (e) {
        setFailure(isApiError(e) && e.message ? e.message : 'Open a pull request failed.');
      }
    });

  const dismiss = (uid: string) =>
    decide('dismiss', async () => {
      const done = await dismissChange({ exec, ui, name, uid, headline: block.headline, label: 'Dismiss' });
      if (done.kind === 'failed') setFailure(done.message);
      if (done.kind === 'refused') {
        setAnswered({ refusals: done.refusals, run });
        await previewResource?.refresh();
      }
    });

  const said = answered?.run === run ? (answered?.refusals ?? []) : [];
  if (!review) {
    return said.length > 0 ? (
      <div className="cfoot">
        <CannotAct refusals={said} />
      </div>
    ) : null;
  }

  const { uid, approval, reasons, cannotDismiss } = review;
  const refusals = review.refusals.length > 0 ? review.refusals : said;
  const canOpen = !may.denied && onlyPaused(review.refusals);
  const canDismiss = !may.denied && onlyPaused(cannotDismiss);
  return (
    <div className="cfoot">
      {refusals.length > 0 && <CannotAct refusals={refusals} id={cantId} />}
      {may.denied && !refusals.some((r) => r.reason === 'NotPermitted') && <NotAllowed id={may.whyId} to="open a pull request or dismiss this change" />}
      {approval && canOpen && sure === preview ? (
        <div className="sure">
          <p>
            <b>Open a pull request anyway?</b>
          </p>
          <ul className="pts">
            {reasons.map((reason) => (
              <li key={reason}>
                <Text value={reason} />
              </li>
            ))}
          </ul>
          <div className="acts">
            <Btn act={`propen:${name}`} pri busy={writing === 'open'} onClick={() => void open(approval)}>
              Open it anyway
            </Btn>
            <Btn act="unsure" disabled={writing !== null} onClick={() => setSure(null)}>
              Cancel
            </Btn>
          </div>
        </div>
      ) : (
        (canOpen || canDismiss) && (
          <div className="acts">
            {canOpen && (
              <Btn
                act={reasons.length > 0 ? `sure:${name}` : `propen:${name}`}
                pri
                busy={writing === 'open'}
                disabled={!approval || writing !== null}
                why={review.refusals.length > 0 ? cantId : undefined}
                onClick={() => {
                  if (!approval || !preview) return;
                  if (reasons.length > 0) setSure(preview);
                  else void open(approval);
                }}
              >
                Open a pull request
              </Btn>
            )}
            {canDismiss && (
              <Btn
                act={`dismiss:${name}`}
                quiet
                busy={writing === 'dismiss'}
                disabled={cannotDismiss.length > 0 || writing !== null}
                why={cannotDismiss.length > 0 ? cantId : undefined}
                onClick={() => void dismiss(uid)}
              >
                Dismiss
              </Btn>
            )}
          </div>
        )
      )}
      {failure && (
        <p className="sendfail" role="alert">
          <Text value={failure} />
        </p>
      )}
    </div>
  );
}
