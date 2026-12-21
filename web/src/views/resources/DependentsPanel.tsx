import { PermissionError } from '../../api/errors';
import { addressKey, type DependentsGraph, type GraphNode, type ResourceAddress } from '../../api/resources';
import { LoadSection } from '../../components/LoadSection';
import { ObjectRef } from '../../components/ObjectRef';
import { Text } from '../../components/Text';
import type { Load } from '../../hooks/useLoad';
import { nodeRef } from './model';

function Group({ title, nodes, empty }: { title: string; nodes: GraphNode[]; empty: string }) {
  return (
    <section aria-label={title} className="dependents-group">
      <h4>{title}</h4>
      {nodes.length === 0 ? (
        <p className="muted">{empty}</p>
      ) : (
        <ul>
          {nodes.map((n) => (
            <li key={addressKey(n)}>
              <ObjectRef {...nodeRef(n)} />
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

export function DependentsLists({ graph }: { graph: DependentsGraph }) {
  return (
    <div className="dependents">
      {graph.root.state !== 'ok' ? (
        <p role="note">
          This object is {graph.root.state === 'no-access' ? 'not readable with your token' : 'not found'}, so nothing is derived from it.
        </p>
      ) : null}
      <Group title="Owners" nodes={graph.owners} empty="No controller owns it." />
      <Group title="Controlled objects" nodes={graph.controlled} empty="It controls nothing." />
      <Group title="Services selecting its pods" nodes={graph.services} empty="No Service selects its pods." />
      <Group title="PodDisruptionBudgets covering its pods" nodes={graph.podDisruptionBudgets} empty="No PodDisruptionBudget covers its pods." />
      <Group title="HorizontalPodAutoscalers targeting it" nodes={graph.horizontalPodAutoscalers} empty="No HorizontalPodAutoscaler targets it." />
      {graph.gaps.length > 0 ? (
        <ul className="dependents-gaps" aria-label="What could not be read">
          {graph.gaps.map((g, i) => (
            <li key={i}>
              Could not read <Text value={g.what} />: <Text value={g.reason} />. The lists above may be incomplete.
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
}

/**
 * The blast-radius view of one object (ui §6.3 item 5, §6.5): owner chain upward, controlled objects downward,
 * Services, PodDisruptionBudgets and HorizontalPodAutoscalers. Derived as the viewer, informational, never a gate.
 */
export function DependentsPanel({ target, load }: { target: ResourceAddress; load: Load<DependentsGraph> | undefined }) {
  const unavailable = load?.status === 'error' && !(load.error instanceof PermissionError || load.error.status === 401);
  return (
    <section className="dependents-panel" aria-label="Dependents">
      <h3>
        Dependents of <Text value={`${target.resource} ${target.namespace ? `${target.namespace}/` : ''}${target.name}`} />
      </h3>
      {unavailable ? (
        <p className="muted" role="note">
          Dependents are unavailable: <Text value={load.error.message || load.error.code} />
        </p>
      ) : (
        <LoadSection load={load ?? { status: 'loading' }} doing="read the dependents" loading="Reading dependents…">
          {(g) => <DependentsLists graph={g} />}
        </LoadSection>
      )}
    </section>
  );
}
