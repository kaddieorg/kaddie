import { useCallback, useEffect, useMemo, useState } from 'react';
import { useParams } from 'react-router-dom';

import { ApiError } from '../../api/errors';
import type { DependentsGraph, KubeObject, ResourceAddress } from '../../api/resources';
import { versionOf } from '../../api/resources';
import { CopyLink } from '../../components/CopyLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { ObjectRef } from '../../components/ObjectRef';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { useResourcesApi } from '../../services';
import { useLoad } from '../system/useLoad';
import { Composer } from '../sessions/Composer';
import { investigateTemplate } from '../sessions/Composer';
import { ActivityPanel } from './ActivityPanel';
import { DependentsPanel } from './DependentsPanel';
import { EventsPanel } from './EventsPanel';
import { LogsPanel } from './LogsPanel';
import { ageOf, nodeKey, nodeRef, statusLine } from './model';
import { ResourceSearch } from './ResourceSearch';
import { YamlPanel } from './YamlPanel';

function Summary({ kind, target, object, graph, now }: { kind: string; target: ResourceAddress; object: KubeObject; graph: DependentsGraph | null; now: number }) {
  const labels = Object.entries(object.metadata?.labels ?? {});
  const line = statusLine(object);
  return (
    <section aria-label="Summary">
      <h2>Summary</h2>
      <dl className="summary">
        <dt>Kind</dt>
        <dd>
          <Text value={kind} />
        </dd>
        {target.namespace ? (
          <>
            <dt>Namespace</dt>
            <dd>
              <Text value={target.namespace} />
            </dd>
          </>
        ) : null}
        <dt>Name</dt>
        <dd>
          <Text value={target.name} />
        </dd>
        <dt>Age</dt>
        <dd>
          {ageOf(object.metadata?.creationTimestamp, now)}
          {object.metadata?.creationTimestamp ? <span className="muted"> (created {formatTime(object.metadata.creationTimestamp)})</span> : null}
        </dd>
        <dt>Status</dt>
        <dd>{line ? <Text value={line} /> : <span className="muted">No kind-specific status line for this kind: see the YAML and events.</span>}</dd>
        <dt>Labels</dt>
        <dd>
          {labels.length === 0 ? (
            <span className="muted">none</span>
          ) : (
            <ul className="labels">
              {labels.map(([k, v]) => (
                <li key={k}>
                  <Text value={`${k}=${v}`} />
                </li>
              ))}
            </ul>
          )}
        </dd>
        <dt>Owner chain</dt>
        <dd>
          {graph === null ? (
            <span className="muted">reading…</span>
          ) : graph.owners.length === 0 ? (
            <span className="muted">none</span>
          ) : (
            <ol className="owner-chain">
              {graph.owners.map((n) => (
                <li key={nodeKey(n)}>
                  <ObjectRef {...nodeRef(n)} />
                </li>
              ))}
            </ol>
          )}
        </dd>
      </dl>
    </section>
  );
}

function useAddress(p: Readonly<Record<string, string | undefined>>): { address: ResourceAddress | null; error: ApiError | null } {
  const resources = useResourcesApi();
  const group = p.group === 'core' ? '' : (p.group ?? '');
  const resource = p.resource ?? '';
  const namespace = p.namespace === '_' ? '' : (p.namespace ?? '');
  const name = p.name ?? '';
  const needsVersion = (p.version ?? '_') === '_';
  const types = useLoad(useCallback((s: AbortSignal) => (needsVersion ? resources.types(s) : Promise.resolve(null)), [resources, needsVersion]));
  return useMemo(() => {
    if (!needsVersion) return { address: { group, version: p.version ?? '', resource, namespace, name }, error: null };
    if (types.state.status === 'loading') return { address: null, error: null };
    if (types.state.status === 'error') return { address: null, error: types.state.error };
    const version = types.state.value ? versionOf(types.state.value, group, resource) : null;
    if (!version) return { address: null, error: new ApiError(404, 'NotFound', `the cluster does not serve ${resource}`) };
    return { address: { group, version, resource, namespace, name }, error: null };
  }, [needsVersion, types.state, group, resource, namespace, name, p.version]);
}

function Loaded({ address }: { address: ResourceAddress }) {
  const resources = useResourcesApi();
  const { group, version, resource, namespace, name } = address;
  const target = useMemo(() => ({ group, version, resource, namespace, name }), [group, version, resource, namespace, name]);
  const graph = useLoad(useCallback((s: AbortSignal) => resources.graph(target, s), [resources, target]));
  const object = useLoad(useCallback((s: AbortSignal) => resources.get(target, s), [resources, target]));
  const [now] = useState(() => Date.now());

  const g = graph.state.status === 'ready' ? graph.state.value : null;
  const kind = g?.root.kind ?? (object.state.status === 'ready' ? (object.state.value.kind ?? '') : '');
  const obj = object.state.status === 'ready' ? object.state.value : null;
  const missing = object.state.status === 'error' && object.state.error.status === 404;
  const objectError = object.state.status === 'error' && !missing ? object.state.error : null;

  return (
    <>
      <p>
        <CopyLink to={routes.resource(target)} />
      </p>
      <section aria-label="Object">
        <h2>
          <Text value={`${kind || resource} ${namespace ? `${namespace}/` : ''}${name}`} />
        </h2>
        {object.state.status === 'loading' ? <p aria-busy="true">Reading the object as you…</p> : null}
        {missing ? (
          <p>
            <ObjectRef {...(kind ? { kind } : {})} resource={resource} apiGroup={group} version={version} namespace={namespace} name={name} state="not-found" />
            . It may have been replaced since the agent saw it. Events and agent activity can still be shown below.
          </p>
        ) : null}
        {objectError ? <ErrorNotice error={objectError} doing={`read ${resource}`} onRetry={object.reload} /> : null}
        {obj ? <Summary kind={kind} target={target} object={obj} graph={g} now={now} /> : null}
      </section>

      {obj ? <YamlPanel object={obj} /> : null}
      {obj && group === '' && resource === 'pods' ? <LogsPanel target={target} pod={obj} /> : null}
      {kind && !objectError ? <EventsPanel target={target} kind={kind} /> : null}

      <section aria-label="Dependents section">
        <h2>Dependents</h2>
        {graph.state.status === 'loading' ? <p aria-busy="true">Reading dependents…</p> : null}
        {graph.state.status === 'error' ? <ErrorNotice error={graph.state.error} doing="read the dependents" onRetry={graph.reload} /> : null}
        {g ? <DependentsPanel target={target} graph={g} /> : null}
      </section>

      {kind ? <ActivityPanel target={target} kind={kind} /> : null}
      {kind ? (
        <section aria-label="Ask the agent">
          <h2>Ask the agent</h2>
          <Composer prefill={investigateTemplate({ kind, namespace, name })} />
        </section>
      ) : null}
    </>
  );
}

export function ResourceView() {
  const params = useParams();
  const { address, error } = useAddress(params);
  useEffect(() => {
    document.title = 'Resource view · Kaddie';
  }, []);
  return (
    <div className="view resource-view">
      <h1>Resource view</h1>
      <ResourceSearch />
      {error ? <ErrorNotice error={error} doing="open this object" /> : null}
      {!address && !error ? <p aria-busy="true">Resolving the kind…</p> : null}
      {address ? <Loaded key={`${address.group}|${address.version}|${address.resource}|${address.namespace}|${address.name}`} address={address} /> : null}
    </div>
  );
}
