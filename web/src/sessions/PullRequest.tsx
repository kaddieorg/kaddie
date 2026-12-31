import { useRef, useState, type ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';

import { arr } from '../api/decode';
import type { LiveProposal, PRStatus } from '../api/k8s';
import { HostLink } from '../components/AppLink';
import { objectRoute } from '../components/ObjectRef';
import { Text } from '../components/Text/Text';
import { useData } from '../services';
import { useResource } from '../state/resource';
import { Icon } from '../ui/Icon';
import { plural } from '../ui/words';
import { failedChecks, replaced } from './change';
import type { BlockActions } from './ChangeBlockItem';
import { Warned } from './ChangeTable';
import { andList, headline, notOpenedLine, REDO_PULL_REQUEST, target, wordsFor } from './changeWords';
import { changeRequest } from './fields';
import { GIT_STAGES, gitStage, isApproved, type PullRequestStage } from './gitStage';
import { Btn, Code, isWorkload, Spin, When } from './parts';
import { pullRequestLink } from './prLink';
import { useAfterMerge, type AfterMerge } from './rollout';
import { momentOf } from './time';
import { useReadType } from './useReadType';

/** After this long, an approved change without a pull request says where to look. */
const SLOW_TO_OPEN_MS = 2 * 60 * 1000;

/** By status.pr.closedReason (pkg/gitpush). */
const CLOSED: Record<string, string> = {
  ClosedByReviewer: 'Closed on the git host without merging.',
  Expired: 'Nobody merged it in time.',
  Halted: 'Closed because Kaddie was halted. It isn’t reopened.',
  ForeignCommit: 'Closed because its branch got a commit Kaddie did not write.',
};

/** The strip of a merged change. Only what the cluster holds makes it green. */
const AFTER_MERGE = {
  rolling: { strip: 'Merged, rolling out', icon: 'spin', tone: 'calm' },
  live: { strip: 'Merged and live', icon: 'check', tone: 'ok' },
  unknown: GIT_STAGES.merged,
} as const;

/** Who did what, or why it stopped. The names are those of the git host, which can differ from the ones used here. */
function outcomeOf(stage: PullRequestStage, { pr, pushFailure }: NonNullable<LiveProposal['status']>): string | null {
  switch (stage) {
    case 'notopened':
      return notOpenedLine(pushFailure?.reason);
    case 'closed':
      return wordsFor(CLOSED, pr?.closedReason, 'The pull request was closed');
    case 'merged': {
      const merged = pr?.mergedBy ? `Merged by ${pr.mergedBy}` : 'Merged';
      return `${merged}${pr?.approvedBy?.length ? `, approved by ${andList(pr.approvedBy)}` : ''}.`;
    }
    case 'opening':
    case 'open':
      return null;
  }
}

function Row({ name, children }: { name: string; children: ReactNode }) {
  return (
    <tr>
      <th scope="row">{name}</th>
      <td>{children}</td>
    </tr>
  );
}

/** Why the address of a pull request in `repository` isn’t a link. Drawn once the settings were read, or couldn’t be. */
export function NotALink({ repository }: { repository: string }) {
  const { value } = useResource(useData().runState);
  const why = !value
    ? 'the registered repositories couldn’t be read, so this address can’t be checked.'
    : !value.repositories.some((r) => r.name === repository)
      ? `${repository} is no longer registered, so this address can’t be checked.`
      : `this address isn’t a page of the registered repository ${repository}.`;
  return (
    <Warned>
      Not a link: <Text value={why} />
    </Warned>
  );
}

/** The pull request on the git host. `linked`: it is still open, so it is somewhere to go. */
function Details({ pr, repository, linked }: { pr: PRStatus; repository: string; linked: boolean }) {
  const run = useResource(useData().runState);
  const registered = run.value?.repositories.find((r) => r.name === repository);
  const href = linked ? pullRequestLink(pr.url, registered?.url) : null;
  const known = run.value !== undefined || run.error !== null;
  const inert = linked && known && href === null && !!pr.url;
  const address = href ?? (inert ? pr.url : null);
  const number = pr.number === undefined ? null : `#${pr.number}`;
  return (
    <>
      <div className="req">
        <table>
          <tbody>
            {(number || address) && (
              <Row name="Pull request">
                {href ? (
                  <HostLink href={href} className="obj">
                    {number ?? <Text value={href} />}
                  </HostLink>
                ) : (
                  number
                )}
                {address && (number || !href) && (
                  <>
                    {number && ' '}
                    <Code value={address} />
                  </>
                )}
              </Row>
            )}
            <Row name="Repository">
              <Code value={repository} />
            </Row>
            {registered && (
              <Row name="Target branch">
                <Code value={registered.targetBranch} />
              </Row>
            )}
            {pr.branch && (
              <Row name="Branch">
                <Code value={pr.branch} />
              </Row>
            )}
          </tbody>
        </table>
      </div>
      {inert && <NotALink repository={repository} />}
      {linked && <p className="by">Kaddie picks this up again when the pull request is merged or closed.</p>}
      {linked && run.value?.mode === 'ExecutionPaused' && <Warned>Changes are paused. Kaddie marks this pull request as failing until someone resumes.</Warned>}
    </>
  );
}

function Opening({ repository, approvedAt }: { repository: string; approvedAt: string | undefined }) {
  return (
    <>
      <p className="roll" role="status">
        <Spin />
        <span>
          Opening a pull request in <Code value={repository} />
        </span>
      </p>
      {approvedAt && Date.now() - Date.parse(approvedAt) > SLOW_TO_OPEN_MS && <Warned>kaddie-git-adapter hasn’t opened it yet. Check Settings, System.</Warned>}
    </>
  );
}

const SYNC = {
  waiting: 'The cluster changes at the next sync.',
  late: 'The cluster doesn’t hold all of this change. It was merged more than a day ago, so a later change may have replaced it.',
} as const;

function Landing({ after: { sync, rollout, synced } }: { after: AfterMerge }) {
  return (
    <>
      {rollout && (
        <p className="roll">
          <Spin />
          <span>
            Rolling out: {rollout.updated} of {plural(rollout.wanted, 'pod')} updated
          </span>
        </p>
      )}
      {sync && <p className="by">{SYNC[sync]}</p>}
      {!!synced?.uncompared && (
        <p className="by">
          {synced.uncompared} of {plural(synced.count, 'request')} can’t be compared with the cluster from here.
        </p>
      )}
      {synced?.partial && <p className="by">Part of this change wasn’t rendered, so that part can’t be compared with the cluster.</p>}
    </>
  );
}

/** The pull request of an approved change, from the request to open it until it is merged and live, or closed. */
export function PullRequest({ name, actions }: { name: string; actions: BlockActions }) {
  const data = useData();
  const navigate = useNavigate();
  const { view, known } = useReadType(useResource(data.proposal(name)).value);
  const siblings = useResource(data.proposals).value;
  const kinds = useResource(data.kinds);
  const p = view?.proposal;
  const stage = p && gitStage(p, 0, 0);
  const li = useRef<HTMLLIElement>(null);
  const [pointed, setPointed] = useState(false);
  const after = useAfterMerge(p && stage === 'merged' ? p : null);
  if (!p || !stage || !isApproved(stage) || !known || (kinds.value === undefined && !kinds.error)) return null;

  const kindOf = kinds.value ?? (() => undefined);
  const { strip, icon, tone } = stage === 'merged' ? AFTER_MERGE[after.state] : GIT_STAGES[stage];
  const { approval, pr, pushFailure, render } = p.status ?? {};
  const repository = p.spec.git?.repository ?? '';
  /* The status holds no time for a pull request that was opened or closed. */
  const at = stage === 'opening' ? approval?.actedAt : stage === 'notopened' ? pushFailure?.at || approval?.actedAt : stage === 'merged' ? pr?.mergedAt : undefined;
  const time = momentOf(at, Date.now());
  const outcome = outcomeOf(stage, p.status ?? {});
  const checks = stage === 'notopened' ? failedChecks(p) : '';
  // An object the change creates is on the Cluster page once it is synced.
  const there = [...arr(render?.requests).map(changeRequest).filter((r) => r.verb === 'patch'), ...(after.synced?.held ?? []).filter((r) => r.verb === 'create')].map((r) =>
    target(r, kindOf),
  );
  const workload = there.find(isWorkload) ?? there.find((o) => o.kind !== 'Namespace');
  const again =
    stage === 'notopened' &&
    !replaced(
      p,
      at ?? '',
      (siblings ?? []).map((v) => v.proposal),
    );

  // The one that stopped stays in the middle of the view, lit, while Kaddie drafts the next.
  const draftAgain = () => {
    if (actions.off) return actions.startNew(REDO_PULL_REQUEST);
    setPointed(true);
    actions.send(REDO_PULL_REQUEST);
    li.current?.scrollIntoView?.({ block: 'center' });
  };

  return (
    <li ref={li} className={`card ${tone} pb${pointed ? ' flash' : ''}`} data-pr={name}>
      <div className="strip">
        {icon === 'spin' ? <Spin /> : <Icon name={icon} />}
        <b>{strip}</b>
        {time && <When at={time} />}
      </div>
      <div className="cbody">
        <div className="cleft">
          <h3 aria-level={2}>
            <Text value={headline(view, kindOf)} />
          </h3>
          {outcome && (
            <p className="by">
              <Text value={outcome} />
            </p>
          )}
          {checks && (
            <pre>
              <Text value={checks} />
            </pre>
          )}
        </div>
        {stage !== 'notopened' && (
          <div className="cright">
            {stage === 'opening' ? <Opening repository={repository} approvedAt={approval?.actedAt} /> : <Details pr={pr ?? {}} repository={repository} linked={stage === 'open'} />}
            {stage === 'merged' && <Landing after={after} />}
          </div>
        )}
      </div>
      {again && (
        <div className="cfoot">
          <div className="acts">
            <Btn act={`redo:${name}`} pri busy={actions.sending} onClick={draftAgain}>
              Ask Kaddie for a new change
            </Btn>
          </div>
        </div>
      )}
      {stage === 'merged' && (
        <div className="cfoot">
          <div className="acts">
            {workload && (
              <Btn act={`fly:${workload.namespace}/${workload.name}`} onClick={() => navigate(objectRoute(workload))}>
                Show on the Cluster page
              </Btn>
            )}
            <Btn act={`undoask:${name}`} icon="undo" onClick={() => actions.fill(`Draft a change that undoes ${name}`)}>
              Ask Kaddie to undo
            </Btn>
          </div>
        </div>
      )}
    </li>
  );
}
