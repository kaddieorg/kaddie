import { useCallback } from 'react';

import { PermissionError } from '../../api/errors';
import type { DependentsGraph, GraphNode, ResourceAddress } from '../../api/resources';
import { ErrorNotice } from '../../components/ErrorNotice';
import { ObjectRef } from '../../components/ObjectRef';
import { Text } from '../../components/Text';
import { useResourcesApi } from '../../services';
import { useLoad } from '../system/useLoad';
import { nodeKey, nodeRef } from './model';

function Group({ title, nodes, empty }: { title: string; nodes: GraphNode[]; empty: string }) {
  return (
    <section aria-label={title} className="dependents-group">
      <h4>{title}</h4>
      {nodes.length === 0 ? (
        <p className="muted">{empty}</p>
      ) : (
        <ul>
          {nodes.map((n) => (
            <li key={nodeKey(n)}>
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
          This object is {graph.root.state === 'noAccess' ? 'not readable with your token' : 'not found'}, so nothing is derived from it.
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

function Loader({ target }: { target: ResourceAddress }) {
  const resources = useResourcesApi();
  const { group, version, resource, namespace, name } = target;
  const g = useLoad(useCallback((s: AbortSignal) => resources.graph({ group, version, resource, namespace, name }, s), [resources, group, version, resource, namespace, name]));
  if (g.state.status === 'loading') return <p aria-busy="true">Reading dependents…</p>;
  if (g.state.status === 'error') {
    return g.state.error instanceof PermissionError || g.state.error.status === 401 ? (
      <ErrorNotice error={g.state.error} doing="read the dependents" />
    ) : (
      <p className="muted" role="note">
        Dependents are unavailable: <Text value={g.state.error.message || g.state.error.code} />
      </p>
    );
  }
  return <DependentsLists graph={g.state.value} />;
}

/**
 * The blast-radius view of one object (ui §6.3 item 5, §6.5): owner chain upward, controlled objects downward,
 * Services, PodDisruptionBudgets and HorizontalPodAutoscalers. Derived as the viewer, informational, never a gate.
 * Pass `graph` when the caller already has it.
 */
export function DependentsPanel({ target, graph }: { target: ResourceAddress; graph?: DependentsGraph }) {
  return (
    <section className="dependents-panel" aria-label="Dependents">
      <h3>
        Dependents of <Text value={`${target.resource} ${target.namespace ? `${target.namespace}/` : ''}${target.name}`} />
      </h3>
      {graph ? <DependentsLists graph={graph} /> : <Loader target={target} />}
    </section>
  );
}
