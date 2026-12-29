import { Fragment, useId, useState } from 'react';

import { isApiError } from '../api/errors';
import type { ApproveRequest, Preview, Refusal } from '../api/exec';
import { Text } from '../components/Text/Text';
import { useData, useExecApi, useUiStore } from '../services';
import { useResource, type ReadView, type Resource } from '../state/resource';
import { plural } from '../ui/words';
import { Asked } from './Asked';
import { comparesLive, type GitBlock, type Reason } from './change';
import { Warned, type Folds } from './ChangeTable';
import { dismissChange } from './dismiss';
import { GitEdits, type GitEdit } from './GitEdits';
import { GIT_STAGES } from './gitStage';
import { NotAllowed, useMayAct } from './mayAct';
import { Btn, Code, Failure, Spin } from './parts';
import { CannotAct, Moved } from './serverStates';

/** Why the render doesn't say everything that the change does. */
export function RenderProblem({ render }: Pick<GitBlock, 'render'>) {
  if (render?.state !== 'problem') return null;
  return (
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
  );
}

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
      <RenderProblem render={render} />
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
          {comparesLive(block.stage) && preview.error && preview.value === undefined && <Failure error={preview.error} what="what the cluster holds now" retry={preview.refresh} />}
        </section>
      )}
    </>
  );
}

/** A pause ends, so its buttons stay in place, off. Any other refusal takes the button away. */
const onlyPaused = (refusals: readonly Refusal[]): boolean => refusals.every((r) => r.reason === 'ExecutionPaused');

const MOVED = {
  cluster: 'The cluster changed since you read this. Nothing was sent. Check the change, then open a pull request again.',
  change: 'This change was updated since you read it. Nothing was sent. Check it, then open a pull request again.',
} as const;

function ReasonLine({ reason: { text, about, names } }: { reason: Reason }) {
  return (
    <li>
      <Text value={text} />
      {names.length > 1 && ` ${plural(names.length, about)}:`}
      {names.map((name, i) => (
        <Fragment key={i}>
          {i > 0 ? ', ' : ' '}
          <Code value={name} />
        </Fragment>
      ))}
    </li>
  );
}

/** Opens a pull request for a change in review, or dismisses it. One that is not rendered yet can only be dismissed. */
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
  /* What the last press found different from the screen. */
  const [moved, setMoved] = useState<keyof typeof MOVED | null>(null);

  /** `send` returns the preview to confirm when it sent nothing for want of a confirmation. */
  const decide = async (what: 'open' | 'dismiss', send: () => Promise<Preview | void>) => {
    setWriting(what);
    setFailure(null);
    setAnswered(null);
    setMoved(null);
    const unconfirmed = (await send()) ?? null;
    setSure(unconfirmed);
    // Also after a failure: the server may have recorded the decision before its answer was lost.
    if (!unconfirmed) await reread();
    setWriting(null);
  };

  const open = (shown: Preview, request: ApproveRequest, confirmed: boolean) =>
    decide('open', async () => {
      try {
        // previewHash says nothing of the live values, so what is approved is compared with the screen here.
        const fresh = await exec.preview(name);
        if (JSON.stringify(fresh) !== JSON.stringify(shown)) {
          previewResource?.set(fresh);
          // A refusal is said from this preview.
          if (fresh.canAct.length === 0) setMoved(fresh.resourceVersion === shown.resourceVersion ? 'cluster' : 'change');
          return;
        }
        if (!confirmed) return shown;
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
  const rendered = block.stage === 'review';
  const canOpen = rendered && !may.denied && onlyPaused(review.refusals);
  const canDismiss = !may.denied && onlyPaused(cannotDismiss);
  return (
    <div className="cfoot">
      {refusals.length > 0 && <CannotAct refusals={refusals} id={cantId} />}
      {may.denied && !refusals.some((r) => r.reason === 'NotPermitted') && <NotAllowed id={may.whyId} to={rendered ? 'open a pull request or dismiss this change' : 'dismiss this change'} />}
      {moved && <Moved>{MOVED[moved]}</Moved>}
      {preview && approval && canOpen && sure === preview ? (
        <div className="sure">
          <p>
            <b>Open a pull request anyway?</b>
          </p>
          <ul className="pts">
            {reasons.map((reason, i) => (
              <ReasonLine key={i} reason={reason} />
            ))}
          </ul>
          <div className="acts">
            <Btn act={`propen:${name}`} pri busy={writing === 'open'} onClick={() => void open(preview, approval, true)}>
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
                onClick={() => preview && approval && void open(preview, approval, reasons.length === 0)}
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
