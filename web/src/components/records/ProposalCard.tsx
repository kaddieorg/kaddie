import { PermissionError } from '../../api/errors';
import type { LiveProposal } from '../../api/k8s';
import { routes } from '../../routes';
import { AppLink } from '../AppLink';
import { ErrorNotice } from '../ErrorNotice';
import { HighRiskFlag, type Reason } from '../HighRiskFlag';
import { ModelGenerated, ModelText } from '../ModelBadge';
import { ObjectRef } from '../ObjectRef';
import { Text } from '../Text';
import { arr, obj, objectRefs, str } from './decode';
import { useLiveProposal } from './live';
import type { CreatedProposal } from '../../views/sessions/model';
import { Forbidden } from '../Forbidden';
import { appliedWhileOpen, REQUESTS_OF } from '../../views/proposals/model';

export interface ProposalRisk {
  highRisk: boolean;
  reasons: Reason[];
}

export interface ProposalCardProps {
  created: CreatedProposal;
  risk?: ProposalRisk;
  compact?: boolean;
}

function requestLines(spec: unknown): { heading: string; lines: string[] } {
  const s = obj(spec);
  if (str(s.type) === 'Git' || s.git) {
    const git = obj(s.git);
    return {
      heading: `Git edits to repository ${str(git.repository) || '(none named)'}`,
      lines: arr(git.edits).map((e) => `${str(obj(e).operation) || '?'} ${str(obj(e).path)}`),
    };
  }
  const requests = arr(obj(s.api).requests);
  return {
    heading: `${requests.length} API request${requests.length === 1 ? '' : 's'}, in order`,
    lines: requests.map((r) => {
      const q = obj(r);
      const target = [str(q.namespace), str(q.name)].filter(Boolean).join('/');
      const resource = str(q.subresource) ? `${str(q.resource)}/${str(q.subresource)}` : str(q.resource);
      return `${str(q.verb) || '?'} ${resource} ${target}`.trim() + (str(q.apiVersion) ? ` (${str(q.apiVersion)})` : '');
    }),
  };
}

export function liveOutcome(p: LiveProposal): string {
  const st = p.status ?? {};
  const parts: string[] = [];
  const done = appliedWhileOpen(p);
  if (done > 0) parts.push(`Waiting for you: ${done} of ${REQUESTS_OF(p).length} applied`);
  if (st.execution?.phase) {
    parts.push(`${st.execution.phase}${st.execution.actedBy ? ` by ${st.execution.actedBy}` : ''}`);
  }
  if (st.approval?.phase) parts.push(`${st.approval.phase}${st.approval.actedBy ? ` by ${st.approval.actedBy}` : ''}`);
  if (st.pr?.state) parts.push(`PR ${st.pr.state}`);
  if (st.pushFailure?.reason) parts.push(`could not be pushed: ${st.pushFailure.reason}`);
  if (st.render?.phase && st.render.phase !== 'Rendered') parts.push(`render ${st.render.phase}${st.render.reason ? ` (${st.render.reason})` : ''}`);
  return parts.length > 0 ? parts.join('; ') : 'Open: no outcome yet';
}

function Summary({ spec }: { spec: unknown }) {
  const { heading, lines } = requestLines(spec);
  return (
    <ModelGenerated note="Request fields were written by the model.">
      <p>
        <Text value={heading} />
      </p>
      {lines.length > 0 ? (
        <ol className="request-lines">
          {lines.map((l, i) => (
            <li key={i}>
              <Text value={l} />
            </li>
          ))}
        </ol>
      ) : null}
    </ModelGenerated>
  );
}

function DraftedCopy({ created, why }: { created: CreatedProposal; why: string }) {
  const spec = created.spec;
  return (
    <section className="proposal-card proposal-drafted" aria-label={`Drafted copy of proposal ${created.name}`}>
      <p className="card-title">
        <span className="tag tag-drafted">Drafted copy</span> <Text value={created.name} />
      </p>
      <p role="note">{why} This is the agent&apos;s copy of what it drafted. It cannot be acted on.</p>
      <p>
        Type: <Text value={str(spec.type) || 'unknown'} />
      </p>
      <Summary spec={spec} />
      {str(spec.justification) ? (
        <>
          <p className="field-label">Justification</p>
          <ModelText value={str(spec.justification)} />
        </>
      ) : null}
      {str(spec.riskExplanation) ? (
        <>
          <p className="field-label">Risk explanation</p>
          <ModelText value={str(spec.riskExplanation)} />
        </>
      ) : null}
      {objectRefs(created.evidence.length > 0 ? created.evidence : spec.evidence).length > 0 ? (
        <>
          <p className="field-label">Evidence cited</p>
          <ModelGenerated>
            <ul className="refs">
              {objectRefs(created.evidence.length > 0 ? created.evidence : spec.evidence).map((r, i) => (
                <li key={i}>
                  <ObjectRef {...r} />
                </li>
              ))}
            </ul>
          </ModelGenerated>
        </>
      ) : null}
    </section>
  );
}

export function ProposalCard({ created, risk, compact = false }: ProposalCardProps) {
  const { state, refresh } = useLiveProposal(created.name);
  switch (state.status) {
    case 'loading':
      return (
        <section className="proposal-card" aria-label={`Proposal ${created.name}`} aria-busy="true">
          <p>
            Loading proposal <Text value={created.name} /> from the cluster…
          </p>
        </section>
      );
    case 'gone':
      return <DraftedCopy created={created} why="The live object has been removed by retention." />;
    case 'forbidden':
      return (
        <section className="proposal-card" aria-label={`Proposal ${created.name}`}>
          <p className="card-title">
            Proposal <Text value={created.name} />
          </p>
          {state.error instanceof PermissionError ? (
            <Forbidden error={state.error} />
          ) : (
            <ErrorNotice error={state.error} doing="read this proposal" />
          )}
        </section>
      );
    case 'error':
      return (
        <section className="proposal-card" aria-label={`Proposal ${created.name}`}>
          <ErrorNotice error={state.error} doing={`read proposal ${created.name}`} onRetry={refresh} />
        </section>
      );
    case 'live': {
      const p = state.proposal;
      const shown = risk ?? state.risk;
      if (!created.uid || p.metadata.uid !== created.uid) {
        return (
          <DraftedCopy
            created={created}
            why="The proposal this session drafted no longer exists: an object with the same name has a different UID."
          />
        );
      }
      return (
        <section className="proposal-card" aria-label={`Proposal ${created.name}`}>
          <p className="card-title">
            <span className="tag tag-live">Live</span> Proposal <Text value={p.metadata.name} />
          </p>
          <p>
            Type: <Text value={p.spec.type ?? 'unknown'} />. State: <Text value={liveOutcome(p)} />
          </p>
          {shown.highRisk ? <HighRiskFlag reasons={shown.reasons} /> : <p>Not flagged high risk by kaddie-ui&apos;s evaluation.</p>}
          {compact ? null : <Summary spec={p.spec} />}
          <p>
            <AppLink to={routes.proposal(p.metadata.name)}>Open review</AppLink>{' '}
            <button type="button" className="link-button" onClick={refresh}>
              Refresh live state
            </button>
          </p>
        </section>
      );
    }
  }
}
