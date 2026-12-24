import { useCallback, useEffect, useMemo, useState } from 'react';
import { useParams } from 'react-router-dom';

import { ApiError } from '../../api/errors';
import { addressKey, type DependentsGraph, type KubeObject, type ResourceAddress } from '../../api/resources';
import { CopyLink } from '../../components/CopyLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { LoadSection } from '../../components/LoadSection';
import { ObjectRef } from '../../components/ObjectRef';
import { Text } from '../../components/Text';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { useResourcesApi } from '../../services';
import { useLoad } from '../../hooks/useLoad';
import { Composer, investigateTemplate } from '../sessions/Composer';
import { ActivityPanel } from './ActivityPanel';
import { DependentsLists } from './DependentsPanel';
import { EventsPanel } from './EventsPanel';
import { LogsPanel } from './LogsPanel';
import { ageOf, nodeRef, statusLine, versionOf } from './model';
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
                <li key={addressKey(n)}>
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
  let version: string | null = needsVersion ? null : (p.version ?? '');
  let error: ApiError | null = null;
  if (needsVersion && types.state.status === 'ready' && types.state.value) {
    version = versionOf(types.state.value, group, resource);
    if (!version) error = new ApiError(404, 'NotFound', `the cluster does not serve ${resource}`);
  }
  if (needsVersion && types.state.status === 'error') error = types.state.error;
  // The address is the same object for the same fields, so what loads from it loads once.
  const address = useMemo(() => (version === null ? null : { group, version, resource, namespace, name }), [version, group, resource, namespace, name]);
  return { address, error };
}

function Loaded({ address }: { address: ResourceAddress }) {
  const resources = useResourcesApi();
  const { group, version, resource, namespace, name } = address;
  const graph = useLoad(useCallback((s: AbortSignal) => resources.graph(address, s), [resources, address]));
  const object = useLoad(useCallback((s: AbortSignal) => resources.get(address, s), [resources, address]));
  const [now] = useState(() => Date.now());

  const g = graph.state.status === 'ready' ? graph.state.value : null;
  const kind = g?.root.kind ?? (object.state.status === 'ready' ? (object.state.value.kind ?? '') : '');
  const obj = object.state.status === 'ready' ? object.state.value : null;
  const missing = object.state.status === 'error' && object.state.error.status === 404;
  const objectError = object.state.status === 'error' && !missing ? object.state.error : null;

  return (
    <>
      <p>
        <CopyLink to={routes.resource(address)} />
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
        {obj ? <Summary kind={kind} target={address} object={obj} graph={g} now={now} /> : null}
      </section>

      {obj ? <YamlPanel object={obj} /> : null}
      {obj && group === '' && resource === 'pods' ? <LogsPanel target={address} pod={obj} /> : null}
      {kind && !objectError ? <EventsPanel target={address} kind={kind} /> : null}

      <section aria-label="Dependents">
        <h2>Dependents</h2>
        <LoadSection load={graph.state} doing="read the dependents" loading="Reading dependents…" onRetry={graph.reload}>
          {(dependents) => <DependentsLists graph={dependents} />}
        </LoadSection>
      </section>

      {kind ? <ActivityPanel target={address} kind={kind} /> : null}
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
      {address ? <Loaded key={addressKey(address)} address={address} /> : null}
    </div>
  );
}
