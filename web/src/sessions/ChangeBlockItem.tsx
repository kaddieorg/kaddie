import { useCallback, useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';

import { isApiError } from '../api/errors';
import { Text } from '../components/Text/Text';
import { objectRoute } from '../components/ObjectRef';
import { routes } from '../routes';
import { useData, useExecApi, useServices, useUiStore } from '../services';
import { say } from '../state/ui';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import type { Refusal } from '../api/exec';
import { Asked } from './Asked';
import { afterExecute, type ClosedBlock, type OpenBlock } from './change';
import type { Folds } from './ChangeTable';
import { dismissChange } from './dismiss';
import { GitActs, GitParts } from './GitChange';
import { NotAllowed, useMayAct } from './mayAct';
import { isWorkload, Btn, Failure, Spin, Stale, useWaiting, When } from './parts';
import { useRollout } from './rollout';
import { CannotAct, GoneChange, Moved, refusesDismiss } from './serverStates';
import { useChange, useMe, type Ran } from './useChange';

/** What the block needs from the conversation it is in. */
export interface BlockActions {
  /** Puts a request in the message box, for the person to send. */
  fill: (text: string) => void;
  /** Opens a new session with a request in its message box, for the person to send. */
  startNew: (text: string) => void;
  /** Sends a message to this session now, and leaves the list where the change is. */
  send: (text: string) => void;
  sending: boolean;
  toEnd: () => void;
  /** Posting is off for this session. */
  off?: boolean;
}

export interface Focus {
  /** The change the address asks to show. */
  name: string;
  /** Changes each time it is asked for again. */
  key: string;
}

/** True once the element has been on screen. */
function useSeen(): [(el: Element | null) => void, boolean] {
  const [el, setEl] = useState<Element | null>(null);
  const [seen, setSeen] = useState(false);
  useEffect(() => {
    if (seen || !el) return;
    if (typeof IntersectionObserver === 'undefined') {
      setSeen(true);
      return;
    }
    const watch = new IntersectionObserver((entries) => entries.some((e) => e.isIntersecting) && setSeen(true));
    watch.observe(el);
    return () => watch.disconnect();
  }, [el, seen]);
  return [setEl, seen];
}

function useFolds(): Folds {
  const [folds, setFolds] = useState<ReadonlyMap<string, boolean>>(() => new Map());
  return {
    get: (key) => folds.get(key),
    set: (keys, open) => setFolds((was) => new Map([...was, ...keys.map((k) => [k, open] as const)])),
  };
}

type Writing = 'apply' | 'dismiss' | null;

export function ChangeBlockItem({ name, drafted = '', actions, focus }: { name: string; drafted?: string; actions: BlockActions; focus: Focus | null }) {
  const [li, seen] = useSeen();
  const [ran, setRan] = useState<Ran | null>(null);
  const { block, view, preview, previewResource, requests, edits, rereadObjects } = useChange(name, seen, ran, drafted);
  const may = useMayAct();
  const data = useData();
  const exec = useExecApi();
  const ui = useUiStore();
  const me = useMe();
  const navigate = useNavigate();
  const { feed } = useServices();
  const folds = useFolds();
  /* Applying can outlast the conversation it was pressed in. */
  const onScreen = useRef(true);
  useEffect(() => {
    onScreen.current = true;
    return () => {
      onScreen.current = false;
    };
  }, []);
  const [sure, setSure] = useState(false);
  const [writing, setWriting] = useState<Writing>(null);
  const [failure, setFailure] = useState<string | null>(null);
  /* Why execute could not write what it did to the change's status. */
  const [unrecorded, setUnrecorded] = useState<string | null>(null);
  /* The last press of Apply or Dismiss found the change moved, or was refused. */
  const [moved, setMoved] = useState(false);
  const [refused, setRefused] = useState<readonly Refusal[]>([]);
  const [pointed, setPointed] = useState(false);
  const rollout = useRollout(block?.state === 'closed' ? block : null, requests);
  const { slow } = useWaiting(view.value === undefined && !view.error);

  // ?change= brings the block into view, again once its dry run has grown it.
  const [el, setEl] = useState<HTMLLIElement | null>(null);
  /* The request to show the change that ended when it was approved here: its pull request is shown instead. */
  const [left, setLeft] = useState<string | null>(null);
  const focused = focus?.name === name && focus.key !== left && block !== null;
  const tested = !!preview.value;
  useEffect(() => {
    if (focused && el && typeof el.scrollIntoView === 'function') el.scrollIntoView({ block: 'center' });
  }, [focused, el, focus?.key, tested]);
  const ref = useCallback(
    (node: HTMLLIElement | null) => {
      li(node);
      setEl(node);
    },
    [li],
  );

  if (!block) {
    return (
      <li ref={li} className="hold-change" data-prop={name}>
        {view.error ? (
          <Failure error={view.error} what={`the change ${name}`} retry={view.refresh} />
        ) : (
          <>
            {view.loading && <div className="hold" aria-hidden="true" />}
            {slow && <p className="soft">Still reading the change {name}…</p>}
          </>
        )}
      </li>
    );
  }
  if (block.state === 'gone') return <GoneChange name={name} lead={block.lead} tail={block.tail} />;

  const reread = () => Promise.all([view.refresh(), data.proposals.refresh()]);

  /* Opens this change again from anywhere: in the Ask Kaddie tab, or on the Sessions page, which has no drawer. */
  const reopen = () => {
    const session = view.value?.proposal.spec.sessionId;
    if (!session) return;
    if (window.location.pathname.startsWith('/sessions')) return navigate(routes.session(session, { change: name }));
    ui.set((s) => ({ ...s, drawer: 'ask', askSession: session }));
    feed.ui.set((s) => ({ ...s, pin: null, show: { session, change: name, key: `${name}:${Date.now()}` } }));
  };

  const apply = async (open: OpenBlock, confirmHighRisk: boolean) => {
    const shown = preview.value;
    if (!shown || !previewResource) return;
    setWriting('apply');
    setFailure(null);
    setMoved(false);
    setRefused([]);
    // The table is drawn from reads of the objects, so a change that moved reads them again.
    const redraw = () => (setMoved(true), Promise.all([reread(), rereadObjects()]));
    try {
      // Previewed again just before applying: what is sent is what is on screen, or nothing is.
      const fresh = await exec.preview(name);
      previewResource.set(fresh);
      // A refusal is said where Apply was, from this preview.
      if (fresh.canAct.length > 0) return;
      if (fresh.uid !== shown.uid || fresh.previewHash !== shown.previewHash) {
        await redraw();
        return;
      }
      const answer = await exec.execute(name, { uid: fresh.uid, resourceVersion: fresh.resourceVersion, previewHash: fresh.previewHash, confirmHighRisk });
      const after = afterExecute(answer, me, new Date().toISOString());
      if (after.kind === 'ran') {
        setRan(after);
        // A change that lands while its conversation is not on screen says so, with a way back. On screen, Kaddie says so there.
        if (after.execution.phase === 'Executed' && !onScreen.current) say(ui, `Applied: ${open.headline}`, { label: 'Open', run: reopen });
        if ('statusRecorded' in answer && answer.statusRecorded === false) setUnrecorded(answer.statusError ?? '');
      } else if (after.kind === 'changed') {
        previewResource.set(after.preview);
        if (after.preview.canAct.length === 0) await redraw();
      } else {
        setRefused(after.refusals);
        await previewResource.refresh();
      }
      await reread();
      // What a change wrote of Kaddie's own settings may be on screen beside it (Settings), so it is read again at once.
      if (after.kind === 'ran') {
        if (requests.some((r) => r.resource === 'sretriggers')) void data.triggers.refresh();
        if (requests.some((r) => r.resource === 'sreconfigs')) void data.runState.refresh();
      }
      // A pause that wrote nothing leaves the change as it was, and still needs a new dry run.
      if (after.kind === 'ran' && data.proposal(name).get().value?.proposal.metadata.resourceVersion === fresh.resourceVersion) {
        await previewResource.refresh();
      }
      actions.toEnd();
    } catch (e) {
      setFailure(isApiError(e) && e.message ? e.message : `${open.apply.label} failed.`);
      // A change that is no longer stored falls back to its one line.
      if (isApiError(e) && e.status === 404) await reread();
    } finally {
      setWriting(null);
      setSure(false);
    }
  };

  const dismiss = async (open: OpenBlock) => {
    const uid = view.value?.proposal.metadata.uid;
    if (!uid) return;
    setWriting('dismiss');
    setFailure(null);
    setMoved(false);
    setRefused([]);
    const done = await dismissChange({ exec, ui, name, uid, headline: open.headline, label: open.dismissLabel });
    if (done.kind === 'failed') {
      setFailure(done.message);
      if (done.gone) await reread();
    } else {
      if (done.kind === 'refused') {
        setRefused(done.refusals);
        await previewResource?.refresh();
      }
      setSure(false);
      await reread();
    }
    setWriting(null);
  };

  // The one that stopped stays in the middle of the view, lit, while Kaddie drafts the next.
  const redo = (text: string) => {
    setPointed(true);
    actions.send(text);
    if (typeof el?.scrollIntoView === 'function') el.scrollIntoView({ block: 'center' });
  };
  const open = block.state === 'open' ? block : null;
  const closed = block.state === 'closed' ? block : null;
  const by = block.state === 'open' ? null : block.by;
  const risk = block.state === 'closed' ? null : block.risk;
  // While the preview lists a reason, Apply is off and the reasons stand in its place.
  const off = !!open && open.refusals.length > 0;
  const reasons = off ? open.refusals : refused;

  return (
    <li ref={ref} className={`card ${block.tone} pb${focus?.name === name || pointed ? ' flash' : ''}`} data-prop={name}>
      <div className="strip">
        <Icon name={block.icon} />
        <b>{block.label}</b>
        {block.time && <When at={block.time} />}
      </div>
      <div className="cbody">
        <div className="cleft">
          {/* An h3 for its look. A conversation has no second-level heading over it, so it is read as one. */}
          <h3 aria-level={2}>
            <Text value={block.headline} />
          </h3>
          {by && (
            <p className="by">
              <Text value={by} />
            </p>
          )}
          {block.justification && (
            <p className="words all">
              <Text value={block.justification} />
            </p>
          )}
          {risk && (
            <p className="risk">
              <Icon name="bad" />
              <span>
                <b>High risk.</b>{' '}
                <Text value={risk} />
              </span>
            </p>
          )}
        </div>
        <div className="cright">
          {block.state === 'git' ? (
            <GitParts block={block} edits={edits} folds={folds} preview={preview} />
          ) : (
            <Asked block={block} repository={view.value?.repository} folds={folds} />
          )}
          {rollout && (
            <p className="roll">
              <Spin />
              <span>
                Rolling out: {rollout.updated} of {plural(rollout.wanted, 'pod')} updated
              </span>
            </p>
          )}
          {open && <DryRun block={open} applying={writing === 'apply'} error={preview.error} readAt={preview.value ? preview.readAt : null} retry={preview.refresh} />}
        </div>
      </div>
      {view.error && view.readAt !== null && <Stale readAt={view.readAt} retry={view.refresh} />}
      {unrecorded !== null && (
        <p className="sendfail" role="alert">
          The steps that ran couldn’t be recorded on the change. <Text value={unrecorded} />
        </p>
      )}
      {open && unrecorded === null && (
        <div className="cfoot">
          {moved && <Moved />}
          {reasons.length > 0 && <CannotAct refusals={reasons} />}
          {may.denied && <NotAllowed id={may.whyId} />}
          {sure && open.apply.confirm && !off ? (
            <div className="sure">
              <p>
                <b>{open.apply.confirm.lead}</b>{' '}
                <Text value={open.apply.confirm.risk} />
              </p>
              <div className="acts">
                <Btn act={`apply:${name}`} pri busy={writing === 'apply'} disabled={!open.apply.enabled || may.denied} onClick={() => void apply(open, true)}>
                  Apply anyway
                </Btn>
                <Btn act="unsure" disabled={writing !== null} onClick={() => setSure(false)}>
                  Cancel
                </Btn>
              </div>
            </div>
          ) : (
            <div className="acts">
              {open.fix !== null && !off && (
                <Btn act={`fixask:${name}`} pri onClick={() => actions.fill(open.fix!)}>
                  Ask Kaddie for a new change
                </Btn>
              )}
              {!off && (
                <Btn
                  act={open.apply.confirm ? `sure:${name}` : `apply:${name}`}
                  pri={open.apply.primary}
                  busy={writing === 'apply'}
                  disabled={!open.apply.enabled || writing !== null || may.denied}
                  why={may.denied ? may.whyId : undefined}
                  onClick={() => (open.apply.confirm ? setSure(true) : void apply(open, false))}
                >
                  {open.apply.label}
                </Btn>
              )}
              <Btn
                act={`dismiss:${name}`}
                quiet
                busy={writing === 'dismiss'}
                disabled={writing !== null || refusesDismiss(open.refusals) || may.denied}
                why={may.denied ? may.whyId : undefined}
                onClick={() => void dismiss(open)}
              >
                {open.dismissLabel}
              </Btn>
            </div>
          )}
          {failure && (
            <p className="sendfail" role="alert">
              <Text value={failure} />
            </p>
          )}
        </div>
      )}
      {block.state === 'git' && (
        <GitActs
          block={block}
          preview={preview.value}
          previewResource={previewResource}
          reread={reread}
          onApproved={() => {
            setLeft(focus?.key ?? null);
            actions.toEnd();
          }}
        />
      )}
      {closed && refused.length > 0 && (
        <div className="cfoot">
          <CannotAct refusals={refused} />
        </div>
      )}
      {closed && <ClosedFoot block={closed} requests={requests} settings={!!view.value?.repository} actions={actions} redo={redo} navigate={navigate} />}
    </li>
  );
}

function DryRun({ block, applying, error, readAt, retry }: { block: OpenBlock; applying: boolean; error: Error | null; readAt: number | null; retry: () => void }) {
  if (applying) {
    return (
      <p className="check wait" role="status">
        <Spin />
        <span>Applying…</span>
      </p>
    );
  }
  if (error && readAt === null) {
    return (
      <div className="readfail" role="alert">
        <p>
          The dry run couldn’t be made. <Text value={error.message} />
        </p>
        <Btn act="retry" onClick={retry}>
          Retry
        </Btn>
      </div>
    );
  }
  const line = block.dryRun;
  if (!line) return null;
  const [tone, icon] = { checking: ['wait', 'clock'], passed: ['done', 'check'], waiting: ['wait', 'clock'], failed: ['fail', 'bad'] }[line.kind] as [string, 'clock' | 'check' | 'bad'];
  return (
    <>
      <p className={`check ${tone}`}>
        <Icon name={icon} />
        <span>
          {line.lead && (
            <>
              <b>{line.lead}</b>{' '}
            </>
          )}
          <Text value={line.text} />
        </span>
      </p>
      {line.message !== null && (
        <pre>
          <Text value={line.message} />
        </pre>
      )}
    </>
  );
}

function ClosedFoot({
  block,
  requests,
  actions,
  redo,
  navigate,
  settings,
}: {
  block: ClosedBlock;
  requests: ReturnType<typeof useChange>['requests'];
  /** A repository request changes Kaddie's settings, which the Repositories page shows. */
  settings: boolean;
  actions: BlockActions;
  redo: (text: string) => void;
  navigate: ReturnType<typeof useNavigate>;
}) {
  const { name } = block;
  const workload = requests.length && !settings
    ? (block.requests.find((r) => isWorkload(r.object)) ?? block.requests.find((r) => r.exists && r.verbWord !== 'Delete' && r.object.kind !== 'Namespace'))?.object
    : undefined;
  const fly = block.outcome === 'Executed' && workload;
  if (!fly && block.undo === null && block.redo === null) return null;
  return (
    <div className="cfoot">
      <div className="acts">
        {fly && (
          <Btn act={`fly:${workload.namespace ? `${workload.namespace}/` : ''}${workload.name}`} onClick={() => navigate(objectRoute(workload))}>
            Show on the Cluster page
          </Btn>
        )}
        {block.undo !== null && (
          <Btn act={`undoask:${name}`} icon="undo" onClick={() => actions.fill(block.undo!)}>
            Ask Kaddie to undo
          </Btn>
        )}
        {block.redo !== null && (
          <Btn act={`redo:${name}`} pri busy={actions.sending} disabled={actions.off} onClick={() => redo(block.redo!)}>
            Ask Kaddie for a new change
          </Btn>
        )}
      </div>
    </div>
  );
}
