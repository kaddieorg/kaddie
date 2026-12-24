import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useParams } from 'react-router-dom';

import { ApiError, PermissionError } from '../../api/errors';
import type { ExecuteResponse, Finding, Preview, ProposalView, Refusal } from '../../api/exec';
import { addressKey } from '../../api/resources';
import { AppLink } from '../../components/AppLink';
import { Dialog } from '../../components/Dialog';
import { CopyButton, CopyLink } from '../../components/CopyLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Forbidden } from '../../components/Forbidden';
import { HighRiskFlag, reasonOf } from '../../components/HighRiskFlag';
import { effectiveMode, haltedReason, useSreMode, type SreModeState } from '../../components/ModeBanner';
import { ModelGenerated, ModelText } from '../../components/ModelBadge';
import { ObjectRef } from '../../components/ObjectRef';
import { PermissionGate } from '../../components/PermissionGate';
import { liveOutcome } from '../../components/records/ProposalCard';
import { arr, obj, objectRefs, str } from '../../components/records/decode';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { useServices } from '../../services';
import { FindingList, where } from './Findings';
import {
  appliedWhileOpen,
  decodeEdit,
  decodeRequest,
  NO_CONTROL_REASONS,
  plainRefusal,
  proposalType,
  REQUESTS_OF,
  renderFailureReason,
  standing,
  unchecked,
} from './model';
import { DependentsPanel, proposalTargets, useDependents } from '../resources';
import { ReadProposalSection, ResultingRole } from './ReadProposal';
import { RequestView } from './RequestView';

type Loaded = { status: 'loading' } | { status: 'ready'; view: ProposalView } | { status: 'error'; error: ApiError };
type PreviewState =
  | { status: 'idle' }
  | { status: 'running' }
  | { status: 'failed'; error: ApiError }
  | { status: 'ready'; preview: Preview };

const asApiError = (e: unknown): ApiError => (e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the request failed'));

type Outcome = Extract<ExecuteResponse, { result: 'Executed' | 'Paused' }>;

const appliedText = (n: number, total: number) =>
  n === 1 ? `Request 1 of ${total} was applied.` : `Requests 1 to ${n} of ${total} were applied.`;

const STATUS_CHECK = { verb: 'update', group: 'kaddie.org', resource: 'sreproposals', subresource: 'status', namespace: 'kaddie-system' } as const;

function Refusals({ refusals }: { refusals: Refusal[] }) {
  return (
    <ul className="refusals">
      {refusals.map((r, i) => {
        const p = plainRefusal(r);
        return (
          <li key={i}>
            <strong>{p.label}.</strong> {p.text}
            {r.explanation ? (
              <>
                {' '}
                Server says: <Text value={r.explanation} />
              </>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}

function ModeExplanation({ mode }: { mode: SreModeState }) {
  if (mode.status === 'unreadable' && mode.error instanceof PermissionError) {
    return (
      <>
        <p>The system mode can’t be confirmed Enabled, so it is treated as Halted: nothing can be executed or dismissed.</p>
        <Forbidden error={mode.error} />
      </>
    );
  }
  return (
    <p>
      <Text value={haltedReason(mode) ?? ''} /> Nothing can be previewed, executed or dismissed until an operator sets mode Enabled.
    </p>
  );
}

function ExecutionResult({ response }: { response: Outcome }) {
  return (
    <section className="exec-result" aria-label="Execution result">
      <h2>Execution result: {response.result === 'Executed' ? response.phase : `stopped before request ${response.stoppedBefore + 1}`}</h2>
      {response.result === 'Paused' ? (
        <p>
          Why it stopped: <Text value={response.stopReason} />
        </p>
      ) : null}
      {response.statusRecorded === false ? (
        <div className="notice notice-error" role="alert">
          <p>
            <strong>The requests were sent, but the outcome was not saved.</strong> The actions ran. Kaddie-ui could not write status.execution on
            the proposal, so it still looks open. Do not execute it again; an operator must record the outcome by hand.
          </p>
          {response.statusError ? (
            <p>
              Error: <Text value={response.statusError} />
            </p>
          ) : null}
        </div>
      ) : null}
      <table className="result-table">
        <caption className="visually-hidden">Result of each request</caption>
        <thead>
          <tr>
            <th scope="col">Request</th>
            <th scope="col">Outcome</th>
            <th scope="col">Message</th>
          </tr>
        </thead>
        <tbody>
          {response.results.map((r) => (
            <tr key={r.index}>
              <th scope="row">{r.index + 1}</th>
              <td>{r.outcome}</td>
              <td>{r.message ? <Text value={r.message} /> : null}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}

export function ProposalReview() {
  const { name = '' } = useParams();
  const { exec, auth } = useServices();
  const modeCtx = useSreMode();
  const mode = modeCtx.state;
  const refreshMode = modeCtx.refresh;

  const [loaded, setLoaded] = useState<Loaded>({ status: 'loading' });
  const [expiry, setExpiry] = useState<number | null>(null);
  const [pv, setPv] = useState<PreviewState>({ status: 'idle' });
  const [attempt, setAttempt] = useState(0);
  const [fresh, setFresh] = useState<'pending' | SreModeState>('pending');
  const [dialog, setDialog] = useState<null | 'execute' | 'dismiss'>(null);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<ApiError | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [refused, setRefused] = useState<Refusal[]>([]);
  const [outcome, setOutcome] = useState<Outcome | null>(null);
  const [dismissed, setDismissed] = useState<'Dismissed' | 'Stopped' | null>(null);
  const [lookAgain, setLookAgain] = useState(false);
  const changedRef = useRef<HTMLDivElement>(null);
  const stoppedRef = useRef<HTMLDivElement>(null);
  const [checkingAgain, setCheckingAgain] = useState(false);
  const actionsRef = useRef<HTMLElement>(null);

  const reload = useCallback(async () => {
    try {
      setLoaded({ status: 'ready', view: await exec.getProposal(name) });
    } catch (e) {
      setLoaded({ status: 'error', error: asApiError(e) });
    }
  }, [exec, name]);

  useEffect(() => {
    setLoaded({ status: 'loading' });
    setPv({ status: 'idle' });
    setOutcome(null);
    setDismissed(null);
    setLookAgain(false);
    setCheckingAgain(false);
    setRefused([]);
    setNotice(null);
    setActionError(null);
    void reload();
  }, [name, reload]);

  useEffect(() => {
    let live = true;
    auth.loadConfig().then(
      (c) => live && setExpiry(c.proposalExpirySeconds),
      () => live && setExpiry(0),
    );
    return () => {
      live = false;
    };
  }, [auth]);

  const view = loaded.status === 'ready' ? loaded.view : null;
  const proposal = view?.proposal ?? null;
  const stand = proposal ? standing(proposal, mode, expiry, Date.now()) : { kind: 'checking' as const };
  // A stop leaves the proposal open, unless the progress could not be saved and continuing would repeat it.
  const finished = outcome !== null && (outcome.result === 'Executed' || outcome.statusRecorded === false);
  const stopped = !finished && outcome?.result === 'Paused' ? outcome : null;
  const canPreview = stand.kind === 'open' && !finished && !dismissed;
  const uid = proposal?.metadata.uid ?? '';

  useEffect(() => {
    if (!canPreview) return;
    const ctl = new AbortController();
    setPv({ status: 'running' });
    setLookAgain(false);
    exec.preview(name, ctl.signal).then(
      (preview) => setPv({ status: 'ready', preview }),
      (e: unknown) => {
        if (!ctl.signal.aborted) setPv({ status: 'failed', error: asApiError(e) });
      },
    );
    return () => ctl.abort();
  }, [canPreview, exec, name, attempt, uid]);

  const previewReady = pv.status === 'ready' ? pv.preview : null;
  useEffect(() => {
    if (!previewReady) return;
    let live = true;
    setFresh('pending');
    void refreshMode().then((s) => live && setFresh(s));
    return () => {
      live = false;
    };
  }, [previewReady, refreshMode]);

  useEffect(() => {
    if (lookAgain) changedRef.current?.focus();
  }, [lookAgain]);

  useEffect(() => {
    if (outcome?.result === 'Paused') stoppedRef.current?.focus();
  }, [outcome]);

  useEffect(() => {
    if (!checkingAgain || pv.status === 'running') return;
    setCheckingAgain(false);
    if (document.activeElement === document.body) actionsRef.current?.focus();
  }, [checkingAgain, pv.status]);

  const type = proposal ? proposalType(proposal) : 'Unknown';
  const renderedRequests = useMemo(() => arr(proposal?.status?.render?.requests).map(decodeRequest), [proposal]);
  const targets = useMemo(
    () => proposalTargets(type === 'Git' ? renderedRequests : proposal ? REQUESTS_OF(proposal) : []),
    [proposal, type, renderedRequests],
  );
  const graphs = useDependents(targets);
  const canActRefusals = previewReady?.canAct ?? [];
  const noControl = canActRefusals.some((r) => NO_CONTROL_REASONS.has(r.reason));
  const paused = stand.kind === 'open' && stand.paused;
  const done = proposal ? appliedWhileOpen(proposal) : 0;
  const [executeLabel, dismissLabel] = done > 0 ? ['Continue', 'Stop here'] : ['Execute', 'Dismiss'];
  const pausedText = `Execution is paused${mode.status === 'ready' && mode.reason ? `: ${mode.reason}` : ''}. ${executeLabel} is off; you can still ${dismissLabel.toLowerCase()}.`;
  const nextUnchecked = done > 0 && (previewReady?.requests.some((r) => r.index === done && unchecked(r.dryRun)) ?? false);
  // The button stays while its own check runs, so keyboard focus is not lost.
  const showCheckAgain = nextUnchecked || (checkingAgain && pv.status === 'running');
  const stopAt = previewReady?.requests.find((r) => r.index > done && unchecked(r.dryRun))?.index;
  const showExecute = type === 'Api' && stand.kind === 'open' && !noControl && !finished && !dismissed;
  const showDismiss = showExecute;
  const executeReady =
    previewReady !== null &&
    canActRefusals.length === 0 &&
    fresh !== 'pending' &&
    effectiveMode(fresh) === 'Enabled' &&
    modeCtx.effective === 'Enabled' &&
    !lookAgain &&
    !nextUnchecked &&
    !busy;

  const execute = async (confirmHighRisk: boolean) => {
    if (!previewReady) return;
    setBusy(true);
    setActionError(null);
    setNotice(null);
    setRefused([]);
    setOutcome(null);
    try {
      const res = await exec.execute(name, {
        uid: previewReady.uid,
        resourceVersion: previewReady.resourceVersion,
        previewHash: previewReady.previewHash,
        confirmHighRisk,
      });
      if (res.result === 'Executed') {
        setOutcome(res);
        void reload();
      } else if (res.result === 'Paused') {
        if (res.statusRecorded === false) {
          setOutcome(res);
          void reload();
        } else {
          await reload();
          setOutcome(res);
          setAttempt((n) => n + 1);
        }
      } else if (res.result === 'Changed') {
        setPv({ status: 'ready', preview: res.preview });
        setLookAgain(true);
        void reload();
      } else {
        setRefused(res.refusals);
        void modeCtx.refresh();
      }
    } catch (e) {
      setActionError(asApiError(e));
    } finally {
      setBusy(false);
    }
  };

  const onExecute = async () => {
    if (!previewReady) return;
    setNotice(null);
    const now = await modeCtx.refresh();
    if (effectiveMode(now) !== 'Enabled') {
      setNotice(`Nothing was executed. ${haltedReason(now) ?? 'The system is not Enabled.'}`);
      return;
    }
    if (previewReady.highRisk) setDialog('execute');
    else await execute(false);
  };

  const dismiss = async () => {
    setDialog(null);
    setBusy(true);
    setActionError(null);
    setRefused([]);
    setOutcome(null);
    try {
      const res = await exec.dismiss(name, uid);
      if (res.result !== 'Refused') {
        setDismissed(res.result);
        void reload();
      } else {
        setRefused(res.refusals);
      }
    } catch (e) {
      setActionError(asApiError(e));
    } finally {
      setBusy(false);
    }
  };

  const heading = (
    <h1>
      Proposal <Text value={name} />
    </h1>
  );

  if (loaded.status === 'loading') {
    return (
      <div className="view">
        {heading}
        <p aria-busy="true">Loading the proposal from the cluster…</p>
      </div>
    );
  }
  if (loaded.status === 'error' || !proposal || !view) {
    return (
      <div className="view">
        {heading}
        <ErrorNotice error={loaded.status === 'error' ? loaded.error : null} doing="read this proposal" onRetry={() => void reload()} />
      </div>
    );
  }

  const spec = proposal.spec;
  const requests = REQUESTS_OF(proposal);
  const findings: Finding[] = previewReady?.reasons ?? view.static;
  const renderFailure = renderFailureReason(view);
  const bannerReasons = [...findings.map(reasonOf), ...(renderFailure ? [renderFailure] : [])];
  const flagged = bannerReasons.length > 0;
  const riskExplanation = str(spec.riskExplanation);
  const evidence = objectRefs(spec.evidence);
  const sessionId = str(spec.sessionId);
  const runId = str(spec.runId);
  const git = obj(spec.git);
  const renderStatus = proposal.status?.render;
  const likely = previewReady ? previewReady.requests.filter((r) => r.likelyToFail).map((r) => r.index + 1) : [];

  return (
    <div className="view proposal-review">
      {heading}
      <p>
        <CopyLink to={routes.proposal(name)} />
      </p>

      {flagged ? (
        <>
          <HighRiskFlag banner reasons={bannerReasons} />
          {riskExplanation ? (
            <div className="risk-explanation">
              <p className="field-label">The agent’s risk explanation, shown beside the flags and never in place of them</p>
              <ModelText value={riskExplanation} />
            </div>
          ) : null}
        </>
      ) : null}

      <section aria-label="Status">
        <h2>Status</h2>
        <p>
          Type: <Text value={type} />. State: <Text value={liveOutcome(proposal)} />.{' '}
          {proposal.metadata.creationTimestamp ? <>Created {formatTime(proposal.metadata.creationTimestamp)}. </> : null}
          {done > 0 ? null : expiry !== null && expiry > 0 ? `Proposals expire after ${expiry} seconds.` : 'Proposals never expire here.'}
        </p>
        {done > 0 ? (
          <p role="note">
            <strong>{appliedText(done, requests.length)}</strong> Nothing else runs until you continue.
          </p>
        ) : null}
        {stand.kind === 'checking' ? <p aria-busy="true">Checking whether this proposal can be acted on…</p> : null}
        {stand.kind === 'closed' && stand.why === 'outcome' ? (
          <p role="note">
            <strong>It can’t be acted on:</strong> it already has an outcome (<Text value={liveOutcome(proposal)} />). No preview runs and there is no
            Execute control.
          </p>
        ) : null}
        {stand.kind === 'closed' && stand.why === 'expired' ? (
          <p role="note">
            <strong>It can’t be acted on:</strong> it expired. No preview runs and there is no Execute control. Ask the agent for a new proposal.
          </p>
        ) : null}
        {stand.kind === 'halted' ? (
          <div role="note">
            <p>
              <strong>It can’t be acted on while the system is Halted.</strong>
            </p>
            <ModeExplanation mode={mode} />
          </div>
        ) : null}
        {stand.kind === 'open' && paused ? (
          <p role="note">
            <strong>Execution is paused.</strong> <Text value={pausedText} />
          </p>
        ) : null}
        {type === 'Git' ? (
          <p role="note">
            <strong>Git proposal.</strong> {plainRefusal({ reason: 'GitProposal', explanation: '' }).text}
          </p>
        ) : null}
        {canActRefusals.length > 0 ? (
          <>
            <p>Kaddie-ui says this can’t be executed:</p>
            <Refusals refusals={canActRefusals} />
          </>
        ) : null}
        {proposal.status?.pushFailure?.reason ? (
          <p>
            kaddie-git-writer couldn’t push it: <Text value={proposal.status.pushFailure.reason} />
          </p>
        ) : null}
      </section>

      <section aria-label="Origin">
        <h2>Origin</h2>
        {sessionId ? (
          <p>
            Drafted in session{' '}
            <AppLink to={routes.session(sessionId, runId ? { run: runId } : {})}>
              <Text value={sessionId} />
            </AppLink>
            {runId ? (
              <>
                , run <Text value={runId} />
              </>
            ) : null}
            .
          </p>
        ) : (
          <p className="muted">No session is recorded on this proposal.</p>
        )}
        <p className="field-label">Justification</p>
        <ModelText value={str(spec.justification)} />
        {!flagged && riskExplanation ? (
          <>
            <p className="field-label">Risk explanation</p>
            <ModelText value={riskExplanation} />
          </>
        ) : null}
        {evidence.length > 0 ? (
          <>
            <p className="field-label">Evidence cited</p>
            <ModelGenerated>
              <ul className="refs">
                {evidence.map((r, i) => (
                  <li key={i}>
                    <ObjectRef {...r} />
                  </li>
                ))}
              </ul>
            </ModelGenerated>
          </>
        ) : null}
      </section>

      {view.readType ? <ReadProposalSection type={view.readType} /> : null}

      <section aria-label="Evaluation">
        <h2>Evaluation</h2>
        <p className="muted">Computed now by kaddie-ui as you, not stored. Nothing here is taken from an earlier call or from the agent.</p>
        {findings.length > 0 ? <FindingList findings={findings} /> : null}
        {renderFailure ? (
          <p>
            <HighRiskFlag reasons={[renderFailure]} />
          </p>
        ) : null}
        {findings.length === 0 && !renderFailure ? (
          <p>{previewReady ? 'No protection matched, statically or on the dry run.' : 'No protection matched the proposal’s own content.'}</p>
        ) : null}
        {previewReady ? null : pv.status === 'running' ? (
          <p aria-busy="true" className="muted">
            The dry-run evaluation follows with the preview.
          </p>
        ) : (
          <p className="muted">
            Only the static evaluation applies: no preview runs for a proposal that can’t be acted on or while its status is unknown, so there is
            no dry-run evaluation.
          </p>
        )}
      </section>

      {type === 'Git' ? (
        <section aria-label="Git edits">
          <h2>Edits to repository <Text value={str(git.repository)} /></h2>
          <p className="muted">
            Base commit <Text value={str(git.baseSHA)} />. Every edit is shown in full.
          </p>
          {arr(git.edits).map((raw, i, all) => {
            const e = decodeEdit(raw);
            const text = (label: string, v: string | undefined) =>
              v === undefined ? null : (
                <>
                  <p className="field-label">{label}</p>
                  <div className="request-body" role="region" aria-label={`${label} of edit ${i + 1}`} tabIndex={0}>
                    <Text value={v} block />
                  </div>
                  <CopyButton text={v} label={`Copy ${label.toLowerCase()}`} ariaLabel={`Copy ${label.toLowerCase()} of edit ${i + 1}`} />
                </>
              );
            return (
              <section key={i} className="request" aria-label={`Edit ${i + 1} of ${all.length}`}>
                <h3>
                  Edit {i + 1} of {all.length}: <Text value={`${e.operation} ${e.path}`} />
                </h3>
                {text('Old text', e.oldText)}
                {text('New text', e.newText)}
                {text('Content', e.content)}
              </section>
            );
          })}
          <h3>Render</h3>
          <p>
            Phase <Text value={renderStatus?.phase ?? 'not rendered yet'} />
            {renderStatus?.reason ? (
              <>
                , reason <Text value={renderStatus.reason} />
              </>
            ) : null}
            .
          </p>
          {renderedRequests.length > 0 ? (
            <>
              <p className="muted">Rendered by kaddie-renderer against the base commit: a preview, never executed.</p>
              {renderedRequests.map((r, i) => (
                <RequestView key={i} index={i} total={renderedRequests.length} request={r} findings={[]} />
              ))}
            </>
          ) : null}
          {proposal.status?.pr?.url ? (
            <p>
              Pull request: <Text value={proposal.status.pr.url} /> (shown as text; kaddie-ui links a pull request only after checking its host
              against the registered repository)
            </p>
          ) : null}
        </section>
      ) : (
        <section aria-label="Requests">
          <h2>Requests</h2>
          <p className="muted">Executed in order. The first failure stops the rest. Nothing is folded or shortened.</p>
          {requests.map((r, i) => (
            <RequestView
              key={i}
              index={i}
              total={requests.length}
              request={r}
              findings={findings.filter((f) => f.request === i)}
              applied={i < done}
              preview={previewReady?.requests.find((p) => p.index === i)}
              previewState={pv.status === 'running' ? 'running' : 'none'}
            />
          ))}
        </section>
      )}

      {targets.length > 0 ? (
        <section aria-label="Dependents of the targeted objects">
          <h2>Dependents</h2>
          <p className="muted">
            Derived now, as you, for each object the requests change: what owns it, what it controls, and the Services, PodDisruptionBudgets and
            HorizontalPodAutoscalers around it. Informational only. It never blocks anything.
          </p>
          {targets.map((t) => (
            <DependentsPanel key={addressKey(t)} target={t} load={graphs.get(addressKey(t))} />
          ))}
        </section>
      ) : null}

      {previewReady ? <ResultingRole requests={previewReady.requests} /> : null}

      <section aria-label="Preview">
        <h2>Preview</h2>
        {pv.status === 'running' ? (
          <p role="status" aria-busy="true">
            Running the preview as you…
          </p>
        ) : null}
        {pv.status === 'failed' ? (
          <ErrorNotice error={pv.error} doing="preview this proposal" onRetry={() => setAttempt((n) => n + 1)} />
        ) : null}
        {previewReady ? (
          <p role="status">
            Preview returned for resource version <Text value={previewReady.resourceVersion} />. {executeLabel} checks it again against the live
            cluster.
          </p>
        ) : null}
        {pv.status === 'idle' ? <p className="muted">No preview runs: see Status.</p> : null}
        {showExecute && canActRefusals.length === 0 && stopAt !== undefined ? (
          <p role="note">Execution will stop before request {stopAt + 1} so you can check it.</p>
        ) : null}
        {likely.length > 0 ? (
          <p role="note">
            Request {likely.join(', ')} will probably fail for lack of permission. You may still proceed.
          </p>
        ) : null}
      </section>

      {lookAgain ? (
        <div ref={changedRef} tabIndex={-1} className="notice notice-error" role="alert">
          <p>
            <strong>The target changed since you previewed.</strong> Nothing was executed. The preview above is the new one. Look at it again
            {previewReady?.highRisk ? ' (you will confirm its high risk again)' : ''}, then continue.
          </p>
          <button type="button" onClick={() => setLookAgain(false)}>
            I have looked at the new preview
          </button>
        </div>
      ) : null}

      {stopped ? (
        <div ref={stoppedRef} tabIndex={-1} className="notice notice-error" role="alert">
          <p>
            <strong>Stopped before request {stopped.stoppedBefore + 1}.</strong> <Text value={stopped.stopReason} /> It needs your approval
            before it runs.
          </p>
        </div>
      ) : null}

      {notice ? (
        <p role="alert" className="notice notice-error">
          <Text value={notice} />
        </p>
      ) : null}
      {refused.length > 0 ? (
        <div className="notice notice-error" role="alert">
          <p>
            <strong>Refused. Nothing was changed.</strong>
          </p>
          <Refusals refusals={refused} />
        </div>
      ) : null}
      {actionError ? <ErrorNotice error={actionError} doing="complete the action" /> : null}
      {dismissed === 'Dismissed' ? <p role="status">Dismissed. Nothing was executed.</p> : null}
      {dismissed === 'Stopped' ? <p role="status">Stopped. Requests already applied stay applied.</p> : null}
      {finished && outcome ? <ExecutionResult response={outcome} /> : null}

      {showExecute || showDismiss ? (
        <section ref={actionsRef} tabIndex={-1} aria-label="Actions" className="actions">
          <h2>Actions</h2>
          {showExecute ? (
            <div className="action">
              <PermissionGate check={STATUS_CHECK} {...(paused ? { blockedBy: pausedText } : {})}>
                {(g) => (
                  <button
                    type="button"
                    className="primary"
                    disabled={g.disabled || !executeReady}
                    aria-describedby={g.describedBy}
                    onClick={() => void onExecute()}
                  >
                    {executeLabel}
                  </button>
                )}
              </PermissionGate>
              {showCheckAgain ? (
                <>
                  {' '}
                  <button
                    type="button"
                    disabled={busy}
                    aria-disabled={checkingAgain || undefined}
                    onClick={() => {
                      if (checkingAgain) return;
                      setCheckingAgain(true);
                      setPv({ status: 'running' });
                      void reload();
                      setAttempt((n) => n + 1);
                    }}
                  >
                    Check again
                  </button>
                  <span className="muted">
                    {' '}
                    {checkingAgain
                      ? `Checking request ${done + 1} again…`
                      : `Request ${done + 1} couldn’t be checked yet. Continue turns on when it can be.`}
                  </span>
                </>
              ) : !paused && !executeReady && !busy ? (
                <span className="muted"> {executeLabel} turns on when the preview has returned and the system mode has been read again.</span>
              ) : null}
            </div>
          ) : null}
          {showDismiss ? (
            <div className="action">
              <PermissionGate check={STATUS_CHECK}>
                {(g) => (
                  <button type="button" disabled={g.disabled || busy} aria-describedby={g.describedBy} onClick={() => setDialog('dismiss')}>
                    {dismissLabel}
                  </button>
                )}
              </PermissionGate>
            </div>
          ) : null}
        </section>
      ) : null}

      {dialog === 'execute' && previewReady ? (
        <Dialog
          title="Confirm a high-risk proposal"
          onCancel={() => setDialog(null)}
          actions={
            <>
              <button type="button" onClick={() => setDialog(null)}>
                Cancel
              </button>
              <button
                type="button"
                className="primary danger"
                onClick={() => {
                  setDialog(null);
                  void execute(true);
                }}
              >
                Confirm and execute
              </button>
            </>
          }
        >
          <p>
            This proposal is flagged high risk for the reasons below. Flagging changes nothing about what you may do; you decide.{' '}
            {stopAt === undefined
              ? `Confirming once executes every ${done > 0 ? 'remaining ' : ''}request, in order.`
              : `Confirming once executes the requests in order and stops before request ${stopAt + 1} so you can check it.`}
          </p>
          <ul className="findings">
            {previewReady.reasons.map((f, i) => (
              <li key={i}>
                {/* No links in the dialog: its focus trap is Cancel and Confirm, and the page behind links every reason. */}
                <HighRiskFlag reasons={[f.explanation]} />
                <p className="finding-meta">
                  {where(f)}. Protection <code>{f.reason}</code>.
                </p>
              </li>
            ))}
          </ul>
        </Dialog>
      ) : null}
      {dialog === 'dismiss' ? (
        <Dialog
          title={done > 0 ? 'Stop here' : 'Dismiss this proposal'}
          onCancel={() => setDialog(null)}
          actions={
            <>
              <button type="button" onClick={() => setDialog(null)}>
                Cancel
              </button>
              <button type="button" className="primary" onClick={() => void dismiss()}>
                {done > 0 ? 'Stop here' : 'Dismiss proposal'}
              </button>
            </>
          }
        >
          <p>
            {done > 0
              ? `${done === 1 ? `Request 1 of ${requests.length} stays` : `Requests 1 to ${done} of ${requests.length} stay`} applied. Nothing is rolled back, and the rest will never run. The proposal is recorded as PartiallyExecuted, as you, and this can’t be undone.`
              : 'Dismissing records the proposal as Dismissed, as you. Nothing is executed and it can’t be undone: the proposal has its outcome.'}
          </p>
        </Dialog>
      ) : null}
    </div>
  );
}
