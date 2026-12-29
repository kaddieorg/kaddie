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
import { gitEdits, replaced } from './change';
import type { BlockActions } from './ChangeBlockItem';
import { Warned } from './ChangeTable';
import { andList, headline, target } from './changeWords';
import { changeRequest } from './fields';
import { GIT_STAGES, gitStage, isApproved, type PullRequestStage } from './gitStage';
import { Btn, isWorkload, Spin, When } from './parts';
import { pullRequestLink } from './prLink';
import { useAfterMerge, type AfterMerge } from './rollout';
import { momentOf } from './time';

/** After this long, an approved change without a pull request says where to look. */
const SLOW_TO_OPEN_MS = 2 * 60 * 1000;

const DRAFT_AGAIN = 'The pull request wasn’t opened. Draft a new change.';

/** By status.pushFailure.reason (pkg/gitpush). */
const NOT_OPENED: Record<string, string> = {
  BaseTooOld: 'The branch moved on.',
  EditsDontApply: 'The edits no longer fit the files.',
  TreeMismatch: 'What would be pushed is not what was reviewed.',
  TooLarge: 'It is too large for one pull request.',
};

/** By status.pr.closedReason (pkg/gitpush). */
const CLOSED: Record<string, string> = {
  ClosedByReviewer: 'Closed on the git host without merging.',
  Expired: 'Nobody merged it in time.',
  Halted: 'Closed because Kaddie was halted. It isn’t reopened.',
  ForeignCommit: 'Closed because its branch got a commit Kaddie did not write.',
};

const wordsFor = (known: Record<string, string>, reason: string | undefined, other: string): string => {
  if (!reason) return `${other}.`;
  return (Object.hasOwn(known, reason) ? known[reason] : undefined) ?? `${other}: ${reason}.`;
};

/** Who did what, or why it stopped. The names are those of the git host, which can differ from the ones used here. */
function outcomeOf(stage: PullRequestStage, { pr, pushFailure }: NonNullable<LiveProposal['status']>): string | null {
  switch (stage) {
    case 'notopened':
      return wordsFor(NOT_OPENED, pushFailure?.reason, 'The pull request couldn’t be opened');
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

/** The checks that failed, each with the file it is about. */
function failedChecks({ spec, status }: LiveProposal): string {
  const edits = gitEdits(spec.git?.edits);
  return (status?.pushFailure?.details ?? [])
    .map(({ edit, check = '' }) => (edit === undefined ? check : `${edits[edit]?.path ?? `edit ${edit + 1}`}: ${check}`))
    .join('\n');
}

const Code = ({ value }: { value: string }) => (
  <code>
    <Text value={value} />
  </code>
);

function Row({ name, children }: { name: string; children: ReactNode }) {
  return (
    <tr>
      <th scope="row">{name}</th>
      <td>{children}</td>
    </tr>
  );
}

/** The pull request on the git host. `linked`: it is still open, so it is somewhere to go. */
function Details({ pr, repository, linked }: { pr: PRStatus; repository: string; linked: boolean }) {
  const run = useResource(useData().runState);
  const registered = run.value?.repositories.find((r) => r.name === repository);
  const href = linked ? pullRequestLink(pr.url, registered?.url) : null;
  const known = run.value !== undefined || run.error !== null;
  const inert = linked && known && href === null && pr.url ? pr.url : null;
  const number = pr.number === undefined ? null : `#${pr.number}`;
  const why = !run.value
    ? 'the registered repositories couldn’t be read, so this address can’t be checked.'
    : !registered
      ? `${repository} is no longer registered, so this address can’t be checked.`
      : `this address isn’t https on the host of ${repository}.`;
  return (
    <>
      <div className="req">
        <table>
          <tbody>
            {(number || href || inert) && (
              <Row name="Pull request">
                {href ? (
                  <HostLink href={href} className="obj">
                    {number ?? <Text value={href} />}
                  </HostLink>
                ) : (
                  number
                )}
                {inert && (
                  <>
                    {number && ' '}
                    <Code value={inert} />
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
      {inert && (
        <Warned>
          Not a link: <Text value={why} />
        </Warned>
      )}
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

function Landing({ after: { waiting, rollout } }: { after: AfterMerge }) {
  if (rollout) {
    return (
      <p className="roll">
        <Spin />
        <span>
          Rolling out: {rollout.updated} of {plural(rollout.wanted, 'pod')} updated
        </span>
      </p>
    );
  }
  return waiting ? <p className="by">The cluster changes at the next sync.</p> : null;
}

/** The pull request of an approved change, from the request to open it until it is merged and live, or closed. */
export function PullRequest({ name, actions }: { name: string; actions: BlockActions }) {
  const data = useData();
  const navigate = useNavigate();
  const view = useResource(data.proposal(name)).value;
  const siblings = useResource(data.proposals).value;
  const kinds = useResource(data.kinds);
  const p = view?.proposal;
  const stage = p && gitStage(p, 0, 0);
  const li = useRef<HTMLLIElement>(null);
  const [pointed, setPointed] = useState(false);
  const after = useAfterMerge(stage === 'merged' ? name : null);
  if (!p || !stage || !isApproved(stage) || (kinds.value === undefined && !kinds.error)) return null;

  const kindOf = kinds.value ?? (() => undefined);
  const { strip, icon, tone } = GIT_STAGES[stage];
  const { approval, pr, pushFailure, render } = p.status ?? {};
  const repository = p.spec.git?.repository ?? '';
  /* The status holds no time for a pull request that was opened, merged or closed. */
  const at = stage === 'opening' ? approval?.actedAt : stage === 'notopened' ? pushFailure?.at || approval?.actedAt : undefined;
  const time = momentOf(at, Date.now());
  const outcome = outcomeOf(stage, p.status ?? {});
  const checks = stage === 'notopened' ? failedChecks(p) : '';
  // An object the change creates is on the Cluster page once it is synced.
  const workload = [...arr(render?.requests).map(changeRequest).filter((r) => r.verb === 'patch'), ...after.held.filter((r) => r.verb === 'create')]
    .map((r) => target(r, kindOf))
    .find(isWorkload);
  const again =
    stage === 'notopened' &&
    !replaced(
      p,
      at ?? '',
      (siblings ?? []).map((v) => v.proposal),
    );

  // The one that stopped stays in the middle of the view, lit, while Kaddie drafts the next.
  const draftAgain = () => {
    if (actions.off) return actions.startNew(DRAFT_AGAIN);
    setPointed(true);
    actions.send(DRAFT_AGAIN);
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
